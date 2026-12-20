package email_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"

	"github.com/emersion/go-smtp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeRouter struct {
	mu        sync.Mutex
	accept    string
	delivered []email.Inbound
	fail      bool
	failWith  error
}

func (r *fakeRouter) Accepts(rcpt string) bool { return email.MatchAddress(r.accept, rcpt) }

func (r *fakeRouter) Deliver(_ context.Context, msg email.Inbound) error {
	if r.failWith != nil {
		return r.failWith
	}
	if r.fail {
		return errors.New("boom")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delivered = append(r.delivered, msg)
	return nil
}

func startReceiver(t *testing.T, router email.Router) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	rcv := email.NewReceiver(email.ReceiverOptions{Domain: "in.example.com"}, router)
	go func() { _ = rcv.Serve(l) }()
	t.Cleanup(func() { _ = rcv.Close() })
	return l.Addr().String()
}

func sendPlain(addr, from string, to []string, body string) error {
	c, err := smtp.Dial(addr)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := c.Mail(from, nil); err != nil {
		return err
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt, nil); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(body)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

const inboundMsg = "From: Ana <ana@example.com>\r\nTo: orders@in.example.com\r\nSubject: Pedido\r\nMessage-ID: <1@example.com>\r\n\r\nOi\r\n"

func TestReceiver_AcceptsKnownRecipients(t *testing.T) {
	router := &fakeRouter{accept: "@in.example.com"}
	addr := startReceiver(t, router)

	err := sendPlain(addr, "ana@example.com", []string{"Orders@In.Example.com"}, inboundMsg)
	require.NoError(t, err)

	require.Len(t, router.delivered, 1)
	got := router.delivered[0]
	assert.Equal(t, "ana@example.com", got.From)
	assert.Equal(t, []string{"orders@in.example.com"}, got.To)
	assert.Contains(t, string(got.Raw), "Subject: Pedido")
}

func TestReceiver_RejectsUnknownRecipients(t *testing.T) {
	router := &fakeRouter{accept: "orders@in.example.com"}
	addr := startReceiver(t, router)

	err := sendPlain(addr, "ana@example.com", []string{"someone@else.com"}, inboundMsg)
	var smtpErr *smtp.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Empty(t, router.delivered)
}

func TestReceiver_DeliverErrorAsksToRetry(t *testing.T) {
	router := &fakeRouter{accept: "orders@in.example.com", fail: true}
	addr := startReceiver(t, router)

	err := sendPlain(addr, "ana@example.com", []string{"orders@in.example.com"}, inboundMsg)
	var smtpErr *smtp.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.NotContains(t, smtpErr.Message, "boom")
}

func TestReceiver_UnparseableMessageIsPermanent(t *testing.T) {
	router := &fakeRouter{accept: "orders@in.example.com", failWith: fmt.Errorf("%w: bad boundary", email.ErrUnparseable)}
	addr := startReceiver(t, router)

	err := sendPlain(addr, "bia@example.com", []string{"orders@in.example.com"}, inboundMsg)

	var smtpErr *smtp.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 554, smtpErr.Code)
}

func TestMatchAddress(t *testing.T) {
	tests := []struct {
		pattern, rcpt string
		want          bool
	}{
		{"orders@in.example.com", "orders@in.example.com", true},
		{"Orders@In.Example.com", "orders@in.example.com", true},
		{"orders@in.example.com", "sales@in.example.com", false},
		{"@in.example.com", "sales@in.example.com", true},
		{"@in.example.com", "sales@evilin.example.com", false},
		{"", "orders@in.example.com", false},
	}
	for _, tt := range tests {
		t.Run(tt.pattern+"_"+tt.rcpt, func(t *testing.T) {
			assert.Equal(t, tt.want, email.MatchAddress(tt.pattern, tt.rcpt))
		})
	}
}
