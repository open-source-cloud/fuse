package resend_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/resend"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

const apiKey = "re_test_key"

// sent is a request the package made
type sent struct {
	call  string // method and path
	query url.Values
	key   string
	kind  string
	body  string
}

type answer struct {
	status int
	body   string
	header http.Header
}

func answered(body string) answer { return answer{body: body} }

var notFound = answer{status: http.StatusNotFound, body: `{"statusCode":404,"name":"not_found","message":"Not found"}`}

// fake answers for Resend, so tests see the real addresses.
type fake struct {
	t       *testing.T
	store   *files.Store
	saver   *saver
	calls   []sent
	answers []answer
}

func newFake(t *testing.T, answers ...answer) *fake {
	return &fake{t: t, store: cloudtest.NewStore(), saver: &saver{}, answers: answers}
}

// RoundTrip gives the answers in order. Without one left, it answers with an id.
func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	require.Equal(f.t, "https://api.resend.com", r.URL.Scheme+"://"+r.URL.Host)
	require.Equal(f.t, "Bearer "+apiKey, r.Header.Get("Authorization"))
	require.NotEmpty(f.t, r.Header.Get("User-Agent"))
	body, err := io.ReadAll(r.Body)
	require.NoError(f.t, err)
	f.calls = append(f.calls, sent{
		call: r.Method + " " + r.URL.EscapedPath(), query: r.URL.Query(), key: r.Header.Get("Idempotency-Key"),
		kind: r.Header.Get("Content-Type"), body: string(body),
	})
	a := answered(`{"id":"id-1"}`)
	if len(f.answers) > 0 {
		a, f.answers = f.answers[0], f.answers[1:]
	}
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.header == nil {
		a.header = http.Header{}
	}
	return &http.Response{StatusCode: a.status, Header: a.header, Request: r, Body: io.NopCloser(strings.NewReader(a.body)), ContentLength: int64(len(a.body))}, nil
}

func (f *fake) run(function string, input map[string]any) workflow.FunctionOutput {
	f.t.Helper()
	name, fn, _ := strings.Cut(function, "/")
	data := map[string]any{"apiKey": apiKey}
	for k, v := range input {
		data[k] = v
	}
	options := resend.Options{Files: f.store, HTTPClient: &http.Client{Transport: f}}
	if f.saver != nil {
		options.Credentials = f.saver
	}
	for _, pkg := range resend.New(options) {
		if pkg.ID == resend.Prefix+name {
			return cloudtest.Run(f.t, pkg, fn, data)
		}
	}
	f.t.Fatalf("package %s not found", name)
	return workflow.FunctionOutput{}
}

func (f *fake) ok(function string, input map[string]any) map[string]any {
	f.t.Helper()
	output := f.run(function, input)
	require.Equal(f.t, workflow.FunctionSuccess, output.Status, output.Data)
	return output.Data
}

func (f *fake) fails(function string, input map[string]any) string {
	f.t.Helper()
	output := f.run(function, input)
	require.Equal(f.t, workflow.FunctionError, output.Status, output.Data)
	data, err := json.Marshal(output.Data)
	require.NoError(f.t, err)
	require.NotContains(f.t, string(data), apiKey)
	return string(data)
}

func (f *fake) made() []string {
	calls := make([]string, len(f.calls))
	for i, c := range f.calls {
		calls[i] = c.call
	}
	return calls
}

// saver keeps the last credential, or fails.
type saver struct {
	cred        *workflow.Credential
	fields      map[string]string
	environment string
	err         error
}

func (s *saver) Save(cred *workflow.Credential, fields map[string]string, environment string) (*workflow.Credential, error) {
	s.cred, s.fields, s.environment = cred, fields, environment
	return cred, s.err
}
