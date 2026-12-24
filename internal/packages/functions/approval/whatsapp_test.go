package approval_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/whatsapp"
)

// Checks the request that reaches Meta, through the real whatsapp package.
func TestRequest_WhatsAppRequestToTheCloudAPI(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, "Bearer wa-token", r.Header.Get("Authorization"))
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{"messages":[{"id":"wamid.1"}],"contacts":[{"wa_id":"5541999999999"}]}`))
	}))
	defer server.Close()
	pkg := whatsapp.New(whatsapp.Options{APIBase: server.URL})
	send := func(f *fixture) {
		for _, fn := range pkg.Functions {
			switch fn.ID {
			case "send-text":
				f.opts.SendWhatsAppText = fn.Function
			case "send-template":
				f.opts.SendWhatsAppTemplate = fn.Function
			}
		}
		result := f.run(t)
		require.True(t, result.Async, "%v", result.Output.Data)
	}

	send(newFixture(t, map[string]any{"approvers": "5541999999999"}))
	template := newFixture(t, map[string]any{"approvers": "5541999999999", "whatsappTemplate": "approval", "whatsappTemplateLanguage": "pt_BR"})
	send(template)

	require.Len(t, bodies, 2)
	assert.Regexp(t, linkPattern, bodies[0]["text"].(map[string]any)["body"])
	components := bodies[1]["template"].(map[string]any)["components"].([]any)
	button := components[1].(map[string]any)
	assert.Equal(t, "url", button["sub_type"])
	token := button["parameters"].([]any)[0].(map[string]any)["text"].(string)
	assert.Equal(t, template.approval(t).Recipients[0].TokenHash, approval.HashToken(token))
}
