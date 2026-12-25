package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const requestTimeout = 30 * time.Second

// engine is one Fuse replica, reached over its HTTP API.
type engine struct {
	url  string
	http *http.Client
}

func newEngine(url string) *engine {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 64
	return &engine{
		url:  strings.TrimRight(url, "/"),
		http: &http.Client{Timeout: requestTimeout, Transport: transport},
	}
}

func (e *engine) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, e.url+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, data)
	}
	return data, nil
}

func (e *engine) saveSchema(ctx context.Context, id string, definition []byte) error {
	_, err := e.do(ctx, http.MethodPut, "/v1/schemas/"+id, definition)
	return err
}

func (e *engine) trigger(ctx context.Context, schemaID string) (string, error) {
	body, err := json.Marshal(map[string]string{"schemaID": schemaID})
	if err != nil {
		return "", err
	}
	data, err := e.do(ctx, http.MethodPost, "/v1/workflows/trigger", body)
	if err != nil {
		return "", err
	}
	var out struct {
		WorkflowID string `json:"workflowId"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", err
	}
	if out.WorkflowID == "" {
		return "", errors.New("trigger answered without a workflow id")
	}
	return out.WorkflowID, nil
}

func (e *engine) status(ctx context.Context, workflowID string) (string, error) {
	data, err := e.do(ctx, http.MethodGet, "/v1/workflows/"+workflowID, nil)
	if err != nil {
		return "", err
	}
	var out struct {
		Status string `json:"status"`
	}
	err = json.Unmarshal(data, &out)
	return out.Status, err
}

// usage is what a replica reports on /metrics.
type usage struct {
	finished   float64
	failed     float64
	active     float64
	cpuSeconds float64
	memory     float64
}

func (e *engine) usage(ctx context.Context) (usage, error) {
	data, err := e.do(ctx, http.MethodGet, "/metrics", nil)
	if err != nil {
		return usage{}, err
	}
	return parseUsage(data)
}

// parseUsage reads the metrics it needs from the Prometheus text format. None of them has labels.
func parseUsage(data []byte) (usage, error) {
	var u usage
	fields := map[string]*float64{
		"fuse_workflows_completed_total": &u.finished,
		"fuse_workflows_failed_total":    &u.failed,
		"fuse_workflows_active":          &u.active,
		"process_cpu_seconds_total":      &u.cpuSeconds,
		"process_resident_memory_bytes":  &u.memory,
	}
	found := 0
	lines := bufio.NewScanner(bytes.NewReader(data))
	for lines.Scan() {
		name, value, _ := strings.Cut(lines.Text(), " ")
		target, wanted := fields[name]
		if !wanted {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return usage{}, fmt.Errorf("metric %s: %w", name, err)
		}
		*target = parsed
		found++
	}
	if err := lines.Err(); err != nil {
		return usage{}, err
	}
	if found != len(fields) {
		return usage{}, fmt.Errorf("found %d of %d metrics on /metrics", found, len(fields))
	}
	return u, nil
}
