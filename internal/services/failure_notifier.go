package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/failure"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	maxFailureText = 2000
	maxNoticeError = 500

	noticeSweepLimit = 100
	// maxConcurrentNotices caps the notices sent at the same time.
	maxConcurrentNotices = 4
)

// noticeRetryDelays are the waits after each failed attempt. A notice is given up after the last one.
var noticeRetryDelays = []time.Duration{30 * time.Second, 2 * time.Minute}

// errNoticeConfigChanged is stored when the destination a notice was meant for is gone.
var errNoticeConfigChanged = errors.New("the destination was changed or removed before the notice was sent")

type (
	// FailureNotifier tells people that a workflow failed (ADR-0057). It is not a workflow itself,
	// so a notice that fails causes no other notice.
	FailureNotifier interface {
		// Record stores the notices a failed workflow needs. It returns false when there is nobody
		// to tell, or when the workflow already had its notices.
		Record(wf *internalworkflow.Workflow, nodeID, reason string) (bool, error)
		// Deliver sends the recorded notices of a workflow in the background.
		Deliver(workflowID workflow.ID)
	}

	// FailureNotifierOptions are the engine services and settings the notifier uses.
	FailureNotifierOptions struct {
		Failures  repositories.FailureRepository
		Workflows repositories.WorkflowRepository
		Packages  packages.Registry
		Secrets   secrets.SecretStore
		// DefaultNotify is the JSON list used by workflows without their own onFailure.
		DefaultNotify string
		// Environment is where the references of DefaultNotify are resolved.
		Environment string
		PublicURL   string
		// Skip reports whether the search for abandoned notices can wait, as on an idle engine (ADR-0051).
		Skip func(last time.Time) bool
	}

	// DefaultFailureNotifier is the FailureNotifier of the engine.
	DefaultFailureNotifier struct {
		FailureNotifierOptions
		defaults    []internalworkflow.FailureNotify
		retryDelays []time.Duration
		*noticeQueue[failureNoticeKey]
	}

	failureNoticeKey struct {
		workflowID workflow.ID
		position   int
	}
)

// NewFailureNotifier creates the notifier. It fails when the default list is not valid, so a typing
// mistake shows up when the engine starts and not at the first failure.
func NewFailureNotifier(opts FailureNotifierOptions) (*DefaultFailureNotifier, error) {
	n := &DefaultFailureNotifier{
		FailureNotifierOptions: opts,
		retryDelays:            noticeRetryDelays,
		noticeQueue:            newNoticeQueue[failureNoticeKey]("failure", maxConcurrentNotices, opts.Skip),
	}
	n.pending, n.attempt = n.findPending, n.sendOnce
	if opts.DefaultNotify == "" {
		return n, nil
	}
	if err := json.Unmarshal([]byte(opts.DefaultNotify), &n.defaults); err != nil {
		return nil, errors.New("FAILURE_NOTIFY must be a JSON list such as [{\"channel\": \"email\", \"input\": {...}}]")
	}
	if err := internalworkflow.ValidateFailureNotify(n.defaults); err != nil {
		return nil, fmt.Errorf("FAILURE_NOTIFY: %w", err)
	}
	return n, nil
}

// destinations returns who is told about a failure of the schema, and the environment of the
// references in the list.
func (n *DefaultFailureNotifier) destinations(wf *internalworkflow.Workflow) ([]internalworkflow.FailureNotify, string) {
	if own := wf.Schema().OnFailure; own != nil {
		environment := wf.Environment()
		if environment == "" {
			environment = n.Environment
		}
		return own.Notify, environment
	}
	return n.defaults, n.Environment
}

// Record stores the notices of a failed workflow.
func (n *DefaultFailureNotifier) Record(wf *internalworkflow.Workflow, nodeID, reason string) (bool, error) {
	list, _ := n.destinations(wf)
	if len(list) == 0 {
		return false, nil
	}
	if wf.StartedByFailureNotice() {
		log.Warn().Str("workflowId", wf.ID().String()).Msg("a workflow started by a failure notice failed; no notice is sent about it")
		return false, nil
	}
	now := time.Now().UTC()
	f := &failure.Failure{WorkflowID: wf.ID(), NodeID: nodeID, Error: truncateText(reason, maxFailureText), FailedAt: now}
	for i, d := range list {
		f.Notices = append(f.Notices, failure.Notice{Position: i, Channel: d.Channel, Status: failure.StatusPending, NextAttemptAt: now})
	}
	return n.Failures.Create(f)
}

// Deliver sends the pending notices of a workflow in the background.
func (n *DefaultFailureNotifier) Deliver(workflowID workflow.ID) {
	n.spawn(func() {
		f, err := n.Failures.FindByWorkflow(workflowID.String())
		if err != nil {
			log.Error().Err(err).Str("workflowId", workflowID.String()).Msg("failed to load failure notices")
			return
		}
		for _, notice := range f.Notices {
			if notice.Status == failure.StatusPending {
				n.handle(dueNotice[failureNoticeKey]{key: failureNoticeKey{workflowID, notice.Position}, at: notice.NextAttemptAt})
			}
		}
	})
}

func (n *DefaultFailureNotifier) findPending() ([]dueNotice[failureNoticeKey], error) {
	pending, err := n.Failures.FindPending(noticeSweepLimit)
	due := make([]dueNotice[failureNoticeKey], len(pending))
	for i, p := range pending {
		due[i] = dueNotice[failureNoticeKey]{key: failureNoticeKey{p.WorkflowID, p.Position}, at: p.NextAttemptAt}
	}
	return due, err
}

// sendOnce claims the notice and sends it once. It returns when to try again, if at all.
func (n *DefaultFailureNotifier) sendOnce(key failureNoticeKey) (time.Time, bool) {
	workflowID, position := key.workflowID.String(), key.position
	logger := log.With().Str("workflowId", workflowID).Int("notice", position).Logger()

	now := time.Now().UTC()
	claimed, err := n.Failures.Claim(workflowID, position, now, now.Add(noticeLease))
	if err != nil {
		logger.Error().Err(err).Msg("failed to claim a failure notice")
		return time.Time{}, false // the next sweep picks it up
	}
	if !claimed {
		return time.Time{}, false // another node has it
	}
	f, err := n.Failures.FindByWorkflow(workflowID)
	if err != nil {
		logger.Error().Err(err).Msg("failed to load a failure notice")
		return time.Time{}, false
	}
	notice := *f.NoticeAt(position)

	sendErr := n.send(f, notice)
	again := false
	switch {
	case sendErr == nil:
		at := time.Now().UTC()
		notice.Status, notice.SentAt, notice.Error = failure.StatusSent, &at, ""
		logger.Info().Str("channel", notice.Channel).Msg("failure notice sent")
	case notice.Attempts > len(n.retryDelays) || errors.Is(sendErr, errNoticeConfigChanged):
		notice.Status, notice.Error = failure.StatusFailed, truncateText(sendErr.Error(), maxNoticeError)
		logger.Error().Str("channel", notice.Channel).Str("error", notice.Error).Msg("failure notice given up")
	default:
		notice.NextAttemptAt = time.Now().UTC().Add(n.retryDelays[notice.Attempts-1])
		notice.Error, again = truncateText(sendErr.Error(), maxNoticeError), true
		logger.Warn().Str("channel", notice.Channel).Str("error", notice.Error).Msg("failure notice not sent, will try again")
	}
	if err := n.Failures.Update(workflowID, notice); err != nil {
		logger.Error().Err(err).Msg("failed to store the outcome of a failure notice")
		return time.Time{}, false
	}
	return notice.NextAttemptAt, again
}

func truncateText(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}
