package browser

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ErrJobRequired is returned when a crawl function has no job id
var ErrJobRequired = errors.New("jobId is required")

func crawlStart(c *call) (map[string]any, error) {
	body, err := c.request()
	if err != nil {
		return nil, err
	}
	address := c.input.GetStr("url")
	if err := checkURL(address); err != nil {
		return nil, err
	}
	body["url"] = address
	c.copyInputs(body, map[string]string{"formats": "formats", "render": "render", "source": "source"})
	for _, name := range []string{"limit", "depth"} {
		n, ok, err := c.number(name)
		if err != nil {
			return nil, err
		}
		if ok {
			body[name] = n
		}
	}
	a, err := c.post("crawl", nil, body)
	if err != nil {
		return nil, err
	}
	value, err := c.result(a)
	if err != nil {
		return nil, err
	}
	id, ok := value.(string)
	if !ok || id == "" {
		return nil, fmt.Errorf("%w: %w: no job id", ErrCloudflare, ErrBadAnswer)
	}
	return map[string]any{"jobId": id}, nil
}

func (c *call) jobPath() (string, error) {
	id := strings.TrimSpace(c.input.GetStr("jobId"))
	if id == "" {
		return "", ErrJobRequired
	}
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("jobId %w", ErrBadID)
	}
	return "crawl/" + id, nil
}

func crawlGet(c *call) (map[string]any, error) {
	path, err := c.jobPath()
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	limit, ok, err := c.number("limit")
	if err != nil {
		return nil, err
	}
	if ok {
		query.Set("limit", strconv.Itoa(limit))
	}
	for _, name := range []string{"cursor", "status"} {
		if value := c.input.GetStr(name); value != "" {
			query.Set(name, value)
		}
	}
	a, err := c.send(http.MethodGet, path, query, nil)
	if err != nil {
		return nil, err
	}
	value, err := c.result(a)
	if err != nil {
		return nil, err
	}
	job, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: %w: no crawl job", ErrCloudflare, ErrBadAnswer)
	}
	out := map[string]any{"cursor": ""}
	switch cursor := job["cursor"].(type) {
	case string:
		out["cursor"] = cursor
	case float64:
		out["cursor"] = strconv.FormatFloat(cursor, 'f', -1, 64)
	}
	status, _ := job["status"].(string)
	out["status"], out["running"] = status, status == "running"
	for _, name := range []string{"total", "finished", "browserSecondsUsed"} {
		out[name] = job[name]
	}
	records, _ := job["records"].([]any)
	if records == nil {
		records = []any{}
	}
	out["count"] = len(records)
	return out, c.putValue("records", records, out)
}

func crawlCancel(c *call) (map[string]any, error) {
	path, err := c.jobPath()
	if err != nil {
		return nil, err
	}
	if _, err := c.send(http.MethodDelete, path, nil, nil); err != nil {
		return nil, err
	}
	return map[string]any{"cancelled": true}, nil
}
