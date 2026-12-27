package email

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Drivers
const (
	DriverSMTP       = "smtp"
	DriverResend     = "resend"
	DriverCloudflare = "cloudflare"
)

// sendResult is what a driver reports
type sendResult struct {
	messageID string
	provider  any
}

func (e *emailPkg) deliver(ctx context.Context, driver string, input *workflow.FunctionInput, m *outgoing) (sendResult, error) {
	switch strings.ToLower(driver) {
	case "", DriverSMTP:
		return e.sendSMTP(ctx, input, m)
	case DriverResend:
		return e.sendResend(ctx, input, m)
	case DriverCloudflare:
		return e.sendCloudflare(ctx, input, m)
	}
	return sendResult{}, fmt.Errorf("driver must be smtp, resend or cloudflare, got %q", driver)
}

// ErrPlainAuth is returned when a password would cross the network without TLS
var ErrPlainAuth = errors.New("security none with a username only works with a relay on localhost: use starttls or tls")

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// securityTLS encrypts from the first byte, unlike starttls.
const securityTLS = "tls"

// connection fills in the port and the security that a node leaves out.
func connection(port int, security string) (int, string) {
	switch {
	case port == 0 && security == securityTLS:
		port = 465
	case port == 0:
		port = 587
	case port == 465 && security == "":
		security = securityTLS
	}
	return port, security
}

// sendSMTP delivers over SMTP. security is starttls (default, port 587), tls (implicit, the default on port 465)
// or none (local relays only).
func (e *emailPkg) sendSMTP(ctx context.Context, input *workflow.FunctionInput, m *outgoing) (sendResult, error) {
	host := input.GetStr("host")
	if host == "" {
		return sendResult{}, errors.New("host is required for the smtp driver")
	}
	port, security := connection(input.GetInt("port"), strings.ToLower(input.GetStr("security")))
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}

	var c *smtp.Client
	var err error
	switch security {
	case "", "starttls":
		c, err = smtp.DialStartTLS(addr, tlsConfig)
	case securityTLS:
		c, err = smtp.DialTLS(addr, tlsConfig)
	case "none":
		if input.GetStr("username") != "" && !isLoopback(host) {
			return sendResult{}, ErrPlainAuth
		}
		c, err = smtp.Dial(addr)
	default:
		return sendResult{}, fmt.Errorf("security must be starttls, tls or none, got %q", security)
	}
	if err != nil {
		return sendResult{}, fmt.Errorf("smtp connect %s: %w", addr, err)
	}
	defer func() { _ = c.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		c.CommandTimeout = time.Until(deadline)
		c.SubmissionTimeout = time.Until(deadline)
	}
	if user := input.GetStr("username"); user != "" {
		if err := c.Auth(sasl.NewPlainClient("", user, input.GetStr("password"))); err != nil {
			return sendResult{}, fmt.Errorf("smtp auth: %w", err)
		}
	}
	raw, id, err := m.mimeMessage(e.now())
	if err != nil {
		return sendResult{}, err
	}
	if err := c.SendMail(m.from.Address, m.recipients(), bytes.NewReader(raw)); err != nil {
		return sendResult{}, fmt.Errorf("smtp send: %w", err)
	}
	_ = c.Quit()
	return sendResult{messageID: id}, nil
}

// resendAddress leaves out the angle brackets of an address without a name, which Resend refuses
// with HTTP 422.
func resendAddress(a *mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	return a.String()
}

func resendAddresses(list []*mail.Address) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = resendAddress(a)
	}
	return out
}

// sendResend uses the Resend API (POST /emails).
func (e *emailPkg) sendResend(ctx context.Context, input *workflow.FunctionInput, m *outgoing) (sendResult, error) {
	key := input.GetStr("apiKey")
	if key == "" {
		return sendResult{}, errors.New("apiKey is required for the resend driver")
	}
	payload := map[string]any{"from": resendAddress(m.from), "to": resendAddresses(m.to), "subject": m.subject}
	if len(m.cc) > 0 {
		payload["cc"] = resendAddresses(m.cc)
	}
	if len(m.bcc) > 0 {
		payload["bcc"] = resendAddresses(m.bcc)
	}
	if len(m.replyTo) > 0 {
		payload["reply_to"] = resendAddresses(m.replyTo)
	}
	if m.text != "" {
		payload["text"] = m.text
	}
	if m.html != "" {
		payload["html"] = m.html
	}
	if len(m.headers) > 0 {
		payload["headers"] = m.headers
	}
	if len(m.attachments) > 0 {
		list := make([]map[string]any, len(m.attachments))
		for i, a := range m.attachments {
			list[i] = map[string]any{"filename": a.filename, "content": base64.StdEncoding.EncodeToString(a.data), "content_type": a.contentType}
		}
		payload["attachments"] = list
	}
	status, body, err := e.postJSON(ctx, e.resendBase+"/emails", key, m.key, payload)
	if err != nil {
		return sendResult{}, fmt.Errorf("resend: %w", err)
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	if status >= 300 {
		msg, _ := out["message"].(string)
		if msg == "" {
			msg = http.StatusText(status)
		}
		return sendResult{}, fmt.Errorf("resend: HTTP %d: %s", status, msg)
	}
	id, _ := out["id"].(string)
	return sendResult{messageID: id, provider: out}, nil
}

// sendCloudflare uses Cloudflare Email Sending (send_raw), so cc, bcc and attachments go in the
// MIME message built here.
func (e *emailPkg) sendCloudflare(ctx context.Context, input *workflow.FunctionInput, m *outgoing) (sendResult, error) {
	token, account := input.GetStr("apiToken"), input.GetStr("accountId")
	if token == "" || account == "" {
		return sendResult{}, errors.New("apiToken and accountId are required for the cloudflare driver")
	}
	raw, id, err := m.mimeMessage(e.now())
	if err != nil {
		return sendResult{}, err
	}
	var out struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result map[string]any `json:"result"`
	}
	url := e.cloudflareBase + "/accounts/" + account + "/email/sending/send_raw"
	payload := map[string]any{"from": m.from.Address, "recipients": m.recipients(), "mime_message": string(raw)}
	status, body, err := e.postJSON(ctx, url, token, "", payload)
	if err != nil {
		return sendResult{}, fmt.Errorf("cloudflare: %w", err)
	}
	if jsonErr := json.Unmarshal(body, &out); jsonErr != nil {
		return sendResult{}, fmt.Errorf("cloudflare: invalid response (HTTP %d)", status)
	}
	if !out.Success {
		if len(out.Errors) > 0 {
			return sendResult{}, fmt.Errorf("cloudflare: %d %s", out.Errors[0].Code, out.Errors[0].Message)
		}
		return sendResult{}, errors.New("cloudflare: send failed")
	}
	if cfID, ok := out.Result["message_id"].(string); ok && cfID != "" {
		id = cfID
	}
	return sendResult{messageID: id, provider: out.Result}, nil
}

// postJSON sends payload with a bearer token, and with a key against sending it twice when there is one.
// It returns the status and body.
func (e *emailPkg) postJSON(ctx context.Context, url, bearer, stepKey string, payload any) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	if stepKey != "" {
		req.Header.Set(transport.IdempotencyHeader, stepKey)
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, err
}
