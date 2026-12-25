package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebhookHandler_HandlePost_SvixMessageSentAgain(t *testing.T) {
	// Arrange
	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("key"))
	h := newWebhookHandler(t, &internalworkflow.WebhookConfig{
		Path: "/mail", Secret: secret, Verify: &internalworkflow.WebhookVerify{Type: internalworkflow.WebhookVerifySvix},
	})
	process := &recordingProcess{}
	h.Process = process
	h.config = &config.Config{}
	workflows := repositories.NewMemoryWorkflowRepository()
	h.workflows = workflows
	h.acceptor = newTestAcceptor(h.graphService, workflows)
	post := func(id string) *httptest.ResponseRecorder {
		const body = `{"type":"email.delivered"}`
		sent := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte("key"))
		mac.Write([]byte(id + "." + sent + "." + body))
		r := mux.SetURLVars(httptest.NewRequest(http.MethodPost, "/v1/hooks/mail", strings.NewReader(body)), map[string]string{"path": "mail"})
		r.Header = headers("svix-id", id, "svix-timestamp", sent, "svix-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		require.NoError(t, h.HandlePost(gen.PID{}, w, r))
		return w
	}

	// Act
	first, again, other := post("msg_1"), post("msg_1"), post("msg_2")

	// Assert
	assert.Equal(t, http.StatusOK, first.Code, first.Body)
	assert.Equal(t, http.StatusOK, again.Code, again.Body)
	assert.Equal(t, first.Body.String(), again.Body.String())
	assert.NotEqual(t, first.Body.String(), other.Body.String())
	assert.Len(t, process.sent, 2, "the message sent again starts nothing")
}
