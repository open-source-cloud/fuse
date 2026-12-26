package elevenlabs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultVoices   = 20
	maxVoices       = 100
	maxVoicesAnswer = 20 << 20
)

var errLimit = fmt.Errorf("limit must be from 1 to %d", maxVoices)

// voices lists the voices the account can use. It is free.
func (e *elevenLabsPkg) voices(ctx context.Context, input *workflow.FunctionInput) (map[string]any, error) {
	c, err := e.newClient(input)
	if err != nil {
		return nil, err
	}
	limit, err := whole(input, "limit", defaultVoices)
	if err != nil {
		return nil, err
	}
	if limit < 1 || limit > maxVoices {
		return nil, errLimit
	}
	query := url.Values{"page_size": {strconv.Itoa(limit)}, "include_total_count": {"false"}}
	for _, name := range []string{"search", "language"} {
		if v := strings.TrimSpace(input.GetStr(name)); v != "" {
			query.Set(name, v)
		}
	}
	res, err := c.send(ctx, http.MethodGet, "/v2/voices", query, nil)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Voices []struct {
			ID          string         `json:"voice_id"`
			Name        string         `json:"name"`
			Category    string         `json:"category"`
			Description string         `json:"description"`
			Labels      map[string]any `json:"labels"`
			PreviewURL  string         `json:"preview_url"`
		} `json:"voices"`
	}
	if err := readJSON(res, maxVoicesAnswer, &answer); err != nil {
		return nil, err
	}
	found := make([]map[string]any, len(answer.Voices))
	for i, v := range answer.Voices {
		found[i] = map[string]any{
			"id": v.ID, "name": v.Name, "category": v.Category, "description": v.Description,
			"labels": v.Labels, "previewUrl": v.PreviewURL,
		}
	}
	return map[string]any{"voices": found}, nil
}

// readJSON reads the whole answer into v and closes it.
func readJSON(res *http.Response, limit int64, v any) error {
	defer func() { _ = res.Body.Close() }()
	data, err := cloud.ReadLimited(res.Body, res.ContentLength, limit)
	if err != nil {
		return fmt.Errorf("read the answer of elevenlabs: %w", err)
	}
	if json.Unmarshal(data, v) != nil {
		return errors.New("elevenlabs gave an answer that is not the expected JSON")
	}
	return nil
}
