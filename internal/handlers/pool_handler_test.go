package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"ergo.services/ergo/meta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePool answers each request in a goroutine, as the actors of a pool do.
type fakePool struct {
	gen.MetaProcess
	answer func(w http.ResponseWriter, r *http.Request)
	work   sync.WaitGroup
}

func (p *fakePool) Log() gen.Log { return silentLog{} }

func (p *fakePool) Send(_ any, message any) error {
	request := message.(meta.MessageWebRequest)
	p.work.Go(func() {
		p.answer(request.Response, request.Request)
		request.Done()
	})
	return nil
}

func poolServer(t *testing.T, timeout time.Duration, answer http.HandlerFunc) *httptest.Server {
	t.Helper()
	pool := &fakePool{answer: answer}
	handler := NewPoolHandler(meta.WebHandlerOptions{Worker: "pool", RequestTimeout: timeout})
	require.NoError(t, handler.Init(pool))
	server := httptest.NewServer(NewLaterMiddleware(handler))
	t.Cleanup(func() {
		server.Close()
		pool.work.Wait()
	})
	return server
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	res, err := http.Get(url) //nolint:gosec,noctx // a test server
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res, string(body)
}

func TestPoolHandler_SendsTheReplyOfTheActor(t *testing.T) {
	server := poolServer(t, time.Minute, func(w http.ResponseWriter, _ *http.Request) {
		_ = writeJSON(w, http.StatusCreated, map[string]string{"id": "a"})
	})

	res, body := get(t, server.URL)

	assert.Equal(t, http.StatusCreated, res.StatusCode)
	assert.Equal(t, "application/json", res.Header.Get("Content-Type"))
	assert.JSONEq(t, `{"id":"a"}`, body)
}

func TestPoolHandler_LeavesTheReplyToReplyLater(t *testing.T) {
	server := poolServer(t, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		replyLater(w, r, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("later"))
		})
	})

	res, body := get(t, server.URL)

	assert.Equal(t, http.StatusAccepted, res.StatusCode)
	assert.Equal(t, "later", body)
}

// An actor that answered at the moment of the timeout stopped the process with "concurrent map
// writes", which nothing can recover from.
func TestPoolHandler_AnAnswerAtTheTimeoutDoesNotStopTheProcess(t *testing.T) {
	const timeout = 2 * time.Millisecond
	server := poolServer(t, timeout, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(timeout)
		_ = writeJSON(w, http.StatusOK, map[string]string{"id": "a"})
	})

	var clients sync.WaitGroup
	for range 16 {
		clients.Go(func() {
			for range 200 {
				res, body := get(t, server.URL)
				if res.StatusCode == http.StatusGatewayTimeout {
					assert.Equal(t, "worker did not answer in time\n", body)
				} else {
					assert.JSONEq(t, `{"id":"a"}`, body)
				}
			}
		})
	}
	clients.Wait()
}
