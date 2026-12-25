package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runend"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// runEndTimeout is short: a receiver should store the notice and work on it later.
	runEndTimeout       = 15 * time.Second
	runEndSweepLimit    = 1000
	maxConcurrentRunEnd = 8

	runEndedEvent = "workflow.ended"
)

// runEndRetryDelays are the waits after each failed attempt. A notice is given up after the last one.
var runEndRetryDelays = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour}

type (
	// RunEndNotifier tells other systems that a run ended, whatever its result (ADR-0099).
	RunEndNotifier interface {
		// Record stores the notices the end of a run needs. nodeID and reason say why it failed. It
		// returns false when there is nobody to tell, or when that end already had its notices.
		Record(wf *internalworkflow.Workflow, nodeID, reason string) (bool, error)
		// Deliver sends the recorded notices of a run in the background.
		Deliver(workflowID workflow.ID)
	}

	// RunEndNotifierOptions are the engine services and settings the notifier uses.
	RunEndNotifierOptions struct {
		Ends      repositories.RunEndRepository
		Workflows repositories.WorkflowRepository
		Secrets   secrets.SecretStore
		// EngineNotify is the JSON list told about every run.
		EngineNotify string
		// Environment is where the references of EngineNotify are resolved.
		Environment string
		// Skip reports whether the search for abandoned notices can wait, as on an idle engine (ADR-0051).
		Skip func(last time.Time) bool
	}

	// DefaultRunEndNotifier is the RunEndNotifier of the engine.
	DefaultRunEndNotifier struct {
		RunEndNotifierOptions
		engine      []internalworkflow.RunEndNotify
		retryDelays []time.Duration
		*noticeQueue[runend.Key]
	}

	// runEndPayload is the body of a notice.
	runEndPayload struct {
		Type string `json:"type"`
		// Timestamp is when the run ended.
		Timestamp time.Time  `json:"timestamp"`
		Data      runEndData `json:"data"`
	}

	runEndData struct {
		WorkflowID   string            `json:"workflowId"`
		SchemaID     string            `json:"schemaId"`
		WorkflowName string            `json:"workflowName"`
		Environment  string            `json:"environment"`
		Status       string            `json:"status"`
		NodeID       string            `json:"nodeId,omitempty"`
		Error        string            `json:"error,omitempty"`
		Metadata     map[string]string `json:"metadata,omitempty"`
	}
)

// NewRunEndNotifier creates the notifier. It fails when the list of the engine is not valid, so a
// typing mistake shows up when the engine starts.
func NewRunEndNotifier(opts RunEndNotifierOptions) (*DefaultRunEndNotifier, error) {
	n := &DefaultRunEndNotifier{
		RunEndNotifierOptions: opts,
		retryDelays:           runEndRetryDelays,
		noticeQueue:           newNoticeQueue[runend.Key]("run end", maxConcurrentRunEnd, opts.Skip),
	}
	n.pending, n.attempt = n.findPending, n.sendOnce
	if opts.EngineNotify == "" {
		return n, nil
	}
	if err := json.Unmarshal([]byte(opts.EngineNotify), &n.engine); err != nil {
		return nil, errors.New("RUN_END_NOTIFY must be a JSON list such as [{\"url\": \"https://...\", \"secret\": \"...\"}]")
	}
	if err := internalworkflow.ValidateRunEndNotify(n.engine); err != nil {
		return nil, fmt.Errorf("RUN_END_NOTIFY: %w", err)
	}
	return n, nil
}

// destinations returns one of the two lists, and the environment of its references.
func (n *DefaultRunEndNotifier) destinations(wf *internalworkflow.Workflow, source runend.Source) ([]internalworkflow.RunEndNotify, string) {
	if source == runend.SourceEngine {
		return n.engine, n.Environment
	}
	own := wf.Schema().OnEnd
	if own == nil {
		return nil, ""
	}
	if environment := wf.Environment(); environment != "" {
		return own.Notify, environment
	}
	return own.Notify, n.Environment
}

// Record stores the notices of a run that ended.
func (n *DefaultRunEndNotifier) Record(wf *internalworkflow.Workflow, nodeID, reason string) (bool, error) {
	now := time.Now().UTC().Truncate(time.Microsecond) // what the databases keep, so that every attempt sends the same body
	end := &runend.End{
		WorkflowID: wf.ID(), Sequence: wf.Journal().LastSequence(), State: wf.State().String(), EndedAt: now,
	}
	for _, source := range []runend.Source{runend.SourceWorkflow, runend.SourceEngine} {
		list, _ := n.destinations(wf, source)
		for i := range list {
			end.Notices = append(end.Notices, runend.Notice{Source: source, Position: i, Status: runend.StatusPending, NextAttemptAt: now})
		}
	}
	if len(end.Notices) == 0 {
		return false, nil
	}
	if wf.StartedByFailureNotice() {
		log.Info().Str("workflowId", wf.ID().String()).Msg("a workflow started by a notice ended; no notice is sent about it")
		return false, nil
	}
	if wf.State() == internalworkflow.StateError {
		end.NodeID, end.Error = nodeID, truncateText(reason, maxFailureText)
	}
	return n.Ends.Create(end)
}

// Deliver sends the pending notices of a run in the background.
func (n *DefaultRunEndNotifier) Deliver(workflowID workflow.ID) {
	n.spawn(func() {
		ends, err := n.Ends.FindByWorkflow(workflowID.String())
		if err != nil {
			log.Error().Err(err).Str("workflowId", workflowID.String()).Msg("failed to load run end notices")
			return
		}
		for _, end := range ends {
			for _, notice := range end.Notices {
				if notice.Status == runend.StatusPending {
					n.handle(dueNotice[runend.Key]{key: end.Key(notice), at: notice.NextAttemptAt})
				}
			}
		}
	})
}

func (n *DefaultRunEndNotifier) findPending() ([]dueNotice[runend.Key], error) {
	pending, err := n.Ends.FindPending(runEndSweepLimit)
	due := make([]dueNotice[runend.Key], len(pending))
	for i, p := range pending {
		due[i] = dueNotice[runend.Key]{key: p.Key, at: p.NextAttemptAt}
	}
	return due, err
}

// sendOnce claims the notice and sends it once. It returns when to try again, if at all.
func (n *DefaultRunEndNotifier) sendOnce(key runend.Key) (time.Time, bool) {
	logger := log.With().Str("workflowId", key.WorkflowID.String()).Str("source", string(key.Source)).Int("notice", key.Position).Logger()

	now := time.Now().UTC()
	claimed, err := n.Ends.Claim(key, now, now.Add(noticeLease))
	if err != nil {
		logger.Error().Err(err).Msg("failed to claim a run end notice")
		return time.Time{}, false // the next sweep picks it up
	}
	if !claimed {
		return time.Time{}, false // another node has it
	}
	end, notice, err := n.find(key)
	if err != nil {
		logger.Error().Err(err).Msg("failed to load a run end notice")
		return time.Time{}, false
	}

	sendErr := n.send(end, notice)
	again := false
	switch {
	case sendErr == nil:
		at := time.Now().UTC()
		notice.Status, notice.SentAt, notice.Error = runend.StatusSent, &at, ""
		logger.Debug().Msg("run end notice sent")
	case notice.Attempts > len(n.retryDelays) || errors.Is(sendErr, errNoticeConfigChanged):
		notice.Status, notice.Error = runend.StatusFailed, truncateText(sendErr.Error(), maxNoticeError)
		logger.Error().Str("error", notice.Error).Msg("run end notice given up")
	default:
		notice.NextAttemptAt = time.Now().UTC().Add(n.retryDelays[notice.Attempts-1])
		notice.Error, again = truncateText(sendErr.Error(), maxNoticeError), true
		logger.Warn().Str("error", notice.Error).Msg("run end notice not sent, will try again")
	}
	if err := n.Ends.Update(key, notice); err != nil {
		logger.Error().Err(err).Msg("failed to store the outcome of a run end notice")
		return time.Time{}, false
	}
	return notice.NextAttemptAt, again
}

func (n *DefaultRunEndNotifier) find(key runend.Key) (*runend.End, runend.Notice, error) {
	ends, err := n.Ends.FindByWorkflow(key.WorkflowID.String())
	if err != nil {
		return nil, runend.Notice{}, err
	}
	for _, end := range ends {
		if end.Sequence != key.Sequence {
			continue
		}
		if notice := end.NoticeAt(key.Source, key.Position); notice != nil {
			return end, *notice, nil
		}
	}
	return nil, runend.Notice{}, errors.New("the notice is gone")
}

// send signs one notice and posts it.
func (n *DefaultRunEndNotifier) send(end *runend.End, notice runend.Notice) (err error) {
	id := end.WorkflowID.String()
	wf, err := n.Workflows.Get(id)
	if err != nil {
		return fmt.Errorf("load the workflow: %w", err)
	}
	list, environment := n.destinations(wf, notice.Source)
	if notice.Position >= len(list) {
		return errNoticeConfigChanged
	}
	metadata, err := n.Workflows.FindRunMetadata(id)
	if err != nil {
		return fmt.Errorf("load the metadata: %w", err)
	}
	schema := wf.Schema()
	body, err := json.Marshal(runEndPayload{Type: runEndedEvent, Timestamp: end.EndedAt.UTC(), Data: runEndData{
		WorkflowID: id, SchemaID: schema.ID, WorkflowName: schema.Name, Environment: wf.Environment(),
		Status: end.State, NodeID: end.NodeID, Error: end.Error, Metadata: metadata,
	}})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), runEndTimeout)
	defer cancel()
	r := &noticeRenderer{resolve: secrets.NewResolver(n.Secrets, environment), ctx: ctx, workflowID: id}
	defer func() { err = r.redact(err) }()

	to := list[notice.Position]
	address, err := r.text(to.URL)
	if err != nil {
		return err
	}
	headers := map[string]string{"Content-Type": "application/json"}
	for name, value := range to.Headers {
		if headers[http.CanonicalHeaderKey(name)], err = r.text(value); err != nil {
			return err
		}
	}
	secret, err := r.text(to.Secret)
	if err != nil {
		return err
	}
	if err := signNotice(headers, secret, end.MessageID(), time.Now(), body); err != nil {
		return err
	}
	return postJSON(ctx, address, headers, string(body), runEndTimeout)
}

// signNotice adds the headers of the Standard Webhooks specification (https://www.standardwebhooks.com):
// the id of the message, the time of the attempt and an HMAC-SHA256 of both and the body.
func signNotice(headers map[string]string, secret, id string, at time.Time, body []byte) error {
	key, err := internalworkflow.RunEndSigningKey(secret)
	if err != nil {
		return err
	}
	timestamp := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(body)
	headers["Webhook-Id"] = id
	headers["Webhook-Timestamp"] = timestamp
	headers["Webhook-Signature"] = "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return nil
}
