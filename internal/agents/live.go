package agents

import (
	"sync"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Live passes on what agents are writing right now to the people who watch them on this replica. It
// only makes an answer appear while it is written: everything that matters is in the Store, where
// every replica finds it. The zero value and nil are ready to use.
type Live struct {
	mu      sync.Mutex
	watches map[SessionKey]map[*Watch]struct{}
}

// Draft is the text of a model turn that is not saved yet.
type Draft struct {
	Run  RunKey
	Turn int
	// Text is all of the turn's text so far.
	Text string
}

// Watch receives the drafts of one conversation.
type Watch struct {
	// Changed gets a value when there may be something new, here or in the Store.
	Changed chan struct{}

	live   *Live
	key    SessionKey
	drafts map[workflow.ID]Draft
}

// Watch starts watching a conversation. The caller must close the watch.
func (l *Live) Watch(conversation SessionKey) *Watch {
	w := &Watch{Changed: make(chan struct{}, 1), live: l, key: conversation, drafts: make(map[workflow.ID]Draft)}
	if l == nil {
		return w
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.watches == nil {
		l.watches = make(map[SessionKey]map[*Watch]struct{})
	}
	if l.watches[conversation] == nil {
		l.watches[conversation] = make(map[*Watch]struct{})
	}
	l.watches[conversation][w] = struct{}{}
	return w
}

// Close stops watching.
func (w *Watch) Close() {
	if w.live == nil {
		return
	}
	w.live.mu.Lock()
	defer w.live.mu.Unlock()
	delete(w.live.watches[w.key], w)
	if len(w.live.watches[w.key]) == 0 {
		delete(w.live.watches, w.key)
	}
}

// Draft returns the latest draft of a workflow in the conversation.
func (w *Watch) Draft(id workflow.ID) (Draft, bool) {
	if w.live == nil {
		return Draft{}, false
	}
	w.live.mu.Lock()
	defer w.live.mu.Unlock()
	d, ok := w.drafts[id]
	return d, ok
}

// Watched reports whether somebody watches the conversation on this replica.
func (l *Live) Watched(conversation SessionKey) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.watches[conversation]) > 0
}

// Publish shows the draft to everyone who watches the conversation. It never waits for them.
func (l *Live) Publish(conversation SessionKey, draft Draft) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for w := range l.watches[conversation] {
		w.drafts[draft.Run.WorkflowID] = draft
		w.wake()
	}
}

// Wake tells everyone who watches the conversation to look at the Store.
func (l *Live) Wake(conversation SessionKey) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for w := range l.watches[conversation] {
		w.wake()
	}
}

func (w *Watch) wake() {
	select {
	case w.Changed <- struct{}{}:
	default: // a wake is already waiting
	}
}
