package document

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"text/template"
	"text/template/parse"
	"time"

	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"golang.org/x/text/number"
)

// maxSteps is how many times the ranges of one template may turn, all together
const maxSteps = 1_000_000

var (
	// ErrTemplate is returned for a template that cannot be used
	ErrTemplate = errors.New("invalid template")
	errDisabled = errors.New("this function is not available")
)

// markdownText is a value written as it is, without escaping
type markdownText string

// Fill replaces the {{...}} parts of a Markdown template (the syntax of text/template) with data.
// Values are escaped, so a name with a * or a | stays text. The markdown function turns that off
// for a value that is Markdown. A field that is not in data is an error, so a document never goes
// out with a blank by mistake.
//
// Templates may come from a language model, so named templates are refused, ranges are counted and
// the size of what they make is limited.
func Fill(source string, data map[string]any) (string, error) {
	if !strings.Contains(source, "{{") {
		return source, nil
	}
	if len(source) > maxMarkdownBytes {
		return "", ErrTooLong
	}
	steps := 0
	tmpl, err := template.New("document").Option("missingkey=error").Funcs(template.FuncMap{
		"date": formatDate, "number": formatNumber, "join": join, "escape": escape,
		"markdown": func(v any) markdownText { return markdownText(fmt.Sprint(v)) },
		"printf": func(format string, args ...any) (string, error) {
			return limited(fmt.Sprintf(format, args...))
		},
		"print": disabled, "println": disabled, "html": disabled, "js": disabled, "urlquery": disabled, "call": disabled,
		"step": func() (markdownText, error) {
			if steps++; steps > maxSteps {
				return "", ErrTooLong
			}
			return "", nil
		},
	}).Parse(source)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrTemplate, err)
	}
	if len(tmpl.Templates()) > 1 {
		return "", fmt.Errorf("%w: define and block are not supported", ErrTemplate)
	}
	if tmpl.Tree == nil {
		return "", nil
	}
	if err := guard(tmpl.Root); err != nil {
		return "", err
	}
	out := &limitedBuffer{}
	if err := tmpl.Execute(out, data); err != nil {
		return "", fmt.Errorf("%w: %w", ErrTemplate, err)
	}
	return out.String(), nil
}

func disabled(...any) (string, error) { return "", errDisabled }

func limited(s string) (string, error) {
	if len(s) > maxMarkdownBytes/4 {
		return "", ErrTooLong
	}
	return s, nil
}

type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxMarkdownBytes {
		return 0, ErrTooLong
	}
	return b.Buffer.Write(p)
}

// guard rewrites a parsed template: values are escaped, and each turn of a range is counted.
func guard(list *parse.ListNode) error {
	if list == nil {
		return nil
	}
	for _, n := range list.Nodes {
		var err error
		switch n := n.(type) {
		case *parse.ActionNode:
			if len(n.Pipe.Decl) == 0 {
				n.Pipe.Cmds = append(n.Pipe.Cmds, command("escape", n.Pos))
			}
		case *parse.IfNode:
			err = errors.Join(guard(n.List), guard(n.ElseList))
		case *parse.WithNode:
			err = errors.Join(guard(n.List), guard(n.ElseList))
		case *parse.RangeNode:
			err = errors.Join(guard(n.List), guard(n.ElseList))
			count := &parse.ActionNode{
				NodeType: parse.NodeAction, Pos: n.Pos, Line: n.Line,
				Pipe: &parse.PipeNode{NodeType: parse.NodePipe, Pos: n.Pos, Line: n.Line, Cmds: []*parse.CommandNode{command("step", n.Pos)}},
			}
			n.List.Nodes = append([]parse.Node{count}, n.List.Nodes...)
		case *parse.TemplateNode:
			err = fmt.Errorf("%w: template is not supported", ErrTemplate)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func command(name string, pos parse.Pos) *parse.CommandNode {
	return &parse.CommandNode{
		NodeType: parse.NodeCommand, Pos: pos,
		Args: []parse.Node{parse.NewIdentifier(name).SetPos(pos)},
	}
}

var escaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `[`, `\[`, `]`, `\]`, `<`, `\<`, `>`, `\>`, `|`, `\|`,
	`#`, `\#`, `~`, `\~`, `&`, `\&`, `!`, `\!`, `+`, `\+`, `-`, `\-`, `=`, `\=`, "\r\n", "<br>", "\n", "<br>",
)

// escape writes a value as text that Markdown shows as it is. A value that starts like an item of
// a numbered list ("1. ") is covered too.
func escape(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case markdownText:
		return string(v)
	case float64:
		return escapeText(plainNumber(v))
	}
	return escapeText(fmt.Sprint(v))
}

func escapeText(s string) string {
	s = escaper.Replace(s)
	digits := len(s) - len(strings.TrimLeft(s, "0123456789"))
	if digits > 0 && digits < len(s) && (s[digits] == '.' || s[digits] == ')') && (digits+1 == len(s) || s[digits+1] == ' ') {
		s = s[:digits] + `\` + s[digits:]
	}
	return s
}

func join(sep string, list any) (string, error) {
	switch l := list.(type) {
	case []string:
		return limited(strings.Join(l, sep))
	case []any:
		parts := make([]string, len(l))
		for i, v := range l {
			parts[i] = fmt.Sprint(v)
		}
		return limited(strings.Join(parts, sep))
	}
	return "", fmt.Errorf("join needs a list, got %T", list)
}

// formatNumber writes a number with decimals in a language: {{number .total 2 "pt-BR"}}
func formatNumber(v any, decimals int, lang ...string) (string, error) {
	f, err := toFloat(v)
	if err != nil {
		return "", err
	}
	if decimals < 0 || decimals > 10 {
		return "", errors.New("number takes 0 to 10 decimals")
	}
	tag := language.AmericanEnglish
	if len(lang) > 0 {
		if tag, err = language.Parse(lang[0]); err != nil {
			return "", fmt.Errorf("language %q: %w", lang[0], err)
		}
	}
	return message.NewPrinter(tag).Sprint(number.Decimal(f, number.Scale(decimals))), nil
}

// formatDate writes a date with a Go layout: {{date .when "02/01/2006"}}. The date is a time or
// text such as 2026-12-23 or 2026-12-23T10:00:00Z.
func formatDate(v any, layout string) (string, error) {
	if t, ok := v.(time.Time); ok {
		return t.Format(layout), nil
	}
	s := fmt.Sprint(v)
	for _, in := range []string{time.RFC3339, "2006-01-02T15:04:05", time.DateTime, time.DateOnly} {
		if t, err := time.Parse(in, s); err == nil {
			return t.Format(layout), nil
		}
	}
	return "", fmt.Errorf("%q is not a date like 2026-12-23", s)
}
