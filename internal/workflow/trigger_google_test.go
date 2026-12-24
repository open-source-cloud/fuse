package workflow_test

import (
	"testing"

	"github.com/go-playground/validator/v10"
	"github.com/stretchr/testify/assert"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

func TestWebhookVerify_GoogleNeedsAudienceAndAccount(t *testing.T) {
	validate := validator.New(validator.WithRequiredStructEnabled())
	complete := workflow.WebhookVerify{Type: "google", Audience: "a", ServiceAccount: "s"}
	assert.NoError(t, validate.Struct(complete))
	assert.NoError(t, validate.Struct(workflow.WebhookVerify{Type: "hmac"}))
	for _, incomplete := range []workflow.WebhookVerify{{Type: "google", Audience: "a"}, {Type: "google", ServiceAccount: "s"}} {
		assert.Error(t, validate.Struct(incomplete))
	}
}
