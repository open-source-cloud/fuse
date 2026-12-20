package email

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/mail"
	"strings"
	"time"

	"github.com/emersion/go-smtp"
)

// Inbound is one message accepted by the Receiver.
type Inbound struct {
	// From is the envelope sender (MAIL FROM).
	From string
	// To holds the envelope recipients that Router accepted.
	To []string
	// Raw is the full RFC 5322 message.
	Raw []byte
}

// Router decides which recipients the Receiver accepts and takes the messages.
type Router interface {
	// Accepts reports whether a message to rcpt starts at least one workflow.
	Accepts(rcpt string) bool
	// Deliver handles one accepted message. An error makes the sender retry later.
	Deliver(ctx context.Context, msg Inbound) error
}

// ReceiverOptions configures the built-in SMTP receiver.
type ReceiverOptions struct {
	Domain        string
	MaxBytes      int64
	MaxRecipients int
	Timeout       time.Duration
	// TLS, when set, offers STARTTLS to senders.
	TLS *tls.Config
}

// Receiver is a small inbound SMTP server. It does no relaying: it accepts only
// recipients that Router knows and hands each message to Router.Deliver.
type Receiver struct {
	server *smtp.Server
	router Router
}

// NewReceiver builds a Receiver. Call Serve to start it.
func NewReceiver(opts ReceiverOptions, router Router) *Receiver {
	r := &Receiver{router: router}
	s := smtp.NewServer(r)
	s.Domain = opts.Domain
	if s.Domain == "" {
		s.Domain = "localhost"
	}
	s.MaxMessageBytes = opts.MaxBytes
	if s.MaxMessageBytes <= 0 {
		s.MaxMessageBytes = 25 << 20
	}
	s.MaxRecipients = opts.MaxRecipients
	if s.MaxRecipients <= 0 {
		s.MaxRecipients = 50
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = time.Minute
	}
	s.ReadTimeout = timeout
	s.WriteTimeout = timeout
	s.TLSConfig = opts.TLS
	r.server = s
	return r
}

// Serve accepts connections on l until Close is called.
func (r *Receiver) Serve(l net.Listener) error {
	err := r.server.Serve(l)
	if errors.Is(err, smtp.ErrServerClosed) {
		return nil
	}
	return err
}

// Close stops the server and drops open sessions.
func (r *Receiver) Close() error {
	return r.server.Close()
}

// NewSession implements smtp.Backend.
func (r *Receiver) NewSession(_ *smtp.Conn) (smtp.Session, error) {
	return &session{router: r.router}, nil
}

var (
	errNoMailbox = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 1, 1}, Message: "No such mailbox here"}
	errNoRcpt    = &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "No valid recipients"}
	errTryLater  = &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 3, 0}, Message: "Temporary failure, try again later"}
	errBadMIME   = &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "Message could not be parsed"}
)

type session struct {
	router Router
	from   string
	to     []string
}

func (s *session) Reset() {
	s.from = ""
	s.to = nil
}

func (s *session) Logout() error { return nil }

func (s *session) Mail(from string, _ *smtp.MailOptions) error {
	s.from = from
	return nil
}

func (s *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	addr := NormalizeAddress(to)
	if addr == "" || !s.router.Accepts(addr) {
		return errNoMailbox
	}
	s.to = append(s.to, addr)
	return nil
}

func (s *session) Data(r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(s.to) == 0 {
		return errNoRcpt
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.router.Deliver(ctx, Inbound{From: s.from, To: s.to, Raw: raw}); err != nil {
		if errors.Is(err, ErrUnparseable) {
			return errBadMIME
		}
		// The cause stays in the engine logs; the sender only learns to retry.
		return errTryLater
	}
	return nil
}

// NormalizeAddress returns the lower-case bare address of s, or "" if s is not one.
func NormalizeAddress(s string) string {
	a, err := mail.ParseAddress(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return strings.ToLower(a.Address)
}

// MatchAddress reports whether rcpt matches pattern, which is a full address
// ("orders@in.example.com") or a domain that starts with "@" ("@in.example.com").
func MatchAddress(pattern, rcpt string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	rcpt = strings.ToLower(rcpt)
	if pattern == "" || rcpt == "" {
		return false
	}
	if strings.HasPrefix(pattern, "@") {
		return strings.HasSuffix(rcpt, pattern)
	}
	return pattern == rcpt
}
