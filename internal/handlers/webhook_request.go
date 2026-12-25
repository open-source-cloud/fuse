package handlers

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strings"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// authorize decides whether the caller may use the webhook. A signature that does not match is a 400
// on a webhook without auth, as it always was, and a 401 on one with it.
func (h *WebhookHandler) authorize(c *call) error {
	header, err := h.verify(c.request.Context(), c.webhook, c.environment, c.request.Header, c.body)
	switch {
	case errors.Is(err, errSecretUnavailable):
		return err
	case err != nil && c.webhook.Auth == nil:
		refused := refuse(http.StatusBadRequest, BadRequest, err.Error())
		refused.body.Fields = []string{header}
		return refused
	case err != nil:
		return refuse(http.StatusUnauthorized, Unauthorized, err.Error())
	case c.webhook.Auth == nil:
		return nil
	}
	switch c.webhook.Auth.Type {
	case internalworkflow.WebhookAuthAPIKey:
		return h.authorizeKey(c.request)
	case internalworkflow.WebhookAuthBearer:
		return h.authorizeToken(c)
	}
	return nil
}

func (h *WebhookHandler) authorizeKey(r *http.Request) error {
	token, ok := bearerToken(r)
	if !ok {
		return refuse(http.StatusUnauthorized, Unauthorized, "missing API key: send Authorization: Bearer <key>")
	}
	key, err := h.apiKeys.Authenticate(token)
	if errors.Is(err, services.ErrInvalidAPIKey) {
		return refuse(http.StatusUnauthorized, Unauthorized, "invalid API key")
	}
	if err != nil {
		return err
	}
	if !key.Allows(auth.ScopeWrite) {
		return refuse(http.StatusForbidden, Forbidden, "API key lacks the write scope")
	}
	return nil
}

func (h *WebhookHandler) authorizeToken(c *call) error {
	want, err := h.resolve(c.request.Context(), c.environment, c.webhook.Auth.Token)
	if err != nil {
		return errors.Join(errSecretUnavailable, err)
	}
	if want == "" {
		return errSecretUnavailable
	}
	if token, ok := bearerToken(c.request); !ok || !constantTimeEqual(token, want) {
		return refuse(http.StatusUnauthorized, Unauthorized, "missing or invalid token: send Authorization: Bearer <token>")
	}
	return nil
}

// input makes the trigger input from the request, and refuses one that does not fit what the
// workflow declares, with everything that is wrong with it.
func (h *WebhookHandler) input(c *call) (map[string]any, error) {
	typed := c.schema.Input != nil
	if limit := c.webhook.BodyLimit(typed); int64(len(c.body)) > limit {
		return nil, &refusal{status: http.StatusRequestEntityTooLarge, body: tooLargeError(limit)}
	}
	if !typed && c.webhook.Request == nil {
		return h.untypedInput(c.body), nil
	}

	input, err := jsonBody(c, typed)
	if err != nil {
		return nil, err
	}
	var problems datamodel.Problems
	if err := collect(&problems, "", h.contracts.Input(c.schema, input)); err != nil {
		return nil, err
	}
	if request := c.webhook.Request; request != nil {
		query, queryErr := h.contracts.Query(request, c.request.URL.Query())
		if err := collect(&problems, "query", queryErr); err != nil {
			return nil, err
		}
		headers, headersErr := h.contracts.Headers(request, c.request.Header)
		if err := collect(&problems, "headers", headersErr); err != nil {
			return nil, err
		}
		if input == nil {
			input = map[string]any{}
		}
		// Whatever the body had under this name is not from the engine, so it does not stay.
		input[internalworkflow.HTTPRequestKey] = map[string]any{
			"method": c.request.Method, "path": c.webhook.Path, "query": query, "headers": headers,
		}
	}
	if len(problems) > 0 {
		return nil, &refusal{status: http.StatusBadRequest, body: invalidInput(problems)}
	}
	return input, nil
}

// collect adds the problems of one part of the request to all. Any other error is returned.
func collect(all *datamodel.Problems, part string, err error) error {
	var found datamodel.Problems
	if err == nil {
		return nil
	}
	if !errors.As(err, &found) {
		return err
	}
	for _, problem := range found {
		switch {
		case part != "" && problem.Field != "":
			problem.Field = part + "." + problem.Field
		case part != "":
			problem.Field = part
		}
		*all = append(*all, problem)
	}
	return nil
}

// untypedInput reads the body of a webhook that declares nothing: a JSON object is the input, and
// anything else goes in it as text.
func (h *WebhookHandler) untypedInput(body []byte) map[string]any {
	var input map[string]any
	if len(body) > 0 {
		if err := h.BindJSONBytes(body, &input); err != nil {
			input = map[string]any{"body": string(body)}
		}
	}
	return input
}

// jsonBody reads the body of a webhook that declares what it takes, which is JSON and nothing else.
func jsonBody(c *call, typed bool) (map[string]any, error) {
	if len(c.body) == 0 {
		return nil, nil
	}
	if contentType := c.request.Header.Get(contentTypeHeader); !isJSONType(contentType) {
		return nil, refuse(http.StatusUnsupportedMediaType, UnsupportedMediaType, "send the body as JSON, with Content-Type: application/json")
	}
	var value any
	if err := json.Unmarshal(c.body, &value); err != nil {
		return nil, refuse(http.StatusBadRequest, InvalidInput, "the body is not valid JSON: "+err.Error())
	}
	input, isObject := value.(map[string]any)
	switch {
	case isObject:
		return input, nil
	case typed:
		return nil, &refusal{status: http.StatusBadRequest, body: invalidInput(datamodel.Problems{{Message: "the body must be a JSON object"}})}
	default:
		return map[string]any{"body": value}, nil
	}
}

// isJSONType accepts application/json and the types made from it, such as application/ld+json.
func isJSONType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mediaType == applicationJSON || strings.HasSuffix(mediaType, "+json"))
}
