package workflow

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strings"
)

// Channels of a failure notice.
const (
	NotifyEmail    = "email"
	NotifyTelegram = "telegram"
	NotifyWhatsApp = "whatsapp"
	NotifyWebhook  = "webhook"
)

// maxFailureNotify is the most destinations one workflow can notify.
const maxFailureNotify = 10

// FailureNoticeInputKey marks the trigger input of a workflow that a failure notice started. Such a
// workflow sends no notice of its own, so a notice can never start a loop.
const FailureNoticeInputKey = "fuseFailureNotice"

// ErrInvalidFailureNotify is returned when a destination of a failure notice is not usable.
var ErrInvalidFailureNotify = errors.New("invalid failure notice")

type (
	// OnFailureConfig says what happens when the workflow ends in error (ADR-0057). It replaces the
	// engine's default (FAILURE_NOTIFY); an empty notify list turns the notices off.
	OnFailureConfig struct {
		Notify []FailureNotify `json:"notify" validate:"required"`
	}

	// FailureNotify is one destination of the notice.
	FailureNotify struct {
		// Channel is email, telegram, whatsapp or webhook.
		Channel string `json:"channel" validate:"required" enums:"email,telegram,whatsapp,webhook"`
		// Input holds the inputs of the channel: those of email/send, telegram/send-message,
		// whatsapp/send-text or whatsapp/send-template, and url, headers and body for a webhook.
		// Strings may hold {{secret:NAME}}, {{credential:ID.FIELD}} and {{failure.FIELD}}.
		Input map[string]any `json:"input" validate:"required"`
	}
)

// requiredNotifyInputs are the inputs each channel cannot work without.
var requiredNotifyInputs = map[string][]string{
	NotifyEmail:    {"from", "to"},
	NotifyTelegram: {"token", "chatId"},
	NotifyWhatsApp: {"token", "phoneNumberId", "to"},
	NotifyWebhook:  {"url"},
}

// ValidateFailureNotify checks a list of destinations. Its errors never quote an input value,
// which can hold a password.
func ValidateFailureNotify(list []FailureNotify) error {
	if len(list) > maxFailureNotify {
		return fmt.Errorf("%w: at most %d destinations", ErrInvalidFailureNotify, maxFailureNotify)
	}
	for i, n := range list {
		required, known := requiredNotifyInputs[n.Channel]
		if !known {
			return fmt.Errorf("%w: notify[%d]: channel must be email, telegram, whatsapp or webhook", ErrInvalidFailureNotify, i)
		}
		for _, name := range required {
			if v := n.Input[name]; v == nil || v == "" {
				return fmt.Errorf("%w: notify[%d]: %s needs the input %q", ErrInvalidFailureNotify, i, n.Channel, name)
			}
		}
		if n.Channel == NotifyWebhook && !isWebURL(n.Input["url"]) {
			return fmt.Errorf("%w: notify[%d]: url must be an http or https address", ErrInvalidFailureNotify, i)
		}
	}
	return nil
}

// isWebURL accepts an address, or a reference that is only resolved when the notice is sent.
func isWebURL(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	if strings.HasPrefix(s, "{{") {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func (c *OnFailureConfig) clone() *OnFailureConfig {
	if c == nil {
		return nil
	}
	notify := make([]FailureNotify, len(c.Notify))
	for i, n := range c.Notify {
		notify[i] = FailureNotify{Channel: n.Channel, Input: maps.Clone(n.Input)}
	}
	return &OnFailureConfig{Notify: notify}
}

// StartedByFailureNotice reports whether the notice about another workflow started this one.
func (w *Workflow) StartedByFailureNotice() bool {
	if marked, _ := w.triggerInput[FailureNoticeInputKey].(bool); marked {
		return true
	}
	// After a restart the trigger input is only in the journal, with the acceptance of the workflow or
	// as the input of the first step.
	entries := w.journal.Entries()
	input, accepted := AcceptedInput(entries)
	if !accepted {
		input, _ = TriggerInput(entries)
	}
	marked, _ := input[FailureNoticeInputKey].(bool)
	return marked
}
