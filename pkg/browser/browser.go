// Package browser defines the browser automation seam of ADR-0025 and the step runner used by
// the browser worker (ADR-0037). Engines (Playwright today) implement Engine and Session; Run
// executes a list of steps against one session that never outlives the call.
package browser

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Step actions.
const (
	ActionGoto       = "goto"
	ActionClick      = "click"
	ActionFill       = "fill"
	ActionPress      = "press"
	ActionWaitFor    = "waitFor"
	ActionText       = "text"
	ActionHTML       = "html"
	ActionExtract    = "extract"
	ActionScreenshot = "screenshot"
)

// MaxSteps bounds the steps of one run, so one call cannot hold a session indefinitely.
const MaxSteps = 50

// ErrInvalidStep is wrapped by every step validation error.
var ErrInvalidStep = errors.New("invalid step")

type (
	// Engine starts browser sessions. It is long-lived and shared; sessions are not.
	Engine interface {
		NewSession(ctx context.Context, opts SessionOptions) (Session, error)
		Close() error
	}

	// SessionOptions configures one session.
	SessionOptions struct {
		UserAgent string
		Viewport  *Viewport
		// StepTimeout bounds each step that waits for the page.
		StepTimeout time.Duration
	}

	// Viewport is the page size in CSS pixels.
	Viewport struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	}

	// Session is one isolated browser context with one page.
	Session interface {
		Goto(ctx context.Context, url string) error
		Click(ctx context.Context, selector string) error
		Fill(ctx context.Context, selector, value string) error
		Press(ctx context.Context, selector, key string) error
		WaitFor(ctx context.Context, selector string) error
		// Text returns the visible text of the first match, or of the page when selector is empty.
		Text(ctx context.Context, selector string) (string, error)
		// HTML returns the outer HTML of the first match, or of the page when selector is empty.
		HTML(ctx context.Context, selector string) (string, error)
		// Extract returns, for every element matching rows (or the page when rows is empty), a
		// map from field name to the text, or attribute, of the field's selector inside it.
		Extract(ctx context.Context, rows string, fields map[string]FieldSelector) ([]map[string]any, error)
		Screenshot(ctx context.Context, fullPage bool) ([]byte, error)
		URL() string
		Title(ctx context.Context) (string, error)
		Close() error
	}

	// FieldSelector says where a field's value is: an element's text, or one of its attributes.
	FieldSelector struct {
		Selector  string
		Attribute string
	}

	// Step is one action of a run.
	Step struct {
		Action   string            `json:"action"`
		URL      string            `json:"url,omitempty"`
		Selector string            `json:"selector,omitempty"`
		Value    string            `json:"value,omitempty"`
		Key      string            `json:"key,omitempty"`
		Fields   map[string]string `json:"fields,omitempty"`
		FullPage bool              `json:"fullPage,omitempty"`
		// File is the key to save a screenshot under. Without it the result is the image as base64.
		File string `json:"file,omitempty"`
		// Name is the key of the step's result in Result.Results. Defaults to the action name.
		Name string `json:"name,omitempty"`
	}

	// Result is what a run returns.
	Result struct {
		URL     string         `json:"url"`
		Title   string         `json:"title"`
		Results map[string]any `json:"results"`
		// Files are the screenshots of the steps with a File, for the caller to save.
		Files []File `json:"-"`
	}

	// File is a screenshot to save.
	File struct {
		Key  string
		Data []byte
	}

	// URLCheck validates a URL before the browser opens it.
	URLCheck func(ctx context.Context, url string) error
)

// ParseFieldSelector reads "selector" or "selector@attribute".
func ParseFieldSelector(s string) FieldSelector {
	if i := strings.LastIndex(s, "@"); i > 0 && !strings.ContainsAny(s[i+1:], " []>.#:") {
		return FieldSelector{Selector: strings.TrimSpace(s[:i]), Attribute: s[i+1:]}
	}
	return FieldSelector{Selector: strings.TrimSpace(s)}
}

// Validate checks the steps before a browser starts.
func Validate(steps []Step) error {
	if len(steps) == 0 {
		return fmt.Errorf("%w: steps must not be empty", ErrInvalidStep)
	}
	if len(steps) > MaxSteps {
		return fmt.Errorf("%w: at most %d steps", ErrInvalidStep, MaxSteps)
	}
	if steps[0].Action != ActionGoto {
		return fmt.Errorf("%w: the first step must be goto", ErrInvalidStep)
	}
	for i, s := range steps {
		if err := validateStep(s); err != nil {
			return fmt.Errorf("%w: step %d (%s): %w", ErrInvalidStep, i, s.Action, err)
		}
	}
	return nil
}

func validateStep(s Step) error {
	if s.File != "" && s.Action != ActionScreenshot {
		return errors.New("only a screenshot can have a file")
	}
	switch s.Action {
	case ActionGoto:
		if s.URL == "" {
			return errors.New("url is required")
		}
	case ActionClick, ActionWaitFor:
		if s.Selector == "" {
			return errors.New("selector is required")
		}
	case ActionFill:
		if s.Selector == "" {
			return errors.New("selector is required")
		}
	case ActionPress:
		if s.Selector == "" || s.Key == "" {
			return errors.New("selector and key are required")
		}
	case ActionExtract:
		if len(s.Fields) == 0 {
			return errors.New("fields are required")
		}
	case ActionText, ActionHTML, ActionScreenshot:
	default:
		return errors.New("unknown action")
	}
	return nil
}

// Run executes the steps in a new session and always closes it.
func Run(ctx context.Context, engine Engine, opts SessionOptions, steps []Step, checkURL URLCheck) (*Result, error) {
	if err := Validate(steps); err != nil {
		return nil, err
	}
	session, err := engine.NewSession(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("start browser session: %w", err)
	}
	defer func() { _ = session.Close() }()

	results := map[string]any{}
	var files []File
	for i, step := range steps {
		value, err := runStep(ctx, session, step, checkURL)
		if err != nil {
			return nil, fmt.Errorf("step %d (%s): %w", i, step.Action, err)
		}
		if png, ok := value.([]byte); ok {
			if step.File == "" {
				value = base64.StdEncoding.EncodeToString(png)
			} else {
				files = append(files, File{Key: step.File, Data: png})
				value = map[string]any{"file": step.File, "contentType": "image/png", "size": len(png)}
			}
		}
		if value != nil {
			name := step.Name
			if name == "" {
				name = step.Action
			}
			results[name] = value
		}
	}

	title, err := session.Title(ctx)
	if err != nil {
		return nil, fmt.Errorf("read title: %w", err)
	}
	return &Result{URL: session.URL(), Title: title, Results: results, Files: files}, nil
}

// runStep runs one step. It returns a value only for steps that read the page.
func runStep(ctx context.Context, s Session, step Step, checkURL URLCheck) (any, error) {
	switch step.Action {
	case ActionGoto:
		if checkURL != nil {
			if err := checkURL(ctx, step.URL); err != nil {
				return nil, err
			}
		}
		return nil, s.Goto(ctx, step.URL)
	case ActionClick:
		return nil, s.Click(ctx, step.Selector)
	case ActionFill:
		return nil, s.Fill(ctx, step.Selector, step.Value)
	case ActionPress:
		return nil, s.Press(ctx, step.Selector, step.Key)
	case ActionWaitFor:
		return nil, s.WaitFor(ctx, step.Selector)
	case ActionText:
		return s.Text(ctx, step.Selector)
	case ActionHTML:
		return s.HTML(ctx, step.Selector)
	case ActionExtract:
		fields := make(map[string]FieldSelector, len(step.Fields))
		for name, sel := range step.Fields {
			fields[name] = ParseFieldSelector(sel)
		}
		rows, err := s.Extract(ctx, step.Selector, fields)
		if err != nil {
			return nil, err
		}
		if step.Selector == "" && len(rows) == 1 {
			return rows[0], nil
		}
		return rows, nil
	case ActionScreenshot:
		return s.Screenshot(ctx, step.FullPage)
	default:
		return nil, fmt.Errorf("%w: unknown action %q", ErrInvalidStep, step.Action)
	}
}
