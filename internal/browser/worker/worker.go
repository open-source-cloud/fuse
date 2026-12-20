// Package worker serves the browser package over the worker protocol of ADR-0037: the engine
// calls POST /execute and the worker runs the steps in a fresh browser session.
package worker

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/browser"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

const (
	defaultMaxChars     = 20000
	maxRequestBodyBytes = 1 << 20
	// maxResponseBytes stays under the engine's 16 MB limit on worker answers, so a large
	// result fails with a clear error instead of an answer the engine cuts and cannot decode.
	maxResponseBytes = 15 << 20
)

// Config configures the worker.
type Config struct {
	// Token, when set, must be sent by the engine as "Authorization: Bearer <token>".
	Token string
	// PoolSize is how many sessions run at once. Further calls wait for a free slot.
	PoolSize int
	// RunTimeout bounds one call, waiting for a slot included.
	RunTimeout time.Duration
	// StepTimeout bounds each step that waits for the page.
	StepTimeout time.Duration
	// CheckURL validates every goto URL. Nil allows any URL.
	CheckURL browser.URLCheck
}

// Worker is the HTTP handler of the browser worker.
type Worker struct {
	engine browser.Engine
	cfg    Config
	slots  chan struct{}
	mux    *http.ServeMux
}

// New creates the worker around a running engine.
func New(engine browser.Engine, cfg Config) *Worker {
	if cfg.PoolSize < 1 {
		cfg.PoolSize = 1
	}
	if cfg.RunTimeout <= 0 {
		cfg.RunTimeout = 2 * time.Minute
	}
	w := &Worker{engine: engine, cfg: cfg, slots: make(chan struct{}, cfg.PoolSize), mux: http.NewServeMux()}
	w.mux.HandleFunc("POST "+transport.ExecutePath, w.handleExecute)
	w.mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusOK) })
	return w
}

// ServeHTTP implements http.Handler.
func (w *Worker) ServeHTTP(rw http.ResponseWriter, r *http.Request) { w.mux.ServeHTTP(rw, r) }

func (w *Worker) handleExecute(rw http.ResponseWriter, r *http.Request) {
	if !w.authorized(r) {
		http.Error(rw, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req transport.ExecuteRequest
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, maxRequestBodyBytes)).Decode(&req); err != nil {
		http.Error(rw, "invalid request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.PackageID != PackageID {
		http.Error(rw, fmt.Sprintf("unknown package %q", req.PackageID), http.StatusNotFound)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), w.cfg.RunTimeout)
	defer cancel()

	data, err := w.execute(ctx, req)
	out := workflow.NewFunctionSuccessOutput(data)
	if err != nil {
		log.Warn().Str("error", redactURLs(err.Error())).Str("function", req.FunctionID).Str("workflowID", req.WorkflowID).Msg("browser run failed")
		out = workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()})
	}
	body, err := json.Marshal(out)
	if err == nil && len(body) > maxResponseBytes {
		err = fmt.Errorf("result is %d bytes, over the %d byte limit; read less (selectors, fewer or smaller screenshots)", len(body), maxResponseBytes)
	}
	if err != nil {
		body, _ = json.Marshal(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()}))
	}
	rw.Header().Set("Content-Type", "application/json")
	_, _ = rw.Write(body)
}

func (w *Worker) authorized(r *http.Request) bool {
	if w.cfg.Token == "" {
		return true
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return subtle.ConstantTimeCompare([]byte(got), []byte(w.cfg.Token)) == 1
}

func (w *Worker) execute(ctx context.Context, req transport.ExecuteRequest) (map[string]any, error) {
	switch req.FunctionID {
	case FunctionRun:
		steps, opts, err := parseRun(req.Input)
		if err != nil {
			return nil, err
		}
		return w.run(ctx, steps, opts, func(res *browser.Result) map[string]any {
			return map[string]any{"url": res.URL, "title": res.Title, "results": res.Results}
		})
	case FunctionPageText:
		return w.pageText(ctx, req.Input)
	default:
		return nil, fmt.Errorf("unknown function %q", req.FunctionID)
	}
}

func (w *Worker) pageText(ctx context.Context, input map[string]any) (map[string]any, error) {
	url, _ := input["url"].(string)
	if url == "" {
		return nil, errors.New("url is required")
	}
	selector, _ := input["selector"].(string)
	maxChars := defaultMaxChars
	if n, ok := input["maxChars"].(float64); ok && n > 0 {
		maxChars = int(n)
	}
	steps := []browser.Step{{Action: browser.ActionGoto, URL: url}, {Action: browser.ActionText, Selector: selector}}
	return w.run(ctx, steps, browser.SessionOptions{}, func(res *browser.Result) map[string]any {
		text, _ := res.Results[browser.ActionText].(string)
		cut, truncated := truncate(text, maxChars)
		return map[string]any{"url": res.URL, "title": res.Title, "text": cut, "truncated": truncated}
	})
}

// run waits for a free session slot, runs the steps and shapes the result.
func (w *Worker) run(ctx context.Context, steps []browser.Step, opts browser.SessionOptions, shape func(*browser.Result) map[string]any) (map[string]any, error) {
	if err := browser.Validate(steps); err != nil {
		return nil, err
	}
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	case <-ctx.Done():
		return nil, fmt.Errorf("no free browser session before the timeout: %w", ctx.Err())
	}
	if opts.StepTimeout == 0 {
		opts.StepTimeout = w.cfg.StepTimeout
	}
	res, err := browser.Run(ctx, w.engine, opts, steps, w.cfg.CheckURL)
	if err != nil {
		return nil, err
	}
	return shape(res), nil
}

func parseRun(input map[string]any) ([]browser.Step, browser.SessionOptions, error) {
	var opts browser.SessionOptions
	raw, err := json.Marshal(input["steps"])
	if err != nil {
		return nil, opts, fmt.Errorf("steps: %w", err)
	}
	var steps []browser.Step
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, opts, fmt.Errorf("steps must be a list of {action, ...}: %w", err)
	}
	opts.UserAgent, _ = input["userAgent"].(string)
	if vp, ok := input["viewport"].(map[string]any); ok {
		w, _ := vp["width"].(float64)
		h, _ := vp["height"].(float64)
		if w > 0 && h > 0 {
			opts.Viewport = &browser.Viewport{Width: int(w), Height: int(h)}
		}
	}
	return steps, opts, nil
}

// truncate cuts s to at most n characters.
func truncate(s string, n int) (string, bool) {
	if utf8.RuneCountInString(s) <= n {
		return s, false
	}
	return string([]rune(s)[:n]), true
}

// urlPattern matches URLs inside error text, such as the ones Playwright puts in its errors.
var urlPattern = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>]+`)

// redactURLs keeps scheme, host and path of each URL in s and drops query strings, fragments and
// user info, which can carry tokens, before the text reaches the logs.
func redactURLs(s string) string {
	return urlPattern.ReplaceAllStringFunc(s, func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return "[url]"
		}
		out := u.Scheme + "://" + u.Host + u.EscapedPath()
		if u.RawQuery != "" || u.Fragment != "" {
			out += "?[redacted]"
		}
		return out
	})
}
