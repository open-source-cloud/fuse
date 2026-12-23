package ocr_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	pdfengine "github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var engine = pdfengine.New(pdfengine.Options{})

func newStore(t *testing.T) *files.Store {
	t.Helper()
	store := files.New(objectstore.NewMemoryObjectStore())
	for _, name := range []string{"scan.pdf", "report.pdf"} {
		data, err := os.ReadFile("../../../pdf/testdata/" + name) //nolint:gosec // G304: names come from the tests
		require.NoError(t, err)
		_, err = store.Put(context.Background(), name, data)
		require.NoError(t, err)
	}
	return store
}

func run(t *testing.T, opts ocr.Options, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	opts.Engine = engine
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	done := make(chan workflow.FunctionOutput, 1)
	for _, f := range ocr.New(opts).Functions {
		if f.ID != fn {
			continue
		}
		info := workflow.NewExecutionInfo("wf", "e", "", input)
		info.Finish = func(out workflow.FunctionOutput) { done <- out }
		result, err := f.Function(info)
		require.NoError(t, err)
		require.True(t, result.Async)
		select {
		case out := <-done:
			return out
		case <-time.After(time.Minute):
			t.Fatal("the function did not finish")
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

func succeed(t *testing.T, opts ocr.Options, fn string, data map[string]any) map[string]any {
	t.Helper()
	out := run(t, opts, fn, data)
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	return out.Data
}

// fakeTesseract writes a program that runs script in place of Tesseract.
func fakeTesseract(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tesseract")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700)) //nolint:gosec // G306: it has to run
	return path
}

const fakeTSV = `cat > /dev/null
printf 'level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n'
printf '4\t1\t1\t1\t1\t0\t0\t0\t9\t9\t-1\t\n'
printf '5\t1\t1\t1\t1\t1\t0\t0\t9\t9\t90\tHello\n'
printf '5\t1\t1\t1\t1\t2\t0\t0\t9\t9\t80\tthere\n'
printf '5\t1\t1\t1\t2\t1\t0\t0\t9\t9\t70\tagain\n'
printf '5\t1\t2\t1\t1\t1\t0\t0\t9\t9\t60\tBye\n'
`

func TestTesseract_ReadsWordsPagesAndConfidence(t *testing.T) {
	opts := ocr.Options{Files: newStore(t), TesseractPath: fakeTesseract(t, fakeTSV)}

	out := succeed(t, opts, ocr.TesseractFunctionID, map[string]any{"file": "scan.pdf", "pages": "[1]", "dpi": 72, "pageMarkers": true})

	want := "Hello there\nagain\n\nBye"
	assert.Equal(t, "{0}"+strings.Repeat("-", 48)+"\n\n"+want, out["text"])
	assert.Equal(t, 2, out["pageCount"])
	assert.InDelta(t, 75, out["confidence"], 0.01)
	assert.Equal(t, []any{map[string]any{"page": 1, "text": want, "confidence": 75.0}}, out["pages"])
}

func TestTesseract_GetsNoSecretsAndNoFileNames(t *testing.T) {
	t.Setenv("DB_POSTGRES_DSN", "postgres://user:hunter2@db/fuse")
	dump := filepath.Join(t.TempDir(), "dump")
	opts := ocr.Options{Files: newStore(t), TesseractPath: fakeTesseract(t, `(echo "$@"; env) > '`+dump+"'\n"+fakeTSV)}

	succeed(t, opts, ocr.TesseractFunctionID, map[string]any{"file": "scan.pdf", "pages": "1", "dpi": 72, "languages": "por"})

	got, err := os.ReadFile(dump) //nolint:gosec // G304: a path of this test
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(got), "stdin stdout -l por --psm 3 --dpi 72 tsv\n"), string(got))
	assert.NotContains(t, string(got), "hunter2")
}

func TestTesseract_Errors(t *testing.T) {
	store := newStore(t)
	_, err := store.Put(context.Background(), "note.txt", []byte("hello"))
	require.NoError(t, err)
	ok := fakeTesseract(t, fakeTSV)
	for name, tc := range map[string]struct {
		program string
		input   map[string]any
		want    string
	}{
		"not installed":   {"/nowhere/tesseract", map[string]any{"file": "scan.pdf"}, "not installed"},
		"path as a lang":  {ok, map[string]any{"file": "scan.pdf", "languages": "../../etc/x"}, "language codes"},
		"option as lang":  {ok, map[string]any{"file": "scan.pdf", "languages": "--help"}, "language codes"},
		"layout":          {ok, map[string]any{"file": "scan.pdf", "layout": 99}, "layout must be"},
		"not an image":    {ok, map[string]any{"file": "note.txt"}, "must be a PDF, PNG or JPEG"},
		"program failure": {fakeTesseract(t, "cat >/dev/null; echo 'no such language' >&2; exit 1"), map[string]any{"file": "scan.pdf", "dpi": 72}, "page 1: tesseract: exit status 1: no such language"},
	} {
		t.Run(name, func(t *testing.T) {
			out := run(t, ocr.Options{Files: store, TesseractPath: tc.program}, ocr.TesseractFunctionID, tc.input)
			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tc.want)
		})
	}
}

func TestTesseract_StopsAtTheTimeLimit(t *testing.T) {
	opts := ocr.Options{Files: newStore(t), TesseractPath: fakeTesseract(t, "exec sleep 60"), Timeout: 8 * time.Second}
	started := time.Now()

	out := run(t, opts, ocr.TesseractFunctionID, map[string]any{"file": "scan.pdf", "dpi": 72})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "OCR_TIMEOUT")
	assert.Less(t, time.Since(started), 30*time.Second)
}

// TestTesseract_RealProgram reads a scan with the installed program. CI installs it.
func TestTesseract_RealProgram(t *testing.T) {
	if _, err := exec.LookPath("tesseract"); err != nil {
		t.Skip("tesseract is not installed")
	}

	out := succeed(t, ocr.Options{Files: newStore(t)}, ocr.TesseractFunctionID, map[string]any{"file": "scan.pdf", "languages": "eng"})

	assert.Contains(t, out["text"], "Monthly Report")
	assert.Contains(t, out["text"], "20/11/2026")
	assert.Greater(t, out["confidence"], 80.0)
	assert.Len(t, out["pages"], 2)
}

// datalabServer answers like the Datalab API. poll gets the number of the check, from 1.
func datalabServer(t *testing.T, submit func(r *http.Request) map[string]any, poll func(n int32, w http.ResponseWriter)) ocr.Options {
	t.Helper()
	var checks atomic.Int32
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	start := func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "key-1", r.Header.Get("X-API-Key"))
		answer := submit(r)
		if _, ok := answer["request_check_url"]; !ok {
			answer["request_check_url"] = server.URL + "/api/v1/check/r1"
		}
		_ = json.NewEncoder(w).Encode(answer)
	}
	mux.HandleFunc("POST /api/v1/convert", start)
	mux.HandleFunc("POST /api/v1/extract", start)
	mux.HandleFunc("GET /api/v1/check/r1", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "key-1", r.Header.Get("X-API-Key"))
		poll(checks.Add(1), w)
	})
	return ocr.Options{Files: newStore(t), DatalabBase: server.URL + "/api/v1", PollEvery: time.Millisecond}
}

func TestDatalab_ConvertsPagesAndReportsCost(t *testing.T) {
	marker := func(n string) string { return "{" + n + "}" + strings.Repeat("-", 48) }
	opts := datalabServer(t, func(r *http.Request) map[string]any {
		assert.Equal(t, "accurate", r.FormValue("mode"))
		assert.Equal(t, "true", r.FormValue("paginate"))
		assert.Equal(t, "1,0", r.FormValue("page_range"), "Datalab counts pages from 0")
		file, header, err := r.FormFile("file")
		if assert.NoError(t, err) {
			head := make([]byte, 5)
			_, _ = io.ReadFull(file, head)
			assert.Equal(t, "%PDF-", string(head))
			assert.Equal(t, "scan.pdf", header.Filename)
			assert.Equal(t, "application/pdf", header.Header.Get("Content-Type"))
		}
		return map[string]any{"success": true, "request_id": "r1"}
	}, func(n int32, w http.ResponseWriter) {
		switch n {
		case 1:
			_, _ = w.Write([]byte(`{"status":"processing"}`))
		case 2:
			w.WriteHeader(http.StatusBadGateway) // a check is safe to repeat
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "complete", "success": true, "page_count": 2, "parse_quality_score": 4.5,
				"cost_breakdown": map[string]any{"final_cost_cents": 1.2},
				"markdown":       "\n\n" + marker("0") + "\n\n# One\n\n" + marker("1") + "\n\nTwo\n",
			})
		}
	})

	out := succeed(t, opts, ocr.DatalabFunctionID, map[string]any{"apiKey": "key-1", "file": "scan.pdf", "pages": "2,1", "mode": "accurate"})

	assert.Equal(t, "# One\n\nTwo", out["markdown"])
	assert.Equal(t, []any{map[string]any{"page": 1, "markdown": "# One"}, map[string]any{"page": 2, "markdown": "Two"}}, out["pages"])
	assert.InDelta(t, 4.5, out["qualityScore"], 0.001)
	assert.InDelta(t, 1.2, out["costCents"], 0.001)
	assert.Equal(t, 2, out["pageCount"])
	assert.Equal(t, "r1", out["requestId"])
}

func TestDatalabExtract_ReturnsTheData(t *testing.T) {
	opts := datalabServer(t, func(r *http.Request) map[string]any {
		assert.JSONEq(t, `{"type":"object","properties":{"total":{"type":"number"}}}`, r.FormValue("page_schema"))
		return map[string]any{"request_id": "r1"}
	}, func(_ int32, w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"status":"complete","success":true,"page_count":1,"extraction_schema_json":"{\"total\": 987}"}`))
	})

	out := succeed(t, opts, ocr.DatalabExtractFunctionID, map[string]any{
		"apiKey": "key-1", "file": "report.pdf",
		"schema": map[string]any{"type": "object", "properties": map[string]any{"total": map[string]any{"type": "number"}}},
	})

	assert.Equal(t, map[string]any{"total": 987.0}, out["data"])
}

func TestDatalab_Failures(t *testing.T) {
	complete := func(_ int32, w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"status":"complete","success":false,"error":"the file is empty"}`))
	}
	started := func(*http.Request) map[string]any { return map[string]any{"request_id": "r1"} }
	elsewhere := func(*http.Request) map[string]any {
		return map[string]any{"request_id": "r1", "request_check_url": "https://example.com/steal"}
	}

	failed := run(t, datalabServer(t, started, complete), ocr.DatalabFunctionID, map[string]any{"apiKey": "key-1", "file": "report.pdf"})
	moved := run(t, datalabServer(t, elsewhere, complete), ocr.DatalabFunctionID, map[string]any{"apiKey": "key-1", "file": "report.pdf"})
	noKey := run(t, datalabServer(t, started, complete), ocr.DatalabFunctionID, map[string]any{"file": "report.pdf"})

	assert.Contains(t, failed.Data["error"], "the file is empty")
	assert.Contains(t, moved.Data["error"], "unexpected address", "the key is only sent to the API's host")
	assert.Contains(t, noKey.Data["error"], "apiKey is required")
}

func TestDatalab_DoesNotSendAFileTwice(t *testing.T) {
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if sent.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests) // refused, so it was not charged
			return
		}
		w.WriteHeader(http.StatusInternalServerError) // it may have been accepted
	}))
	defer server.Close()
	opts := ocr.Options{Files: newStore(t), DatalabBase: server.URL, PollEvery: time.Millisecond}

	out := run(t, opts, ocr.DatalabFunctionID, map[string]any{"apiKey": "key-1", "file": "report.pdf"})

	assert.Contains(t, out.Data["error"], "datalab answered 500")
	assert.Equal(t, int32(2), sent.Load())
}
