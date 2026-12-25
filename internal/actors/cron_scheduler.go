package actors

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/robfig/cron/v3"
)

// cronResyncInterval is how often the scheduler re-reads the schemas, so a cron trigger added,
// changed or removed on any replica takes effect without a restart.
const cronResyncInterval = 30 * time.Second

// cronResync is the message the scheduler sends itself to re-read the schemas
type cronResync struct{}

// CronSchedulerFactory is a factory for creating CronScheduler actors
type CronSchedulerFactory ActorFactory[*CronScheduler]

// NewCronSchedulerFactory creates a new CronSchedulerFactory
func NewCronSchedulerFactory(cfg *config.Config, graphService services.GraphService, acceptor services.WorkflowAcceptor, idempotencyStore idempotency.Store, tracker *activity.Tracker) *CronSchedulerFactory {
	return &CronSchedulerFactory{
		Factory: func() gen.ProcessBehavior {
			return &CronScheduler{
				graphService:     graphService,
				acceptor:         acceptor,
				idempotencyStore: idempotencyStore,
				idempotencyTTL:   cfg.Idempotency.CronTTL,
				tracker:          tracker,
				entries:          make(map[string]cronEntry),
				resyncInterval:   cronResyncInterval,
			}
		},
	}
}

// CronScheduler is an actor that manages cron-triggered workflows.
// In HA mode, all nodes run their own CronScheduler. Deduplication is
// handled via the idempotency store — only the first node to claim a
// time slot actually triggers the workflow.
type CronScheduler struct {
	act.Actor

	graphService     services.GraphService
	acceptor         services.WorkflowAcceptor
	idempotencyStore idempotency.Store
	idempotencyTTL   time.Duration
	cronEngine       *cron.Cron
	entries          map[string]cronEntry // schemaID -> registered cron entry
	resyncInterval   time.Duration
	tracker          *activity.Tracker
	lastSync         time.Time
}

// cronEntry is a registered schedule and the signature of the config it was built from
type cronEntry struct {
	id        cron.EntryID
	signature string
}

// Init loads all cron-triggered schemas and starts the cron engine
func (a *CronScheduler) Init(_ ...any) error {
	a.Log().Info("starting cron scheduler %s", a.PID())
	a.cronEngine = cron.New()
	a.sync()
	a.cronEngine.Start()
	a.scheduleResync()
	a.Log().Info("cron scheduler started with %d entries", len(a.entries))
	return nil
}

func (a *CronScheduler) scheduleResync() {
	if _, err := a.SendAfter(a.PID(), cronResync{}, a.resyncInterval); err != nil {
		a.Log().Error("failed to schedule cron resync: %s", err)
	}
}

// sync brings the registered schedules in line with the stored schemas: new cron triggers are
// added, changed ones replaced and removed ones dropped.
func (a *CronScheduler) sync() {
	a.lastSync = time.Now()
	desired, err := a.desiredSchedules()
	if err != nil {
		a.Log().Error("failed to list schemas for cron scheduler: %s", err)
		return
	}
	current := make(map[string]string, len(a.entries))
	for schemaID, entry := range a.entries {
		current[schemaID] = entry.signature
	}
	add, remove := diffSchedules(current, signatures(desired))
	for _, schemaID := range remove {
		a.cronEngine.Remove(a.entries[schemaID].id)
		delete(a.entries, schemaID)
		a.Log().Info("removed cron schedule for schema %s", schemaID)
	}
	for _, schemaID := range add {
		a.registerCronTrigger(schemaID, desired[schemaID])
	}
}

func (a *CronScheduler) desiredSchedules() (map[string]*internalworkflow.CronConfig, error) {
	schemas, err := a.graphService.ListSchemas()
	if err != nil {
		return nil, err
	}
	desired := make(map[string]*internalworkflow.CronConfig)
	for _, item := range schemas {
		graph, gErr := a.graphService.FindByID(item.SchemaID)
		if gErr != nil {
			a.Log().Warning("failed to load schema %s: %s", item.SchemaID, gErr)
			continue
		}
		tc := graph.Schema().TriggerConfig
		if tc == nil || tc.Type != internalworkflow.TriggerCron || tc.Cron == nil {
			continue
		}
		desired[graph.Schema().ID] = tc.Cron
	}
	return desired, nil
}

func signatures(configs map[string]*internalworkflow.CronConfig) map[string]string {
	out := make(map[string]string, len(configs))
	for schemaID, cfg := range configs {
		out[schemaID] = cronSignature(cfg)
	}
	return out
}

// cronSignature identifies a cron config, so a schedule is only rebuilt when it changes.
func cronSignature(cfg *internalworkflow.CronConfig) string {
	input, _ := json.Marshal(cfg.Input) // map keys are sorted, so equal inputs give equal bytes
	return cfg.Expression + "\x00" + cfg.Timezone + "\x00" + string(input)
}

// diffSchedules returns the schemas whose schedule must be (re)registered and those to remove.
// A changed schedule appears in both lists.
func diffSchedules(current, desired map[string]string) (add, remove []string) {
	for schemaID, sig := range current {
		if want, ok := desired[schemaID]; !ok || want != sig {
			remove = append(remove, schemaID)
		}
	}
	for schemaID, sig := range desired {
		if have, ok := current[schemaID]; !ok || have != sig {
			add = append(add, schemaID)
		}
	}
	sort.Strings(add)
	sort.Strings(remove)
	return add, remove
}

func (a *CronScheduler) registerCronTrigger(schemaID string, cfg *internalworkflow.CronConfig) {
	entryID, err := a.cronEngine.AddFunc(cfg.Spec(), func() {
		// Build a deterministic idempotency key from schema ID + time bucket.
		// Truncate to the minute to handle small scheduling jitter across nodes.
		timeBucket := time.Now().Truncate(time.Minute).Format(time.RFC3339)
		idempotencyKey := fmt.Sprintf("cron:%s:%s", schemaID, timeBucket)
		workflowID := workflow.NewID()

		// Atomic check-and-set: only one node wins for each time bucket
		if existingID, existed := a.idempotencyStore.CheckAndSet(idempotencyKey, workflowID.String(), a.idempotencyTTL); existed {
			a.Log().Debug("cron trigger for schema %s at %s already claimed by workflow %s, skipping", schemaID, timeBucket, existingID)
			return
		}

		if acceptErr := a.acceptor.Accept(schemaID, workflowID, cfg.Input, ""); acceptErr != nil {
			// Nobody waits for an answer here, so the workflow handler keeps trying to save it.
			a.Log().Error("cron trigger failed to save workflow %s of schema %s: %s", workflowID, schemaID, acceptErr)
		}
		triggerMsg := messaging.NewTriggerWorkflowWithInputMessage(schemaID, workflowID, cfg.Input)
		// The cron engine calls this from its own goroutine, where only Node().Send is safe.
		if sendErr := a.Node().Send(gen.Atom(actornames.WorkflowSupervisorName), triggerMsg); sendErr != nil {
			a.Log().Error("cron trigger failed to send for schema %s: %s", schemaID, sendErr)
		} else {
			a.Log().Info("cron triggered workflow %s for schema %s", workflowID, schemaID)
		}
	})
	if err != nil {
		a.Log().Error("failed to register cron schedule for schema %s: %s", schemaID, err)
		return
	}
	a.entries[schemaID] = cronEntry{id: entryID, signature: cronSignature(cfg)}
	a.Log().Info("registered cron schedule %q for schema %s", cfg.Spec(), schemaID)
}

// HandleMessage re-reads the schemas on each resync tick
func (a *CronScheduler) HandleMessage(_ gen.PID, message any) error {
	if _, ok := message.(cronResync); ok {
		if !a.tracker.Skip(a.lastSync) {
			a.sync()
		}
		a.scheduleResync()
	}
	return nil
}

// Terminate stops the cron engine
func (a *CronScheduler) Terminate(reason error) {
	if a.cronEngine != nil {
		a.cronEngine.Stop()
	}
	a.Log().Info("cron scheduler terminated: %s", reason)
}
