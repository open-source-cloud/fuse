package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// defaultOpenRouterURL is OpenRouter's API, used when the provider has no base URL.
	defaultOpenRouterURL = "https://openrouter.ai/api/v1"
	// decisionAttempts bounds how often one decision request is sent when the backend is busy.
	decisionAttempts = 3
	// decisionRetryDelay is the pause before the first retry; it doubles each time.
	decisionRetryDelay = 500 * time.Millisecond
	// maxDecisionResponse bounds the response read into memory.
	maxDecisionResponse = 1 << 20
	// maxErrorText bounds how much of a backend's error message is kept.
	maxErrorText = 300
)

// QuestionType is a kind of question a decision model answers.
type QuestionType string

const (
	// QuestionYesNo asks for the probability of yes. The API calls it "noul".
	QuestionYesNo QuestionType = "noul"
	// QuestionChoice picks one of several labels.
	QuestionChoice QuestionType = "choice"
	// QuestionScore places the input on an ordered scale.
	QuestionScore QuestionType = "score"
)

// ErrDecisionsNotSupported is returned when a provider has no decision models.
var ErrDecisionsNotSupported = errors.New("provider has no decision models")

// Question is one question about the state of a DecisionRequest.
type Question struct {
	Type         QuestionType `json:"type"`
	Instructions string       `json:"instructions"`
	// Criteria describes the possible answers: a map with "true" and "false" for yes/no, a map from
	// label to description for a choice, an ordered list for a score.
	Criteria any `json:"criteria,omitempty"`
}

// DecisionRequest asks a decision model questions about one state.
type DecisionRequest struct {
	Model     string
	State     any
	Questions map[string]Question
	// ZeroRetention only allows backends that neither keep the request nor train on it.
	ZeroRetention bool
}

// Answer is the reply to one question. Fields that do not apply to the question's type, or that the
// model did not give, are nil. A refused question has none of them.
type Answer struct {
	Type          string             `json:"type"`
	Yes           *float64           `json:"noul"`
	Choice        *string            `json:"choice"`
	Score         *float64           `json:"score"`
	Probabilities map[string]float64 `json:"probabilities"`
}

// Decision is what a decision model answered, by question name.
type Decision struct {
	Answers map[string]Answer
	Usage   Usage
}

// Decider is a provider that serves decision models: models that return the probability of each
// possible answer instead of text. adk-go has no call for them, so Fuse makes the request itself.
type Decider interface {
	Decide(ctx context.Context, req DecisionRequest) (Decision, error)
}

// openRouter is the OpenRouter provider, the only one with a decisions endpoint.
type openRouter struct {
	*provider
}

type decisionBody struct {
	Model     string              `json:"model"`
	State     any                 `json:"state"`
	Questions map[string]Question `json:"questions"`
	Provider  *decisionRouting    `json:"provider,omitempty"`
}

type decisionRouting struct {
	ZeroDataRetention bool   `json:"zdr"`
	DataCollection    string `json:"data_collection"`
}

type decisionResult struct {
	Answers map[string]Answer `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// decisionError is a refused request.
type decisionError struct {
	status  int
	message string
}

func (e *decisionError) Error() string {
	return fmt.Sprintf("decision request failed with status %d: %s", e.status, e.message)
}

func (e *decisionError) temporary() bool {
	return e.status == http.StatusTooManyRequests || e.status >= http.StatusInternalServerError
}

// Decide sends the questions to one decision model, trying again while the backend is busy.
func (p openRouter) Decide(ctx context.Context, req DecisionRequest) (Decision, error) {
	body := decisionBody{Model: req.Model, State: req.State, Questions: req.Questions}
	if req.ZeroRetention {
		body.Provider = &decisionRouting{ZeroDataRetention: true, DataCollection: "deny"}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Decision{}, fmt.Errorf("llm[%s]: encode decision request: %w", p.cfg.Name, err)
	}
	delay := decisionRetryDelay
	for attempt := 1; ; attempt++ {
		decision, err := p.postDecision(ctx, payload)
		var refused *decisionError
		if err == nil || attempt == decisionAttempts || !errors.As(err, &refused) || !refused.temporary() {
			return decision, err
		}
		select {
		case <-ctx.Done():
			return Decision{}, ctx.Err()
		case <-time.After(delay):
			delay *= 2
		}
	}
}

func (p openRouter) postDecision(ctx context.Context, payload []byte) (Decision, error) {
	url := strings.TrimRight(p.cfg.BaseURL, "/") + "/decisions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return Decision{}, fmt.Errorf("llm[%s]: %w", p.cfg.Name, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return Decision{}, fmt.Errorf("llm[%s]: %w", p.cfg.Name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDecisionResponse))
	if err != nil {
		return Decision{}, fmt.Errorf("llm[%s]: read decision: %w", p.cfg.Name, err)
	}
	if resp.StatusCode != http.StatusOK {
		return Decision{}, &decisionError{status: resp.StatusCode, message: errorText(raw)}
	}
	var result decisionResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return Decision{}, fmt.Errorf("llm[%s]: decode decision: %w", p.cfg.Name, err)
	}
	in, out := result.Usage.InputTokens, result.Usage.OutputTokens
	return Decision{
		Answers: result.Answers,
		Usage:   Usage{PromptTokens: in, CompletionTokens: out, TotalTokens: in + out},
	}, nil
}

// errorText returns the message of an OpenRouter error body, or the start of the body.
func errorText(raw []byte) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	text := string(raw)
	if json.Unmarshal(raw, &body) == nil && body.Error.Message != "" {
		text = body.Error.Message
	}
	if len(text) > maxErrorText {
		text = text[:maxErrorText]
	}
	return strings.ToValidUTF8(text, "")
}
