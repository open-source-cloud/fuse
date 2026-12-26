package higgsfield_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/higgsfield"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	apiKey = "id:secret"
	model  = "meta/muse-image-2.0/text-to-image"
	png    = "\x89PNG\r\n\x1a\n and the rest"
)

// sent is a request the package made.
type sent struct {
	call, auth, key, body string
}

// fake is a Higgsfield that keeps the calls. The addresses it gives are its own.
type fake struct {
	t      *testing.T
	server *httptest.Server
	store  *files.Store
	price  string
	// ends are the last answers of the generations, in the order they start.
	ends []string
	// busy are answers given before the real ones, by call.
	busy map[string][]int
	// host replaces the address of the API in the status address.
	host    string
	timeout time.Duration

	mu    sync.Mutex
	calls []sent
	made  map[string]int // generations by key
	looks int
}

func newFake(t *testing.T, ends ...string) *fake {
	f := &fake{t: t, store: cloudtest.NewStore(), price: `"0.094"`, ends: ends, busy: map[string][]int{}, made: map[string]int{}}
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, err := io.ReadAll(r.Body)
	assert.NoError(f.t, err)
	call := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, sent{call: call, auth: r.Header.Get("Authorization"), key: r.Header.Get("Idempotency-Key"), body: string(body)})
	if codes := f.busy[call]; len(codes) > 0 {
		f.busy[call] = codes[1:]
		http.Error(w, `{"detail":{"code":"x","message":"come back later"}}`, codes[0])
		return
	}
	switch {
	case strings.HasPrefix(call, "POST /estimate/"):
		f.answer(w, `{"usd":`+f.price+`}`)
	case call == "POST /files/generate-upload-url":
		f.answer(w, `{"public_url":"https://cdn.example.com/in.png","upload_url":"`+f.server.URL+`/put","upload_headers":{"x-amz-tagging":"a=b"}}`)
	case call == "PUT /put":
		assert.Equal(f.t, "a=b", r.Header.Get("x-amz-tagging"))
	case strings.HasPrefix(call, "GET /requests/"):
		f.looks++
		end := f.ends[int(r.URL.Path[len("/requests/")]-'0')]
		if f.looks == 1 && end != "" {
			end = `{"status":"in_progress"}`
		}
		if end == "" {
			end = `{"status":"queued"}`
		}
		f.answer(w, end)
	case strings.HasSuffix(call, "/cancel"):
		w.WriteHeader(http.StatusAccepted)
	case strings.HasPrefix(call, "GET /out/"):
		_, _ = io.WriteString(w, png)
	default:
		f.start(w, r)
	}
}

// start makes a generation, or gives back the one that the key made before.
func (f *fake) start(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	n, known := f.made[key]
	if !known {
		n = len(f.made)
		f.made[key] = n
	}
	host := f.host
	if host == "" {
		host = f.server.URL
	}
	id := string(rune('0' + n))
	f.answer(w, `{"status":"queued","request_id":"`+id+`","status_url":"`+host+`/requests/`+id+`/status","cancel_url":"`+host+`/requests/`+id+`/cancel"}`)
}

func (f *fake) answer(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, strings.ReplaceAll(body, "HOST", f.server.URL))
}

// run executes a function and returns its output, or its error.
func (f *fake) run(function string, input map[string]any) (map[string]any, string) {
	f.t.Helper()
	data := map[string]any{"apiKey": apiKey, "model": model, "prompt": "a cat", "maxUsd": 0.1, "output": "ads/cat"}
	for k, v := range input {
		data[k] = v
	}
	in, err := workflow.NewFunctionInputWith(data)
	require.NoError(f.t, err)
	pkg := higgsfield.New(higgsfield.Options{Files: f.store, BaseURL: f.server.URL, PollEvery: time.Millisecond, Timeout: f.timeout})
	done := make(chan workflow.FunctionOutput, 1)
	for _, fn := range pkg.Functions {
		if fn.ID != function {
			continue
		}
		_, err := fn.Function(&workflow.ExecutionInfo{StepKey: "step", Input: in, Finish: func(out workflow.FunctionOutput) { done <- out }})
		require.NoError(f.t, err)
	}
	select {
	case out := <-done:
		if out.Status == workflow.FunctionError {
			return nil, out.Data["error"].(string)
		}
		return out.Data, ""
	case <-time.After(10 * time.Second):
		f.t.Fatal("the function did not end")
		return nil, ""
	}
}

// did returns the calls that start with a text.
func (f *fake) did(prefix string) []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var found []sent
	for _, c := range f.calls {
		if strings.HasPrefix(c.call, prefix) {
			found = append(found, c)
		}
	}
	return found
}

const oneImage = `{"status":"completed","images":[{"url":"HOST/out/a.png"}]}`

func TestGenerate_AsksThePriceAndSavesTheFile(t *testing.T) {
	f := newFake(t, oneImage)

	out, failed := f.run("generate", map[string]any{"params": map[string]any{"aspect_ratio": "9:16"}})

	require.Empty(t, failed)
	assert.Equal(t, map[string]any{"file": "ads/cat.png", "files": []string{"ads/cat.png"}, "usd": 0.094, "requestId": "0"}, out)
	saved, err := f.store.Get(t.Context(), "ads/cat.png")
	require.NoError(t, err)
	assert.Equal(t, png, string(saved))
	made := f.did("POST /" + model)
	require.Len(t, made, 1)
	assert.Equal(t, "Key "+apiKey, made[0].auth)
	assert.Equal(t, "step-1", made[0].key)
	assert.JSONEq(t, `{"prompt":"a cat","aspect_ratio":"9:16"}`, made[0].body)
	assert.JSONEq(t, made[0].body, f.did("POST /estimate/" + model)[0].body)
	assert.Empty(t, f.did("GET /out/")[0].auth, "the key goes to the API only")
}

func TestGenerate_NamesTheFiles(t *testing.T) {
	tests := []struct {
		name, end, output string
		want              []string
	}{
		{"several", `{"status":"completed","images":[{"url":"HOST/out/a.jpg"},{"url":"HOST/out/b.jpg"}]}`, "ads/cat", []string{"ads/cat-1.jpg", "ads/cat-2.jpg"}},
		{"another extension", `{"status":"completed","video":{"url":"HOST/out/a.mp4?signature=x"}}`, "ads/cat.mov", []string{"ads/cat.mp4"}},
		{"the same sound twice", `{"status":"completed","audio":{"url":"HOST/out/a.mp3"},"audios":[{"url":"HOST/out/a.mp3"}]}`, "v1.2", []string{"v1.2.mp3"}},
		{"another field", `{"status":"completed","zip":{"url":"HOST/out/a.zip"},"video":{"url":"HOST/out/a.mp4"}}`, "cat", []string{"cat-1.mp4", "cat-2.zip"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, failed := newFake(t, tt.end).run("generate", map[string]any{"output": tt.output})

			require.Empty(t, failed)
			assert.Equal(t, tt.want, out["files"])
		})
	}
}

func TestGenerate_TooExpensive_MakesNothing(t *testing.T) {
	f := newFake(t, oneImage)
	f.price = "0.11"

	_, failed := f.run("generate", nil)

	assert.Equal(t, "the generation costs US$ 0.11, more than maxUsd (0.1): nothing was made", failed)
	assert.Empty(t, f.did("POST /"+model))
}

func TestGenerate_WithoutAPrice_MakesNothing(t *testing.T) {
	f := newFake(t, oneImage)
	f.price = "null"

	_, failed := f.run("generate", nil)

	assert.Contains(t, failed, "did not tell the price")
	assert.Empty(t, f.did("POST /"+model))
}

func TestGenerate_FailedIsTriedAgain(t *testing.T) {
	f := newFake(t, `{"status":"failed","error":"boom"}`, `{"status":"canceled"}`, oneImage)

	out, failed := f.run("generate", nil)

	require.Empty(t, failed)
	assert.Equal(t, "2", out["requestId"])
	made := f.did("POST /" + model)
	require.Len(t, made, 3)
	assert.Equal(t, []string{"step-1", "step-2", "step-3"}, []string{made[0].key, made[1].key, made[2].key})
}

func TestGenerate_FailedTooOften_TellsWhy(t *testing.T) {
	boom := `{"status":"failed","error":"boom"}`
	f := newFake(t, boom, boom, boom)

	_, failed := f.run("generate", nil)

	assert.Contains(t, failed, "failed boom")
	assert.Len(t, f.did("POST /"+model), 3)
}

func TestGenerate_Refused_IsNotTriedAgain(t *testing.T) {
	f := newFake(t, `{"status":"nsfw"}`)

	_, failed := f.run("generate", nil)

	assert.Contains(t, failed, "moderation refused")
	assert.Len(t, f.did("POST /"+model), 1)
}

func TestGenerate_SendsFilesOnce(t *testing.T) {
	f := newFake(t, oneImage)
	_, err := f.store.Put(t.Context(), "in/a.png", []byte(png))
	require.NoError(t, err)
	input := map[string]any{"files": map[string]any{"image_urls": []any{"in/a.png"}, "mask_url": "in/a.png"}}

	_, failed := f.run("generate", input)
	require.Empty(t, failed)
	_, failed = f.run("generate", input)
	require.Empty(t, failed)

	made := f.did("POST /" + model)
	require.Len(t, made, 2)
	assert.JSONEq(t, `{"prompt":"a cat","image_urls":["https://cdn.example.com/in.png"],"mask_url":"https://cdn.example.com/in.png"}`, made[0].body)
	assert.Equal(t, made[0], made[1], "a step that runs again asks for the same generation")
	puts := f.did("PUT /put")
	require.Len(t, puts, 2, "one for each parameter, and none for the second run")
	assert.Equal(t, png, puts[0].body)
	assert.Empty(t, puts[0].auth)
}

func TestGenerate_Timeout(t *testing.T) {
	t.Run("in line is canceled", func(t *testing.T) {
		f := newFake(t, "")
		f.timeout = 50 * time.Millisecond

		_, failed := f.run("generate", nil)

		assert.Contains(t, failed, "canceled without a charge")
		assert.Len(t, f.did("POST /requests/0/cancel"), 1)
	})
	t.Run("started goes on", func(t *testing.T) {
		f := newFake(t, `{"status":"in_progress"}`)
		f.timeout = 50 * time.Millisecond
		f.busy["POST /requests/0/cancel"] = []int{http.StatusBadRequest}

		_, failed := f.run("generate", nil)

		assert.Contains(t, failed, "running the step again gets the result (request 0)")
	})
}

func TestGenerate_Busy_TriesAgain(t *testing.T) {
	f := newFake(t, oneImage)
	f.busy["POST /"+model] = []int{http.StatusTooManyRequests, http.StatusBadGateway}
	f.busy["GET /requests/0/status"] = []int{http.StatusServiceUnavailable}
	f.busy["GET /out/a.png"] = []int{http.StatusInternalServerError}

	_, failed := f.run("generate", nil)

	require.Empty(t, failed)
	made := f.did("POST /" + model)
	require.Len(t, made, 3)
	assert.Equal(t, made[0], made[2], "with the same key, or two would be made")
}

func TestGenerate_NoBalance_IsNotTriedAgain(t *testing.T) {
	f := newFake(t, oneImage)
	f.busy["POST /"+model] = []int{http.StatusForbidden}

	_, failed := f.run("generate", nil)

	assert.Equal(t, "higgsfield answered 403: come back later", failed)
	assert.Len(t, f.did("POST /"+model), 1)
}

func TestGenerate_AnotherHost_DoesNotGetTheKey(t *testing.T) {
	other := newFake(t, oneImage)
	f := newFake(t, oneImage)
	f.host = other.server.URL

	_, failed := f.run("generate", nil)

	assert.Contains(t, failed, "unexpected address")
	assert.Empty(t, other.did(""))
}

func TestGenerate_CannotSave_MakesNothing(t *testing.T) {
	f := newFake(t, oneImage)
	f.store = nil

	_, failed := f.run("generate", nil)

	assert.Contains(t, failed, "no object store")
	assert.Empty(t, f.did(""))
}

func TestGenerate_WrongInputs(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
		want  string
	}{
		{"key without a secret", map[string]any{"apiKey": "id"}, "apiKey must be"},
		{"model that leaves the API", map[string]any{"model": "../requests"}, "model must be"},
		{"model with a query", map[string]any{"model": "a/b?c"}, "model must be"},
		{"no limit", map[string]any{"maxUsd": nil}, "maxUsd is required"},
		{"limit of zero", map[string]any{"maxUsd": 0}, "maxUsd is required"},
		{"no output", map[string]any{"output": ""}, "output: "},
		{"params as a list", map[string]any{"params": []any{"a"}}, "params must be"},
		{"file that is not there", map[string]any{"files": map[string]any{"image_url": "no.png"}}, "files.image_url: file not found"},
		{"number for a file", map[string]any{"files": map[string]any{"image_url": 1}}, "files.image_url: must be a file key"},
		{"file of another type", map[string]any{"files": map[string]any{"audio_url": "in/a.mp3"}}, "files.audio_url: in/a.mp3: higgsfield takes PNG"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, oneImage)
			_, err := f.store.Put(t.Context(), "in/a.mp3", []byte("ID3 sound"))
			require.NoError(t, err)

			_, failed := f.run("generate", tt.input)

			assert.Contains(t, failed, tt.want)
			assert.Empty(t, f.did("POST /"+model))
		})
	}
}

func TestEstimate_MakesNothing(t *testing.T) {
	f := newFake(t)

	out, failed := f.run("estimate", nil)

	require.Empty(t, failed)
	assert.Equal(t, map[string]any{"usd": 0.094}, out)
	assert.Empty(t, f.did("POST /"+model))
}

func TestErrorDetail_ReadsEachForm(t *testing.T) {
	tests := map[string]string{
		`{"detail":"Invalid credentials"}`:                "Invalid credentials",
		`{"detail":{"code":"x","message":"Queue full"}}`:  "Queue full",
		`{"detail":[{"loc":["prompt"],"msg":"missing"}]}`: `[{"loc":["prompt"],"msg":"missing"}]`,
		`<html>`: "<html>",
		``:       "Unauthorized",
	}
	for body, want := range tests {
		t.Run(want, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			f := newFake(t)
			f.server.Close()
			f.server = server

			_, failed := f.run("estimate", nil)

			assert.Equal(t, "ask the price: higgsfield answered 401: "+want, failed)
		})
	}
}
