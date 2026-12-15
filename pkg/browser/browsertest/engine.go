// Package browsertest has a fake browser engine for tests.
package browsertest

import (
	"context"
	"fmt"
	"sync"

	"github.com/open-source-cloud/fuse/pkg/browser"
)

// Engine is a fake browser.Engine. Its single session records calls and answers with the
// configured values.
type Engine struct {
	mu         sync.Mutex
	Text       string
	HTMLValue  string
	Rows       []map[string]any
	Fail       map[string]error
	Calls      []string
	LastFields map[string]browser.FieldSelector
	Closed     bool
	url        string
	// Block, when set, makes Goto wait until it is closed, whatever the context says, like a
	// page that hangs.
	Block chan struct{}
}

// NewEngine returns an empty fake engine.
func NewEngine() *Engine { return &Engine{Fail: map[string]error{}} }

// NewSession implements browser.Engine.
func (e *Engine) NewSession(_ context.Context, _ browser.SessionOptions) (browser.Session, error) {
	return &session{e: e}, nil
}

// Close implements browser.Engine.
func (e *Engine) Close() error { return nil }

type session struct{ e *Engine }

func (s *session) record(call, action string) error {
	s.e.mu.Lock()
	defer s.e.mu.Unlock()
	if err := s.e.Fail[action]; err != nil {
		return err
	}
	s.e.Calls = append(s.e.Calls, call)
	return nil
}

func (s *session) Goto(_ context.Context, url string) error {
	if s.e.Block != nil {
		<-s.e.Block
	}
	s.e.mu.Lock()
	s.e.url = url
	s.e.mu.Unlock()
	return s.record("goto "+url, "goto")
}
func (s *session) Click(_ context.Context, sel string) error { return s.record("click "+sel, "click") }
func (s *session) Fill(_ context.Context, sel, v string) error {
	return s.record(fmt.Sprintf("fill %s %s", sel, v), "fill")
}
func (s *session) Press(_ context.Context, sel, k string) error {
	return s.record(fmt.Sprintf("press %s %s", sel, k), "press")
}
func (s *session) WaitFor(_ context.Context, sel string) error {
	return s.record("waitFor "+sel, "waitFor")
}
func (s *session) Text(_ context.Context, sel string) (string, error) {
	return s.e.Text, s.record("text "+sel, "text")
}
func (s *session) HTML(_ context.Context, sel string) (string, error) {
	return s.e.HTMLValue, s.record("html "+sel, "html")
}
func (s *session) Extract(_ context.Context, rows string, fields map[string]browser.FieldSelector) ([]map[string]any, error) {
	s.e.mu.Lock()
	s.e.LastFields = fields
	s.e.mu.Unlock()
	return s.e.Rows, s.record("extract "+rows, "extract")
}
func (s *session) Screenshot(_ context.Context, _ bool) ([]byte, error) {
	return []byte{0x89, 'P', 'N', 'G'}, s.record("screenshot", "screenshot")
}
func (s *session) URL() string {
	s.e.mu.Lock()
	defer s.e.mu.Unlock()
	return s.e.url
}
func (s *session) Title(_ context.Context) (string, error) { return "Example", nil }
func (s *session) Close() error {
	s.e.mu.Lock()
	defer s.e.mu.Unlock()
	s.e.Closed = true
	return nil
}
