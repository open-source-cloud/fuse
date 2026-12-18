package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/rs/zerolog/log"
)

// Register puts the browser package in the engine at fuseURL, pointing at endpoint. It retries
// with backoff until it succeeds or ctx ends, so the worker can start before the engine.
func Register(ctx context.Context, client *http.Client, fuseURL, apiKey, endpoint string) error {
	body, err := json.Marshal(dtos.ToPackageDTO(Package(endpoint)))
	if err != nil {
		return fmt.Errorf("encode package: %w", err)
	}
	url := strings.TrimRight(fuseURL, "/") + "/v1/packages/" + PackageID

	delay := time.Second
	for {
		err := put(ctx, client, url, apiKey, body)
		if err == nil {
			log.Info().Str("package", PackageID).Str("endpoint", endpoint).Msg("browser package registered")
			return nil
		}
		log.Warn().Err(err).Dur("retryIn", delay).Msg("browser package registration failed")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 30*time.Second)
	}
}

func put(ctx context.Context, client *http.Client, url, apiKey string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("engine answered HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
