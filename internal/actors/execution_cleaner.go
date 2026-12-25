package actors

import (
	"context"
	"fmt"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/rs/zerolog/log"
)

const (
	// cleanupTick is how often the cleaner checks whether a cleanup is due.
	cleanupTick = 30 * time.Second
	// cleanupBatchSize bounds how many executions one message deletes, so a shutdown does not
	// wait for a long backlog.
	cleanupBatchSize = 50
	// cleanupBatchPause leaves room for other queries between two batches.
	cleanupBatchPause = 100 * time.Millisecond
)

// ExecutionCleanerFactory is the factory for the ExecutionCleaner.
type ExecutionCleanerFactory ActorFactory[*ExecutionCleaner]

// NewExecutionCleanerFactory creates the factory. It is empty, and the actor is not started, when
// executions, conversations and memories are kept forever or there is no database (store is nil).
func NewExecutionCleanerFactory(
	cfg *config.Config,
	store repositories.RetentionRepository,
	agents repositories.AgentRepository,
	tracker *activity.Tracker,
) *ExecutionCleanerFactory {
	if cfg.Retention.Period <= 0 && cfg.Retention.Conversations <= 0 && cfg.Retention.Memories <= 0 {
		return &ExecutionCleanerFactory{}
	}
	if store == nil {
		log.Warn().Msg("EXECUTION_RETENTION, CONVERSATION_RETENTION and AGENT_MEMORY_RETENTION are ignored: they need DB_DRIVER postgres or mysql")
		return &ExecutionCleanerFactory{}
	}
	return &ExecutionCleanerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ExecutionCleaner{config: cfg.Retention, store: store, agents: agents, tracker: tracker}
		},
	}
}

// cleanupTickMsg checks whether a cleanup is due.
type cleanupTickMsg struct{}

// cleanupBatchMsg deletes the next batch of the cleanup in progress.
type cleanupBatchMsg struct{}

// ExecutionCleaner deletes executions that ended longer than EXECUTION_RETENTION ago (ADR-0056),
// conversations nobody used for CONVERSATION_RETENTION (ADR-0072) and memories of agents older than
// AGENT_MEMORY_RETENTION (ADR-0074).
// It runs on every replica: a row lock makes sure only one of them deletes an execution.
type ExecutionCleaner struct {
	act.Actor

	config  config.RetentionConfig
	store   repositories.RetentionRepository
	agents  repositories.AgentRepository
	tracker *activity.Tracker

	lastRun time.Time
	// afterRowID is where the next batch starts, so an execution that cannot be deleted does not
	// hold back the ones after it
	afterRowID int64
	deleted    int
	failed     int
}

// Init schedules the first check.
func (a *ExecutionCleaner) Init(_ ...any) error {
	a.Log().Info("starting execution cleaner (executions: %s, conversations: %s, memories: %s, every: %s)", a.config.Period, a.config.Conversations, a.config.Memories, a.config.CleanupInterval)
	if _, err := a.SendAfter(a.PID(), cleanupTickMsg{}, cleanupTick); err != nil {
		return fmt.Errorf("failed to schedule cleanup: %w", err)
	}
	return nil
}

// HandleMessage starts a cleanup when one is due and works through it batch by batch.
func (a *ExecutionCleaner) HandleMessage(_ gen.PID, message any) error {
	switch message.(type) {
	case cleanupTickMsg:
		if a.due() {
			a.lastRun = time.Now()
			a.afterRowID, a.deleted, a.failed = 0, 0, 0
			a.cleanReplayBatches()
			a.cleanConversations()
			a.cleanMemories()
			a.next()
			return nil
		}
		a.schedule(cleanupTickMsg{}, cleanupTick)
	case cleanupBatchMsg:
		a.next()
	default:
		a.Log().Warning("unknown message type: %T", message)
	}
	return nil
}

// due waits for the idle check of an idle engine, so the cleanup does not wake a sleeping
// database a second time (ADR-0051).
func (a *ExecutionCleaner) due() bool {
	return time.Since(a.lastRun) >= a.config.CleanupInterval && a.tracker.DatabaseAwake(2*cleanupTick)
}

// next deletes one batch and schedules what comes after it.
func (a *ExecutionCleaner) next() {
	if a.cleanBatch() {
		a.schedule(cleanupBatchMsg{}, cleanupBatchPause)
		return
	}
	if a.deleted > 0 || a.failed > 0 {
		a.Log().Info("deleted %d execution(s) that ended more than %s ago, %d failed", a.deleted, a.config.Period, a.failed)
	}
	a.schedule(cleanupTickMsg{}, cleanupTick)
}

func (a *ExecutionCleaner) cleanReplayBatches() {
	if a.config.Period <= 0 {
		return
	}
	deleted, err := a.store.DeleteReplayBatches(a.config.Period)
	if err != nil {
		a.Log().Error("failed to delete old replay batches: %s", err)
	}
	if deleted > 0 {
		a.Log().Info("deleted %d replay batch(es) that ended more than %s ago", deleted, a.config.Period)
	}
}

// cleanConversations deletes the conversations nobody uses anymore.
func (a *ExecutionCleaner) cleanConversations() {
	if a.config.Conversations <= 0 {
		return
	}
	deleted, err := a.agents.DeleteIdleConversations(context.Background(), time.Now().Add(-a.config.Conversations))
	if err != nil {
		a.Log().Error("failed to delete idle conversations: %s", err)
		return
	}
	if deleted > 0 {
		a.Log().Info("deleted %d conversation(s) without a message for %s", deleted, a.config.Conversations)
	}
}

// cleanMemories deletes what agents have remembered for too long.
func (a *ExecutionCleaner) cleanMemories() {
	if a.config.Memories <= 0 {
		return
	}
	deleted, err := a.agents.ForgetOlder(context.Background(), time.Now().Add(-a.config.Memories))
	if err != nil {
		a.Log().Error("failed to delete old memories of agents: %s", err)
		return
	}
	if deleted > 0 {
		a.Log().Info("deleted %d memories of agents older than %s", deleted, a.config.Memories)
	}
}

// cleanBatch reports whether there may be more to delete.
func (a *ExecutionCleaner) cleanBatch() bool {
	if a.config.Period <= 0 {
		return false
	}
	expired, err := a.store.FindExpired(a.config.Period, a.afterRowID, cleanupBatchSize)
	if err != nil {
		a.Log().Error("failed to find expired executions: %s", err)
		return false
	}
	for _, e := range expired {
		a.afterRowID = e.RowID
		deleted, err := a.store.Delete(e.WorkflowID, a.config.Period)
		switch {
		case err != nil:
			a.failed++
			a.Log().Error("failed to delete expired execution %s: %s", e.WorkflowID, err)
		case deleted:
			a.deleted++
		}
	}
	return len(expired) == cleanupBatchSize
}

func (a *ExecutionCleaner) schedule(message any, after time.Duration) {
	if _, err := a.SendAfter(a.PID(), message, after); err != nil {
		a.Log().Error("failed to schedule cleanup: %s", err)
	}
}

// Terminate is called when the actor stops.
func (a *ExecutionCleaner) Terminate(reason error) {
	a.Log().Info("execution cleaner terminated: %s", reason)
}
