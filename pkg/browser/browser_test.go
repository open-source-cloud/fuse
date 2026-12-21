package browser_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/browser"
	"github.com/open-source-cloud/fuse/pkg/browser/browsertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		steps   []browser.Step
		wantErr string
	}{
		{name: "empty", steps: nil, wantErr: "must not be empty"},
		{name: "must start with goto", steps: []browser.Step{{Action: browser.ActionText}}, wantErr: "first step must be goto"},
		{name: "goto without url", steps: []browser.Step{{Action: browser.ActionGoto}}, wantErr: "url is required"},
		{name: "click without selector", steps: []browser.Step{{Action: browser.ActionGoto, URL: "https://a"}, {Action: browser.ActionClick}}, wantErr: "selector is required"},
		{name: "press without key", steps: []browser.Step{{Action: browser.ActionGoto, URL: "https://a"}, {Action: browser.ActionPress, Selector: "#q"}}, wantErr: "selector and key"},
		{name: "extract without fields", steps: []browser.Step{{Action: browser.ActionGoto, URL: "https://a"}, {Action: browser.ActionExtract}}, wantErr: "fields are required"},
		{name: "unknown action", steps: []browser.Step{{Action: browser.ActionGoto, URL: "https://a"}, {Action: "scroll"}}, wantErr: "unknown action"},
		{name: "too many steps", steps: append([]browser.Step{{Action: browser.ActionGoto, URL: "https://a"}}, make([]browser.Step, browser.MaxSteps)...), wantErr: "at most"},
		{name: "valid", steps: []browser.Step{{Action: browser.ActionGoto, URL: "https://a"}, {Action: browser.ActionText}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := browser.Validate(tt.steps)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, browser.ErrInvalidStep)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestParseFieldSelector(t *testing.T) {
	assert.Equal(t, browser.FieldSelector{Selector: "a.title", Attribute: "href"}, browser.ParseFieldSelector("a.title@href"))
	assert.Equal(t, browser.FieldSelector{Selector: ".price"}, browser.ParseFieldSelector(".price"))
	assert.Equal(t, browser.FieldSelector{Selector: "a[href^='mailto:x@y']"}, browser.ParseFieldSelector("a[href^='mailto:x@y']"), "an @ inside the selector is not an attribute")
}

func TestRun_ExecutesStepsAndNamesResults(t *testing.T) {
	engine := browsertest.NewEngine()
	engine.Text = "Hello"
	engine.Rows = []map[string]any{{"name": "A"}, {"name": "B"}}

	res, err := browser.Run(context.Background(), engine, browser.SessionOptions{}, []browser.Step{
		{Action: browser.ActionGoto, URL: "https://example.com"},
		{Action: browser.ActionFill, Selector: "#q", Value: "fuse"},
		{Action: browser.ActionClick, Selector: "button"},
		{Action: browser.ActionText, Selector: "h1", Name: "heading"},
		{Action: browser.ActionExtract, Selector: "li", Fields: map[string]string{"name": "span", "link": "a@href"}, Name: "items"},
		{Action: browser.ActionScreenshot},
	}, nil)

	require.NoError(t, err)
	assert.Equal(t, "https://example.com", res.URL)
	assert.Equal(t, "Example", res.Title)
	assert.Equal(t, "Hello", res.Results["heading"])
	assert.Equal(t, []map[string]any{{"name": "A"}, {"name": "B"}}, res.Results["items"])
	assert.Equal(t, "iVBORw==", res.Results["screenshot"], "screenshots are base64")
	assert.Equal(t, []string{"goto https://example.com", "fill #q fuse", "click button", "text h1", "extract li", "screenshot"}, engine.Calls)
	assert.Equal(t, browser.FieldSelector{Selector: "a", Attribute: "href"}, engine.LastFields["link"])
	assert.True(t, engine.Closed, "the session is closed after the run")
}

func TestRun_ExtractWithoutRowsReturnsOneObject(t *testing.T) {
	engine := browsertest.NewEngine()
	engine.Rows = []map[string]any{{"price": "10"}}

	res, err := browser.Run(context.Background(), engine, browser.SessionOptions{}, []browser.Step{
		{Action: browser.ActionGoto, URL: "https://example.com"},
		{Action: browser.ActionExtract, Fields: map[string]string{"price": ".price"}},
	}, nil)

	require.NoError(t, err)
	assert.Equal(t, map[string]any{"price": "10"}, res.Results["extract"])
}

func TestRun_StepErrorClosesTheSession(t *testing.T) {
	engine := browsertest.NewEngine()
	engine.Fail["click"] = errors.New("element not found")

	_, err := browser.Run(context.Background(), engine, browser.SessionOptions{}, []browser.Step{
		{Action: browser.ActionGoto, URL: "https://example.com"},
		{Action: browser.ActionClick, Selector: "#missing"},
	}, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "step 1 (click): element not found")
	assert.True(t, engine.Closed)
}

func TestRun_URLCheckRunsBeforeEveryGoto(t *testing.T) {
	engine := browsertest.NewEngine()
	blocked := errors.New("blocked")

	_, err := browser.Run(context.Background(), engine, browser.SessionOptions{}, []browser.Step{
		{Action: browser.ActionGoto, URL: "https://example.com"},
		{Action: browser.ActionGoto, URL: "http://10.0.0.1/admin"},
	}, func(_ context.Context, url string) error {
		if url == "http://10.0.0.1/admin" {
			return blocked
		}
		return nil
	})

	require.ErrorIs(t, err, blocked)
	assert.Equal(t, []string{"goto https://example.com"}, engine.Calls, "the blocked page is never opened")
}

func TestPublicURLCheck(t *testing.T) {
	ctx := context.Background()
	strict := browser.PublicURLCheck(true)
	open := browser.PublicURLCheck(false)

	assert.ErrorIs(t, strict(ctx, "file:///etc/passwd"), browser.ErrURLNotAllowed)
	assert.ErrorIs(t, open(ctx, "javascript:alert(1)"), browser.ErrURLNotAllowed)
	assert.ErrorIs(t, strict(ctx, "http://127.0.0.1:9090/v1/api-keys"), browser.ErrURLNotAllowed)
	assert.ErrorIs(t, strict(ctx, "http://localhost/"), browser.ErrURLNotAllowed)
	assert.ErrorIs(t, strict(ctx, "http://169.254.169.254/latest/meta-data"), browser.ErrURLNotAllowed)
	assert.NoError(t, open(ctx, "http://127.0.0.1:8080/"), "private addresses are allowed when blocking is off")
}

func TestPublicURLCheck_SharedAddressSpace(t *testing.T) {
	assert.ErrorIs(t, browser.PublicURLCheck(true)(context.Background(), "http://100.100.100.200/"), browser.ErrURLNotAllowed)
}

func TestPublicRequestCheck(t *testing.T) {
	ctx := context.Background()
	check := browser.PublicRequestCheck()

	assert.ErrorIs(t, check(ctx, "http://127.0.0.1:9090/v1/api-keys"), browser.ErrURLNotAllowed)
	assert.ErrorIs(t, check(ctx, "https://10.0.0.5/"), browser.ErrURLNotAllowed)
	assert.ErrorIs(t, check(ctx, "ws://[::1]:9090/socket"), browser.ErrURLNotAllowed)
	assert.ErrorIs(t, check(ctx, "http://0.0.0.0:8080/"), browser.ErrURLNotAllowed)
	assert.NoError(t, check(ctx, "data:text/plain,hello"), "non-network schemes pass")
	assert.NoError(t, check(ctx, "https://93.184.215.14/"), "public addresses pass")
}

func TestIsPublicAddr(t *testing.T) {
	tests := []struct {
		addr   string
		public bool
	}{
		{"93.184.215.14", true},
		{"2606:2800:21f:cb07:6820:80da:af6b:8b2c", true},
		{"127.0.0.1", false},
		{"10.1.2.3", false},
		{"169.254.169.254", false},
		{"100.100.100.200", false},
		{"192.0.0.170", false},
		{"198.18.0.1", false},
		{"224.0.0.1", false},
		{"255.255.255.255", false},
		{"0.1.2.3", false},
		{"::1", false},
		{"fd00::1", false},
		{"fe80::1", false},
		{"::ffff:127.0.0.1", false},
		{"64:ff9b::a9fe:a9fe", false},
		{"64:ff9b:1::1", false},
		{"ff02::1", false},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			assert.Equal(t, tt.public, browser.IsPublicAddr(netip.MustParseAddr(tt.addr)))
		})
	}
}
