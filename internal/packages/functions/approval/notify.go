package approval

import (
	"errors"
	"fmt"
	"html/template"
	"strings"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// maxWhatsAppText is the longest text message the Cloud API accepts.
const maxWhatsAppText = 4096

// The e-mail has one link to the page, never an approve link: mail scanners open links.
var emailTemplate = template.Must(template.New("email").Parse(`<!DOCTYPE html>
<html lang="{{.T.Lang}}"><body style="margin:0;padding:24px;background:#f5f5f4;font-family:Arial,sans-serif;color:#1c1917">
<div style="max-width:560px;margin:0 auto;padding:32px;background:#ffffff;border-radius:8px">
<p style="margin:0 0 8px;color:#57534e">{{.T.Intro}}</p>
<h1 style="margin:0 0 16px;font-size:22px;line-height:1.3">{{.Title}}</h1>
{{if .Message}}<p style="margin:0 0 24px;white-space:pre-wrap;line-height:1.5">{{.Message}}</p>{{end}}
<p style="margin:0 0 24px"><a href="{{.URL}}" style="display:inline-block;padding:12px 20px;background:#1c1917;color:#ffffff;text-decoration:none;border-radius:6px">{{.T.Open}}</a></p>
<p style="margin:0;font-size:13px;line-height:1.5;color:#57534e">{{.Deadline}} {{.T.LinkNote}}</p>
</div></body></html>`))

type content struct {
	T        approval.Texts
	Title    string
	Message  string
	URL      string
	Deadline string
}

// notify sends the link of one recipient.
func (p *approvalPkg) notify(a *approval.Approval, r approval.Recipient, req *request, token string) error {
	t, _ := approval.TextsFor(a.Language)
	c := content{T: t, Title: a.Title, Message: a.Message, URL: req.link + token, Deadline: t.Deadline(a.ExpiresAt.Sub(p.Now()))}
	switch r.Channel {
	case approval.ChannelEmail:
		return p.notifyByEmail(a, r, req, c)
	case approval.ChannelWhatsApp:
		return p.notifyByWhatsApp(a, r, req, c, token)
	}
	return fmt.Errorf("unknown channel %q", r.Channel)
}

func (p *approvalPkg) notifyByEmail(a *approval.Approval, r approval.Recipient, req *request, c content) error {
	var html strings.Builder
	if err := emailTemplate.Execute(&html, c); err != nil {
		return err
	}
	parts := []string{c.T.Intro, c.Title}
	if c.Message != "" {
		parts = append(parts, c.Message)
	}
	parts = append(parts, c.T.Open+": "+c.URL, c.Deadline+" "+c.T.LinkNote)

	args := map[string]any{
		"to":      []any{r.Address},
		"subject": c.T.Subject + ": " + c.Title,
		"text":    strings.Join(parts, "\n\n"),
		"html":    html.String(),
	}
	if port := req.input.GetInt("emailPort"); port > 0 {
		args["port"] = port
	}
	req.copyInputs(args, map[string]string{
		"emailDriver": "driver", "emailFrom": "from", "emailHost": "host", "emailSecurity": "security",
		"emailUsername": "username", "emailPassword": "password", "emailApiKey": "apiKey",
		"emailApiToken": "apiToken", "emailAccountId": "accountId",
	})
	return run(p.SendEmail, a, args)
}

func (p *approvalPkg) notifyByWhatsApp(a *approval.Approval, r approval.Recipient, req *request, c content, token string) error {
	args := map[string]any{"to": r.Address}
	req.copyInputs(args, map[string]string{"whatsappToken": "token", "whatsappPhoneNumberId": "phoneNumberId"})

	if name := req.input.GetStr("whatsappTemplate"); name != "" {
		args["template"] = name
		args["language"] = req.input.GetStr("whatsappTemplateLanguage")
		args["components"] = []any{
			map[string]any{"type": "body", "parameters": []any{map[string]any{"type": "text", "text": c.Title}}},
			map[string]any{"type": "button", "sub_type": "url", "index": "0", "parameters": []any{map[string]any{"type": "text", "text": token}}},
		}
		return run(p.SendWhatsAppTemplate, a, args)
	}

	head := c.T.Intro + "\n\n*" + c.Title + "*"
	tail := "\n\n" + c.T.Open + ": " + c.URL + "\n\n" + c.Deadline + " " + c.T.LinkNote
	if room := maxWhatsAppText - len([]rune(head+tail)) - 2; c.Message != "" && room > 1 {
		head += "\n\n" + truncate(c.Message, room)
	}
	args["text"] = head + tail
	return run(p.SendWhatsAppText, a, args)
}

// copyInputs copies the inputs that were set to the names the sending function uses.
func (req *request) copyInputs(args map[string]any, names map[string]string) {
	for from, to := range names {
		if v := req.input.GetStr(from); v != "" {
			args[to] = v
		}
	}
}

// run calls the function of another package and turns its failure into an error.
func run(fn workflow.Function, a *approval.Approval, args map[string]any) error {
	if fn == nil {
		return errors.New("this channel is not available")
	}
	input, err := workflow.NewFunctionInputWith(args)
	if err != nil {
		return err
	}
	info := workflow.NewExecutionInfo(a.WorkflowID, a.ExecID, "", input)
	info.StepKey = "" // one step sends several messages, and they must not pass for the same one
	result, err := fn(info)
	if err != nil {
		return err
	}
	if result.Output.Status != workflow.FunctionSuccess {
		return fmt.Errorf("%v", result.Output.Data["error"])
	}
	return nil
}
