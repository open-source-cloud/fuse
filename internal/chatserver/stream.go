package chatserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ag-ui-protocol/ag-ui/sdks/community/go/pkg/core/events"
	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// startWait bounds the wait for a triggered workflow to be saved.
	startWait = 5 * time.Second
	// The store is read often while something happens and seldom while the agent waits for hours. A
	// run on this replica also wakes the stream, so the pause only matters for runs elsewhere.
	firstPoll   = 100 * time.Millisecond
	slowestPoll = 5 * time.Second
	// keepAlive stops proxies from closing a quiet stream.
	keepAlive = 15 * time.Second

	// failedText is all a caller learns about a failure: the error may hold internal details, which
	// the owner of the workflow reads in its trace.
	failedText   = "The workflow ended with an error."
	canceledText = "The workflow was canceled."
)

// errCallerGone ends a stream whose caller cannot be reached.
var errCallerGone = errors.New("the caller is gone")

// stream follows one execution of a conversation and writes what its agents do as AG-UI events.
type stream struct {
	*server
	c     *conversation
	id    pkgworkflow.ID
	runID string
	watch *agents.Watch
	w     http.ResponseWriter
	err   error // the first failed write

	runs    map[pkgworkflow.ExecID]*runCursor
	message openMessage
	wrote   time.Time
}

// runCursor is how far the stream got with one agent run.
type runCursor struct {
	sequence int64
	turns    int
	calls    map[string]string // id of a call in the run -> its id in the stream
}

// openMessage is a message whose end was not written yet.
type openMessage struct {
	key  string // the model turn it belongs to
	id   string
	text string
	part int // counts the messages of the same turn
}

func (s *server) stream(w http.ResponseWriter, r *http.Request, c *conversation, runID, workflowID string, watch *agents.Watch) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Accel-Buffering", "no") // nginx would hold the events back
	h.Set(WorkflowIDHeader, workflowID)
	w.WriteHeader(http.StatusOK)

	st := &stream{
		server: s, c: c, id: pkgworkflow.ID(workflowID), runID: runID, watch: watch, w: w,
		runs: make(map[pkgworkflow.ExecID]*runCursor),
	}
	st.write(events.NewRunStartedEvent(c.threadID, runID))
	if err := st.follow(r.Context()); err != nil && r.Context().Err() == nil && !errors.Is(err, errCallerGone) {
		log.Error().Err(err).Str("workflowID", workflowID).Msg("chat: stream failed")
		st.fail("internal", "The answer could not be read. Follow the run again.")
	}
}

// follow writes events until the execution ends or the caller leaves.
func (st *stream) follow(ctx context.Context) error {
	started, pause := time.Now(), firstPoll
	for {
		// The state is read before the events: whatever was saved before the end is then written.
		state, err := st.state()
		if errors.Is(err, repositories.ErrWorkflowNotFound) && time.Since(started) < startWait {
			state, err = workflow.StateUntriggered, nil
		}
		if err != nil {
			return err
		}
		before := st.wrote
		if err := st.writeNews(ctx); err != nil {
			return err
		}
		if state.IsTerminal() {
			if len(st.runs) == 0 && state == workflow.StateFinished {
				log.Warn().Str("workflowID", st.id.String()).Msg("chat: no agent of the workflow joined the conversation; map the trigger's contextId to its conversation input")
			}
			st.finish(state)
			return st.err
		}
		if st.wrote.After(before) {
			pause = firstPoll
		} else if time.Since(st.wrote) >= keepAlive {
			st.raw(": keep-alive\n\n")
		}
		if st.err != nil {
			return st.err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-st.watch.Changed:
			pause = firstPoll
		case <-time.After(pause):
			pause = min(pause*3/2, slowestPoll)
		}
	}
}

func (st *stream) state() (workflow.State, error) {
	wf, err := st.Workflows.Get(st.id.String())
	if err == nil && wf == nil {
		err = repositories.ErrWorkflowNotFound
	}
	if err != nil {
		return workflow.StateUntriggered, err
	}
	return wf.State(), nil
}

// writeNews writes what the agents of the execution did since the last call.
func (st *stream) writeNews(ctx context.Context) error {
	draft, hasDraft := st.watch.Draft(st.id) // before the events, which may already hold the whole turn
	turns, err := st.Agents.Turns(ctx, st.c.key, agents.TurnFilter{WorkflowID: st.id})
	if err != nil {
		return err
	}
	for _, turn := range turns {
		cursor := st.runs[turn.Run.ExecID]
		if cursor == nil {
			cursor = &runCursor{calls: make(map[string]string)}
			st.runs[turn.Run.ExecID] = cursor
		}
		saved, err := st.Agents.Events(ctx, agents.RunSessionKey(turn.Run.ExecID), agents.EventFilter{AfterSequence: cursor.sequence})
		if err != nil {
			return err
		}
		for _, e := range saved {
			cursor.sequence = e.Sequence
			if err := st.writeSaved(turn.Run.ExecID, cursor, e); err != nil {
				return err
			}
		}
	}
	if hasDraft {
		if cursor := st.runs[draft.Run.ExecID]; cursor != nil && draft.Turn > cursor.turns {
			st.say(turnKey(draft.Run.ExecID, draft.Turn), draft.Text)
		}
	}
	return nil
}

func turnKey(execID pkgworkflow.ExecID, turn int) string { return fmt.Sprintf("%s-%d", execID, turn) }

func (st *stream) writeSaved(execID pkgworkflow.ExecID, cursor *runCursor, e agents.Event) error {
	content, err := decodeTurn(e)
	if err != nil {
		return err
	}
	if content == nil {
		return nil
	}
	if !content.fromModel {
		if st.c.schema.Chat.ShowTools {
			for i, r := range content.results {
				id := fmt.Sprintf("%s-%d-result-%d", execID, e.Sequence, i+1)
				st.write(events.NewToolCallResultEvent(id, cursor.calls[r.id], r.result))
			}
		}
		return nil
	}
	cursor.turns++
	key := turnKey(execID, cursor.turns)
	if content.text != "" {
		st.say(key, content.text)
	}
	st.endMessage()
	if !st.c.schema.Chat.ShowTools {
		return nil
	}
	for i, call := range content.calls {
		id := fmt.Sprintf("%s-call-%d", key, i+1) // models repeat their own ids
		cursor.calls[call.id] = id
		st.write(events.NewToolCallStartEvent(id, call.name))
		st.write(events.NewToolCallArgsEvent(id, call.arguments))
		st.write(events.NewToolCallEndEvent(id))
	}
	return nil
}

// say makes text the text of the message of a model turn. What was already written cannot be taken
// back, so a turn the model started over goes on in a new message.
func (st *stream) say(key, text string) {
	if st.message.key != key {
		st.endMessage()
		st.message = openMessage{key: key}
	} else if st.message.id != "" && !strings.HasPrefix(text, st.message.text) {
		part := st.message.part
		st.endMessage()
		st.message = openMessage{key: key, part: part}
	}
	if st.message.id == "" {
		st.message.part++
		st.message.id = key
		if st.message.part > 1 {
			st.message.id = fmt.Sprintf("%s-%d", key, st.message.part)
		}
		st.write(events.NewTextMessageStartEvent(st.message.id, events.WithRole("assistant")))
	}
	if delta := text[len(st.message.text):]; delta != "" {
		st.write(events.NewTextMessageContentEvent(st.message.id, delta))
		st.message.text = text
	}
}

func (st *stream) endMessage() {
	if st.message.id != "" {
		st.write(events.NewTextMessageEndEvent(st.message.id))
	}
	st.message = openMessage{}
}

func (st *stream) finish(state workflow.State) {
	st.endMessage()
	switch state {
	case workflow.StateFinished:
		st.write(events.NewRunFinishedEventWithOptions(st.c.threadID, st.runID, events.WithSuccessOutcome()))
	case workflow.StateCancelled:
		st.fail("canceled", canceledText)
	default:
		st.fail("failed", failedText)
	}
}

func (st *stream) fail(code, message string) {
	st.endMessage()
	st.write(events.NewRunErrorEvent(message, events.WithErrorCode(code), events.WithRunID(st.runID)))
}

func (st *stream) write(event events.Event) {
	data, err := event.ToJSON()
	if err != nil {
		st.err = errors.Join(st.err, err)
		return
	}
	st.raw("data: " + string(data) + "\n\n") // JSON has no line breaks
}

func (st *stream) raw(frame string) {
	if st.err != nil {
		return
	}
	_, err := st.w.Write([]byte(frame)) //nolint:gosec // G705: an event stream, which no browser shows as a page
	if err == nil {
		err = http.NewResponseController(st.w).Flush()
	}
	if err != nil {
		st.err = fmt.Errorf("%w: %w", errCallerGone, err)
	}
	st.wrote = time.Now()
}
