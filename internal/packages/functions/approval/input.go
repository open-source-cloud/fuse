package approval

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultExpiresIn = 72 * time.Hour
	minExpiresIn     = time.Minute
	maxExpiresIn     = 30 * 24 * time.Hour

	maxTitle      = 200
	maxMessage    = 10000
	maxName       = 200
	maxAddress    = 320
	maxError      = 500
	maxRecipients = 20

	onRejectFail     = "fail"
	onRejectContinue = "continue"
)

// request is the validated input of the node.
type request struct {
	input        *workflow.FunctionInput
	title        string
	message      string
	language     string
	expiresIn    time.Duration
	failOnReject bool
	recipients   []approval.Recipient
	link         string // public address of the answer page, without the token
}

func (p *approvalPkg) parse(input *workflow.FunctionInput) (*request, error) {
	req := &request{
		input:     input,
		title:     strings.Join(strings.Fields(approval.Clean(input.GetStr("title"))), " "), // one line: it is an e-mail subject
		message:   strings.TrimSpace(approval.Clean(input.GetStr("message"))),
		expiresIn: defaultExpiresIn,
	}
	if req.title == "" {
		return nil, errors.New("title is required")
	}
	if len([]rune(req.title)) > maxTitle {
		return nil, fmt.Errorf("title is longer than %d characters", maxTitle)
	}
	if len([]rune(req.message)) > maxMessage {
		return nil, fmt.Errorf("message is longer than %d characters", maxMessage)
	}

	if err := req.parseOptions(input); err != nil {
		return nil, err
	}
	var err error
	if req.recipients, err = recipientsFrom(input.Get("approvers")); err != nil {
		return nil, err
	}
	if err = req.checkChannels(); err != nil {
		return nil, err
	}
	req.link, err = linkBase(p.PublicURL)
	return req, err
}

func (req *request) parseOptions(input *workflow.FunctionInput) error {
	if v := input.GetStr("expiresIn"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < minExpiresIn || d > maxExpiresIn {
			return fmt.Errorf("expiresIn must be a duration from 1m to 720h, got %q", v)
		}
		req.expiresIn = d
	}
	switch v := input.GetStr("onReject"); v {
	case "", onRejectFail:
		req.failOnReject = true
	case onRejectContinue:
	default:
		return fmt.Errorf("onReject must be fail or continue, got %q", v)
	}
	req.language = approval.LanguageEnglish
	if v := input.GetStr("language"); v != "" {
		t, ok := approval.TextsFor(v)
		if !ok {
			return fmt.Errorf("language must be en or pt-BR, got %q", v)
		}
		req.language = t.Lang
	}
	return nil
}

// checkChannels makes a missing account fail the node before anyone is asked.
func (req *request) checkChannels() error {
	needed := map[approval.Channel][]string{
		approval.ChannelEmail:    {"emailFrom"},
		approval.ChannelWhatsApp: {"whatsappToken", "whatsappPhoneNumberId"},
	}
	for _, r := range req.recipients {
		for _, name := range needed[r.Channel] {
			if req.input.GetStr(name) == "" {
				return fmt.Errorf("%s is required to ask %s by %s", name, r.Address, r.Channel)
			}
		}
	}
	return nil
}

// recipientsFrom reads a comma separated string or a list whose items are addresses or
// {email or whatsapp, name}.
func recipientsFrom(v any) ([]approval.Recipient, error) {
	var items []any
	switch value := v.(type) {
	case string:
		for _, s := range strings.Split(value, ",") {
			if s = strings.TrimSpace(s); s != "" {
				items = append(items, s)
			}
		}
	case []string:
		for _, s := range value {
			items = append(items, s)
		}
	case []any:
		items = value
	case map[string]any:
		items = []any{value}
	}
	if len(items) == 0 {
		return nil, errors.New("approvers is required: a list of e-mails, phone numbers or {email or whatsapp, name}")
	}
	if len(items) > maxRecipients {
		return nil, fmt.Errorf("at most %d approvers", maxRecipients)
	}

	seen := make(map[string]bool, len(items))
	recipients := make([]approval.Recipient, 0, len(items))
	for _, item := range items {
		r, err := recipientFrom(item)
		if err != nil {
			return nil, err
		}
		if seen[r.Address] {
			continue
		}
		seen[r.Address] = true
		r.Position = len(recipients)
		recipients = append(recipients, r)
	}
	return recipients, nil
}

func recipientFrom(item any) (approval.Recipient, error) {
	var r approval.Recipient
	switch v := item.(type) {
	case string:
		if strings.Contains(v, "@") {
			return emailRecipient(v)
		}
		return whatsAppRecipient(v)
	case map[string]any:
		email, _ := v["email"].(string)
		phone, _ := v["whatsapp"].(string)
		var err error
		switch {
		case email != "" && phone != "":
			return r, errors.New("an approver has either email or whatsapp, not both: list the person twice to use both")
		case email != "":
			r, err = emailRecipient(email)
		case phone != "":
			r, err = whatsAppRecipient(phone)
		default:
			return r, errors.New("each approver needs email or whatsapp")
		}
		if name, _ := v["name"].(string); name != "" {
			r.Name = truncate(strings.Join(strings.Fields(approval.Clean(name)), " "), maxName)
		}
		return r, err
	}
	return r, fmt.Errorf("invalid approver: %v", item)
}

func emailRecipient(v string) (approval.Recipient, error) {
	a, err := mail.ParseAddress(v)
	if err != nil || len(a.Address) > maxAddress {
		return approval.Recipient{}, fmt.Errorf("invalid approver e-mail %q", v)
	}
	return approval.Recipient{Channel: approval.ChannelEmail, Address: a.Address, Name: truncate(a.Name, maxName)}, nil
}

var (
	phoneSeparators = strings.NewReplacer("+", "", " ", "", "-", "", "(", "", ")", "")
	phonePattern    = regexp.MustCompile(`^[1-9][0-9]{7,14}$`)
)

func whatsAppRecipient(v string) (approval.Recipient, error) {
	phone := phoneSeparators.Replace(v)
	if !phonePattern.MatchString(phone) {
		return approval.Recipient{}, fmt.Errorf("invalid approver phone %q: use the country code, e.g. 5541999999999", v)
	}
	return approval.Recipient{Channel: approval.ChannelWhatsApp, Address: phone}, nil
}

// linkBase builds the address of the answer page. The link is a credential, so it must be https
// except on the machine itself.
func linkBase(publicURL string) (string, error) {
	if publicURL == "" {
		return "", errors.New("approval links need the engine's public address: set PUBLIC_URL")
	}
	u, err := url.Parse(publicURL)
	if err != nil || u.Host == "" {
		return "", errors.New("PUBLIC_URL is not a valid address")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())) {
		return "", errors.New("PUBLIC_URL must use https, because approval links let anyone who sees them answer")
	}
	return strings.TrimRight(publicURL, "/") + approval.PathPrefix, nil
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

func truncate(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}
