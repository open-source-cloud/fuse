package cloudflare_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

const (
	account = "acc123"
	token   = "cf-test-token"
	api     = "https://api.cloudflare.com/client/v4"
)

// sent is a request the package made
type sent struct {
	method, address string // address has no query
	query           url.Values
	header          http.Header
	body            string
}

// form returns the fields of a multipart body, and each file as "name|content type|content".
func (s sent) form(t *testing.T) map[string]string {
	t.Helper()
	_, params, err := mime.ParseMediaType(s.header.Get("Content-Type"))
	require.NoError(t, err)
	reader := multipart.NewReader(strings.NewReader(s.body), params["boundary"])
	parts := map[string]string{}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return parts
		}
		require.NoError(t, err)
		data, err := io.ReadAll(part)
		require.NoError(t, err)
		parts[part.FormName()] = string(data)
		if part.FileName() != "" {
			parts[part.FormName()] = part.FileName() + "|" + part.Header.Get("Content-Type") + "|" + string(data)
		}
	}
}

type answer struct {
	status      int
	contentType string
	body        string
}

// fake answers for every Cloudflare host, so tests see the real addresses.
type fake struct {
	t       *testing.T
	store   *files.Store
	pkgs    map[string]*workflow.Package
	calls   []sent
	answers []answer
}

func newFake(t *testing.T, answers ...answer) *fake {
	f := &fake{t: t, store: cloudtest.NewStore(), pkgs: map[string]*workflow.Package{}, answers: answers}
	for _, pkg := range cloudflare.New(f.store, cloudflare.Options{HTTPClient: &http.Client{Transport: f}}) {
		f.pkgs[strings.TrimPrefix(pkg.ID, cloudflare.Prefix)] = pkg
	}
	return f
}

// RoundTrip gives the answers in order, and repeats the last one.
func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	address := *r.URL
	address.RawQuery = ""
	f.calls = append(f.calls, sent{method: r.Method, address: address.String(), query: r.URL.Query(), header: r.Header, body: string(body)})
	a := answer{body: `{"success":true,"result":{}}`}
	if len(f.answers) > 0 {
		a = f.answers[0]
		if len(f.answers) > 1 {
			f.answers = f.answers[1:]
		}
	}
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.contentType == "" {
		a.contentType = "application/json"
	}
	return &http.Response{
		StatusCode: a.status, Header: http.Header{"Content-Type": {a.contentType}}, Request: r,
		Body: io.NopCloser(bytes.NewReader([]byte(a.body))), ContentLength: int64(len(a.body)),
	}, nil
}

// run calls "package/function" with the shared credential added to the input.
func (f *fake) run(function string, input map[string]any) workflow.FunctionOutput {
	f.t.Helper()
	name, fn, _ := strings.Cut(function, "/")
	pkg := f.pkgs[name]
	require.NotNil(f.t, pkg, name)
	data := map[string]any{"accountId": account, "apiToken": token}
	for k, v := range input {
		data[k] = v
	}
	return cloudtest.Run(f.t, pkg, fn, data)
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
	require.NotContains(f.t, string(data), token)
	return string(data)
}

func (f *fake) last() sent {
	f.t.Helper()
	require.NotEmpty(f.t, f.calls)
	return f.calls[len(f.calls)-1]
}
