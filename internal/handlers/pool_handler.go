package handlers

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"sync/atomic"

	"ergo.services/ergo/gen"
	"ergo.services/ergo/meta"
)

// NewPoolHandler passes requests to a pool of actors, like meta.CreateWebHandler. An actor writes to
// a reply of its own, which the goroutine of the request sends. With the response itself, an actor
// that answers at the moment of the timeout writes to the headers together with the timeout answer,
// and Go stops the process for that.
func NewPoolHandler(options meta.WebHandlerOptions) meta.WebHandler {
	return &poolHandler{WebHandler: meta.CreateWebHandler(options)}
}

type poolHandler struct {
	meta.WebHandler
}

// Init gives the web handler a process that swaps the response of each request.
func (h *poolHandler) Init(process gen.MetaProcess) error {
	return h.WebHandler.Init(&replySwapper{MetaProcess: process})
}

func (h *poolHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := &pendingReply{ResponseWriter: w}
	h.WebHandler.ServeHTTP(p, r.WithContext(context.WithValue(r.Context(), pendingReplyKey{}, p)))
	if reply := p.reply.Load(); reply != nil && !p.answered {
		reply.sendTo(w)
	}
}

// pendingReplyKey finds the pendingReply of a request, because the web handler wraps the response.
type pendingReplyKey struct{}

// pendingReply is the response the web handler sees. Only the goroutine of the request writes to it.
type pendingReply struct {
	http.ResponseWriter
	answered bool // by the web handler: a timeout or a pool that is gone
	reply    atomic.Pointer[actorReply]
}

func (p *pendingReply) WriteHeader(status int) {
	p.answered = true
	p.ResponseWriter.WriteHeader(status)
}

type replySwapper struct {
	gen.MetaProcess
}

func (s *replySwapper) Send(to any, message any) error {
	request, ok := message.(meta.MessageWebRequest)
	if !ok {
		return s.MetaProcess.Send(to, message)
	}
	pending, ok := request.Request.Context().Value(pendingReplyKey{}).(*pendingReply)
	if !ok {
		return s.MetaProcess.Send(to, message)
	}
	reply, done := &actorReply{header: pending.Header().Clone()}, request.Done
	request.Response = reply
	request.Done = func() {
		pending.reply.Store(reply)
		done()
	}
	return s.MetaProcess.Send(to, request)
}

// actorReply keeps what an actor answers.
type actorReply struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *actorReply) Header() http.Header { return a.header }

func (a *actorReply) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *actorReply) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(b)
}

// sendTo writes the reply. An actor that wrote none leaves it to replyLater.
func (a *actorReply) sendTo(w http.ResponseWriter) {
	maps.Copy(w.Header(), a.header)
	if a.status == 0 {
		return
	}
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body.Bytes())
}
