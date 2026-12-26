package handlers

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // some providers still sign webhooks with HMAC-SHA1
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"strconv"
	"strings"
	"time"

	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

const (
	defaultHMACHeader      = "X-Hub-Signature-256"
	defaultHMACPrefix      = "sha256="
	defaultStripeHeader    = "Stripe-Signature"
	defaultTokenHeader     = "X-Telegram-Bot-Api-Secret-Token" //nolint:gosec // a header name, not a credential
	svixPrefix             = "Svix-"
	standardPrefix         = "Webhook-"
	defaultStripeTolerance = 300 * time.Second
)

var (
	// errInvalidSignature is returned when a webhook signature or token does not match
	errInvalidSignature = errors.New("invalid webhook signature")
	// errStaleSignature is returned when a timestamped signature is too old
	errStaleSignature = errors.New("webhook signature timestamp is outside the tolerance")
)

// verifyWebhook checks the request against the secret, using the configured method. It returns
// the header that was checked, for the error response.
func verifyWebhook(cfg *internalworkflow.WebhookVerify, header http.Header, body []byte, secret string, now time.Time) (string, error) {
	if cfg == nil {
		cfg = &internalworkflow.WebhookVerify{}
	}
	switch cfg.Type {
	case "", internalworkflow.WebhookVerifyHMAC:
		return verifyHMACConfig(cfg, header, body, secret)
	case internalworkflow.WebhookVerifyStripe:
		name := headerOr(cfg.Header, defaultStripeHeader)
		return name, verifyStripe(header.Get(name), body, secret, cfg.ToleranceSeconds, now)
	case internalworkflow.WebhookVerifySvix:
		name, _ := svixHeaders(header)
		return name + "Signature", verifySvix(header, body, secret, cfg.ToleranceSeconds, now)
	case internalworkflow.WebhookVerifyToken:
		name := headerOr(cfg.Header, defaultTokenHeader)
		if !constantTimeEqual(header.Get(name), secret) {
			return name, errInvalidSignature
		}
		return name, nil
	}
	return "", fmt.Errorf("unknown webhook verify type %q", cfg.Type)
}

func headerOr(name, def string) string {
	if name != "" {
		return name
	}
	return def
}

func verifyHMACConfig(cfg *internalworkflow.WebhookVerify, header http.Header, body []byte, secret string) (string, error) {
	name := headerOr(cfg.Header, defaultHMACHeader)
	prefix := ""
	switch {
	case cfg.Prefix != nil:
		prefix = *cfg.Prefix
	case cfg.Header == "":
		prefix = defaultHMACPrefix
	}
	newHash, err := hashFunc(cfg.Algorithm)
	if err != nil {
		return name, err
	}
	signature, ok := strings.CutPrefix(strings.TrimSpace(header.Get(name)), prefix)
	if !ok || signature == "" {
		return name, errInvalidSignature
	}
	mac := hmac.New(newHash, []byte(secret))
	mac.Write(body)
	sum := mac.Sum(nil)

	var got []byte
	if cfg.Encoding == "base64" {
		got, err = base64.StdEncoding.DecodeString(signature)
	} else {
		got, err = hex.DecodeString(strings.ToLower(signature))
	}
	if err != nil || !hmac.Equal(sum, got) {
		return name, errInvalidSignature
	}
	return name, nil
}

func hashFunc(algorithm string) (func() hash.Hash, error) {
	switch algorithm {
	case "", "sha256":
		return sha256.New, nil
	case "sha1":
		return sha1.New, nil
	case "sha512":
		return sha512.New, nil
	}
	return nil, fmt.Errorf("unknown webhook hmac algorithm %q", algorithm)
}

// verifyStripe checks a "t=<unix>,v1=<hex>[,v1=<hex>]" header over "<t>.<body>" with
// HMAC-SHA256, and rejects timestamps older than the tolerance (replay protection).
func verifyStripe(value string, body []byte, secret string, toleranceSeconds int, now time.Time) error {
	var timestamp string
	var signatures []string
	for _, part := range strings.Split(value, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			timestamp = v
		case "v1":
			signatures = append(signatures, v)
		}
	}
	if len(signatures) == 0 {
		return errInvalidSignature
	}
	if err := checkAge(timestamp, toleranceSeconds, now); err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	expected := mac.Sum(nil)
	for _, sig := range signatures {
		if got, decodeErr := hex.DecodeString(sig); decodeErr == nil && hmac.Equal(expected, got) {
			return nil
		}
	}
	return errInvalidSignature
}

// checkAge refuses a signature that is too old or from the future, which stops a copied request.
func checkAge(timestamp string, toleranceSeconds int, now time.Time) error {
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errInvalidSignature
	}
	tolerance := defaultStripeTolerance
	if toleranceSeconds > 0 {
		tolerance = time.Duration(toleranceSeconds) * time.Second
	}
	if age := now.Sub(time.Unix(unix, 0)); age > tolerance || age < -tolerance {
		return errStaleSignature
	}
	return nil
}

// svixHeaders returns the prefix of the three headers and the id of the message. Svix names them
// svix-id, svix-timestamp and svix-signature, and the Standard Webhooks specification webhook-id and
// so on.
func svixHeaders(header http.Header) (prefix, id string) {
	if id := header.Get(svixPrefix + "Id"); id != "" {
		return svixPrefix, id
	}
	if id := header.Get(standardPrefix + "Id"); id != "" {
		return standardPrefix, id
	}
	return svixPrefix, ""
}

// verifySvix checks "v1,<base64> v1,<base64>" over "<id>.<timestamp>.<body>" with HMAC-SHA256. The key
// is the base64 part of a secret that starts with whsec_.
func verifySvix(header http.Header, body []byte, secret string, toleranceSeconds int, now time.Time) error {
	prefix, id := svixHeaders(header)
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(secret), "whsec_"))
	if err != nil || len(key) == 0 || id == "" {
		return errInvalidSignature
	}
	timestamp := header.Get(prefix + "Timestamp")
	if err := checkAge(timestamp, toleranceSeconds, now); err != nil {
		return err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(body)
	expected := mac.Sum(nil)
	for _, signature := range strings.Fields(header.Get(prefix + "Signature")) {
		version, encoded, _ := strings.Cut(signature, ",")
		if got, err := base64.StdEncoding.DecodeString(encoded); version == "v1" && err == nil && hmac.Equal(expected, got) {
			return nil
		}
	}
	return errInvalidSignature
}

func constantTimeEqual(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
