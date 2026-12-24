package http_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newMemberSite serves /report only to a session opened by its login form.
func newMemberSite(t *testing.T, elsewhere string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("email") == "ana@example.com" && r.PostFormValue("password") == "p&ss=1 ç" {
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "s3ss10n", Path: "/"})
		}
		http.Redirect(w, r, "/home", http.StatusFound)
	})
	mux.HandleFunc("GET /home", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("home")) })
	mux.HandleFunc("POST /moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere, http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("GET /report", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("session"); err != nil || c.Value != "s3ss10n" {
			http.Error(w, "sign in", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("report"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestDownload_SignsInFirst(t *testing.T) {
	srv, store := newMemberSite(t, ""), newStore()

	out := download(t, store, map[string]any{
		"url": srv.URL + "/report", "file": "report.txt", "loginUrl": srv.URL + "/login",
		"loginUser": "ana@example.com", "loginPassword": "p&ss=1 ç", "loginUserField": "email",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	saved, err := store.Get(context.Background(), "report.txt")
	require.NoError(t, err)
	assert.Equal(t, "report", string(saved))
	assert.NotContains(t, fmt.Sprint(out.Data), "s3ss10n", "the session stays out of the journal")
}

func TestDownload_FailedLoginSavesNothing(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	srv := newMemberSite(t, other.URL)
	tests := map[string]struct {
		path, password, want string
	}{
		"wrong password":            {path: "/login", password: "wrong", want: "no session cookie"},
		"no password":               {path: "/login", password: "", want: "loginPassword"},
		"no such page":              {path: "/nothing", password: "wrong", want: "404"},
		"redirected to other place": {path: "/moved", password: "secret-1", want: "another site"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			store := newStore()

			out := download(t, store, map[string]any{
				"url": srv.URL + "/report", "file": "report.txt", "loginUrl": srv.URL + tt.path,
				"loginUser": "ana@example.com", "loginPassword": tt.password, "loginUserField": "email",
			})

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, fmt.Sprint(out.Data), tt.want)
			assert.NotContains(t, fmt.Sprint(out.Data), "secret-1")
			_, err := store.Get(context.Background(), "report.txt")
			assert.Error(t, err)
		})
	}
	assert.False(t, reached, "the password never leaves the site")
}
