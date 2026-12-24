package browser

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/browser"
)

const (
	maxScriptTimeout = 120_000 // milliseconds, the most Cloudflare allows
	// scriptKeepAlive ends the browser soon after the script if closing it fails.
	scriptKeepAlive = 10_000 // milliseconds, the least Cloudflare allows
	stepsMark       = "__RUN__"
)

var (
	// ErrCodeRequired is returned when script has no code
	ErrCodeRequired = errors.New("code is required")
	// ErrScriptTimeout is returned for a script timeout Cloudflare refuses
	ErrScriptTimeout = errors.New("timeout must be at most 120000 milliseconds")
)

// stepsScript is the Playwright code that runs a list of steps. stepsMark is where the list goes.
//
//go:embed steps.js
var stepsScript string

type stepsInput struct {
	Steps       []scriptStep      `json:"steps"`
	UserAgent   string            `json:"userAgent,omitempty"`
	Viewport    *browser.Viewport `json:"viewport,omitempty"`
	StepTimeout int               `json:"stepTimeout,omitempty"`
}

// scriptStep is a step with its fields already split into selector and attribute.
type scriptStep struct {
	browser.Step
	Fields map[string]fieldSelector `json:"fields,omitempty"`
}

type fieldSelector struct {
	Selector  string `json:"selector"`
	Attribute string `json:"attribute"`
}

// runSteps runs the steps of the browser worker's run function (ADR-0037) on Cloudflare.
func runSteps(c *call) (map[string]any, error) {
	in, err := c.steps()
	if err != nil {
		return nil, err
	}
	code, err := stepsCode(in)
	if err != nil {
		return nil, err
	}
	value, err := c.script(code)
	if err != nil {
		return nil, err
	}
	res, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: %w: the steps returned %T", ErrCloudflare, ErrBadAnswer, value)
	}
	out := map[string]any{"url": res["url"], "title": res["title"]}
	return out, c.putValue("results", res["results"], out)
}

func (c *call) steps() (*stepsInput, error) {
	raw, err := json.Marshal(reveal(c.input.GetAnySliceOrDefault("steps", nil)))
	if err != nil {
		return nil, fmt.Errorf("steps: %w", err)
	}
	var steps []browser.Step
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, fmt.Errorf("steps must be a list of {action, ...}: %w", err)
	}
	if err := browser.Validate(steps); err != nil {
		return nil, err
	}
	in := &stepsInput{UserAgent: c.input.GetStr("userAgent"), Steps: make([]scriptStep, len(steps))}
	for i, step := range steps {
		if step.Action == browser.ActionGoto {
			if err := checkURL(step.URL); err != nil {
				return nil, fmt.Errorf("step %d (%s): %w", i, step.Action, err)
			}
		}
		in.Steps[i] = scriptStep{Step: step, Fields: map[string]fieldSelector{}}
		for name, text := range step.Fields {
			in.Steps[i].Fields[name] = fieldSelector(browser.ParseFieldSelector(text))
		}
	}
	if in.StepTimeout, _, err = c.number("stepTimeout"); err != nil {
		return nil, err
	}
	viewport, err := c.input.GetObject("viewport")
	if err != nil || len(viewport) == 0 {
		return in, err
	}
	raw, err = json.Marshal(viewport)
	if err != nil {
		return nil, fmt.Errorf("viewport: %w", err)
	}
	if err := json.Unmarshal(raw, &in.Viewport); err != nil || in.Viewport.Width <= 0 || in.Viewport.Height <= 0 {
		return nil, errors.New("viewport must be {width, height}")
	}
	return in, nil
}

// stepsCode writes the script that runs the steps. The API passes no arguments to a script, so the
// steps are written into the code as JSON, which is also a JavaScript literal.
func stepsCode(in *stepsInput) (string, error) {
	data, err := json.Marshal(in)
	if err != nil {
		return "", fmt.Errorf("encode steps: %w", err)
	}
	return strings.Replace(strings.TrimSpace(stepsScript), stepsMark, string(data), 1), nil
}

func script(c *call) (map[string]any, error) {
	code := c.input.GetStr("code")
	if strings.TrimSpace(code) == "" {
		return nil, ErrCodeRequired
	}
	a, err := c.sendScript(code)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	// A script that returns bytes answers with them, and one that returns a value with JSON.
	if a.contentType != "application/json" {
		return out, c.putBinary(a, out)
	}
	value, err := c.result(a)
	if err != nil {
		return nil, err
	}
	return out, c.putValue("result", value, out)
}

func (c *call) script(code string) (any, error) {
	a, err := c.sendScript(code)
	if err != nil {
		return nil, err
	}
	return c.result(a)
}

func (c *call) sendScript(code string) (*answer, error) {
	body := map[string]any{"code": code, "library": "playwright"}
	timeout, ok, err := c.number("timeout")
	if err != nil {
		return nil, err
	}
	if timeout > maxScriptTimeout {
		return nil, ErrScriptTimeout
	}
	if ok {
		body["timeout"] = timeout
	}
	return c.post("script", url.Values{"keep_alive": {strconv.Itoa(scriptKeepAlive)}}, body)
}
