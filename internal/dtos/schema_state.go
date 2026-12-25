package dtos

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

// SchemaStateDTO says whether a workflow is turned on.
type SchemaStateDTO struct {
	Enabled       bool       `json:"enabled" example:"false"`
	DisabledAt    *time.Time `json:"disabledAt,omitempty"`
	DisableReason string     `json:"disableReason,omitempty" example:"The source changed its layout"`
}

// ToSchemaState converts the state of a schema.
func ToSchemaState(disabled *workflow.Disabled) SchemaStateDTO {
	if disabled == nil {
		return SchemaStateDTO{Enabled: true}
	}
	return SchemaStateDTO{DisabledAt: &disabled.At, DisableReason: disabled.Reason}
}

// DisableSchemaRequest is the body of POST /v1/schemas/{schemaID}/disable.
type DisableSchemaRequest struct {
	Reason string `json:"reason,omitempty" example:"The source changed its layout"`
}

// SchemaStateResponse is the answer after a workflow was turned off or on.
type SchemaStateResponse struct {
	SchemaID string `json:"schemaId" example:"my-workflow"`
	SchemaStateDTO
	// UsedBy are the workflows that start this one. Their step fails while it is turned off.
	UsedBy []string `json:"usedBy"`
	// TelegramWebhook is set when the workflow has a Telegram webhook.
	TelegramWebhook *TelegramWebhookResult `json:"telegramWebhook,omitempty"`
}

// DeleteSchemaResponse is the answer after a workflow was deleted.
type DeleteSchemaResponse struct {
	SchemaID string `json:"schemaId" example:"my-workflow"`
	// TelegramWebhook is set when the workflow had a Telegram webhook.
	TelegramWebhook *TelegramWebhookResult `json:"telegramWebhook,omitempty"`
}
