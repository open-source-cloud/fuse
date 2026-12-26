package ai

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Tool bindings (issue #159). A node can offer a function as a tool with some inputs fixed to
// values the schema author wrote, typically a credential reference. Bound inputs are removed
// from the schema the model sees and filled in by the engine when the tool runs, so a model can
// write the SQL for sql/query without ever producing or seeing the connection string.

const (
	// maxToolBindings caps the bound tools one node may declare.
	maxToolBindings = 16
	// minScrubLen is the shortest resolved value removed from tool errors and results; shorter
	// values (a driver name, a port) would garble the text and are not secrets.
	minScrubLen = 6
)

// bindingName is what providers accept as a tool name.
var bindingName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// toolBinding is one entry of the agent's toolBindings input.
type toolBinding struct {
	Function string
	Bind     map[string]any
	// Name and Description are what the model reads. With a name, one function can be offered
	// several times, for example one tool per sub-workflow.
	Name        string
	Description string
}

// boundTool is a resolved binding, ready to run.
type boundTool struct {
	name    string         // as the node wrote it, may be empty
	written map[string]any // bound inputs as the node wrote them, with references
	values  map[string]any // bound inputs; resolved references are secrets.SecretValue
	secrets []string       // resolved reference values, removed from what goes back to the model
}

// parseToolBindings reads and validates the toolBindings input.
func parseToolBindings(input *workflow.FunctionInput) ([]toolBinding, error) {
	raw := input.GetAnySliceOrDefault("toolBindings", nil)
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxToolBindings {
		return nil, fmt.Errorf("toolBindings: at most %d entries", maxToolBindings)
	}
	out := make([]toolBinding, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("toolBindings[%d]: must be an object", i)
		}
		fn, _ := m["function"].(string)
		if strings.TrimSpace(fn) == "" {
			return nil, fmt.Errorf("toolBindings[%d]: function is required", i)
		}
		name, _ := m["name"].(string)
		if name != "" && !bindingName.MatchString(name) {
			return nil, fmt.Errorf("toolBindings[%d]: name must have 1 to 64 letters, digits, _ or -", i)
		}
		description, _ := m["description"].(string)
		key := cmp.Or(name, fn)
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("toolBindings[%d]: %s is bound twice", i, key)
		}
		seen[key] = struct{}{}
		bind, ok := m["bind"].(map[string]any)
		if !ok || len(bind) == 0 {
			return nil, fmt.Errorf("toolBindings[%d]: bind must be an object with at least one input", i)
		}
		out = append(out, toolBinding{Function: fn, Bind: bind, Name: name, Description: description})
	}
	return out, nil
}

// loadBoundTools resolves each binding's references and adds the bound tools, replacing an
// unbound offer of the same function. A binding that cannot be honored fails the run before the
// model is called.
func (e *agentExecutor) loadBoundTools(ctx context.Context) error {
	if len(e.bindings) == 0 {
		return nil
	}
	e.bound = make(map[string]boundTool, len(e.bindings))
	for _, b := range e.bindings {
		names := make([]string, 0, len(b.Bind))
		for name := range b.Bind {
			names = append(names, name)
		}
		sort.Strings(names)
		desc, err := e.tools.BoundTool(b.Function, names)
		if err != nil {
			return fmt.Errorf("toolBindings: %w", err)
		}
		bt, err := e.resolveBinding(ctx, b)
		if err != nil {
			return err
		}
		if b.Name != "" {
			desc.MangledName = b.Name
		}
		if b.Description != "" {
			desc.Description = b.Description
		}
		t := e.addFunctionTool(desc)
		if b.Name != "" {
			t.id = b.Function + ":" + b.Name
		}
		if t.slow != nil {
			t.slow.bound, t.slow.secrets = b.Bind, bt.secrets
		}
		e.bound[t.name] = bt
	}
	return nil
}

func (e *agentExecutor) resolveBinding(ctx context.Context, b toolBinding) (boundTool, error) {
	bt := boundTool{name: b.Name, written: b.Bind, values: make(map[string]any, len(b.Bind))}
	for name, v := range b.Bind {
		s, ok := v.(string)
		if !ok || (!secrets.HasSecretRef(s) && !secrets.HasCredentialRef(s)) {
			bt.values[name] = v
			continue
		}
		if e.refs == nil {
			return boundTool{}, errors.New("toolBindings: credential references are not available in this engine")
		}
		resolved, err := e.refs.ResolveRefs(ctx, e.environment, s)
		if err != nil {
			// The error names the reference, never a value.
			return boundTool{}, fmt.Errorf("toolBindings: %s input %q: %w", b.Function, name, err)
		}
		bt.values[name] = secrets.NewSecretValue(resolved)
		bt.secrets = append(bt.secrets, secretFragments(resolved)...)
	}
	return bt, nil
}

// withBindings merges the bound inputs over the model's arguments; the model cannot override a
// bound input.
func (bt boundTool) withBindings(args map[string]any) map[string]any {
	out := make(map[string]any, len(args)+len(bt.values))
	for k, v := range args {
		out[k] = v
	}
	for k, v := range bt.values {
		out[k] = v
	}
	return out
}

// secretFragments returns the parts of a resolved value to remove from text: the value itself
// and the password of a connection string: URL style (postgres://user:pw@host), key/value style
// (password=pw) or MySQL style (user:pw@tcp(host)/db).
func secretFragments(v string) []string {
	out := make([]string, 0, 2)
	if len(v) >= minScrubLen {
		out = append(out, v)
	}
	if pw := connectionPassword(v); len(pw) >= minScrubLen/2 {
		out = append(out, pw)
	}
	return out
}

// keywordPassword matches password=... in a key/value connection string (host=db password=x).
var keywordPassword = regexp.MustCompile(`(?i)\bpassword\s*=\s*'?([^\s']+)`)

func connectionPassword(v string) string {
	if m := keywordPassword.FindStringSubmatch(v); m != nil {
		return m[1]
	}
	if strings.Contains(v, "://") {
		if u, err := url.Parse(v); err == nil && u.User != nil {
			pw, _ := u.User.Password()
			return pw
		}
		return ""
	}
	at := strings.LastIndex(v, "@")
	if at <= 0 {
		return ""
	}
	_, pw, ok := strings.Cut(v[:at], ":")
	if !ok {
		return ""
	}
	return pw
}

// scrubAll removes every fragment from s.
func scrubAll(s string, fragments []string) string {
	for _, f := range fragments {
		if f != "" {
			s = strings.ReplaceAll(s, f, "[redacted]")
		}
	}
	return s
}

// scrubData removes fragments from every string in a tool result.
func scrubData(v any, fragments []string) any {
	if len(fragments) == 0 {
		return v
	}
	switch t := v.(type) {
	case string:
		return scrubAll(t, fragments)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = scrubData(val, fragments)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = scrubData(val, fragments)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(t))
		for i, val := range t {
			out[i], _ = scrubData(val, fragments).(map[string]any)
		}
		return out
	default:
		return v
	}
}
