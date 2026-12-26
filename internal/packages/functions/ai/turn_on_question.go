package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The question a person reads before a workflow of an agent is turned on (ADR-0112). The engine writes
// it from the saved workflow. Texts of the model are quoted on one line, so they cannot pass for the
// words of the engine, and nothing is cut: a workflow that does not fit is not asked about.

const (
	// maxQuestion is the longest message of an approval.
	maxQuestion = 10000
	shownStarts = 3
	startLayout = "2006-01-02 15:04"
)

// plainName is a text that needs no quotes.
var plainName = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

type (
	turnOnQuestion struct {
		agent   string
		doc     *workflowDoc
		steps   map[string]workflowStep
		trigger *storedTrigger
		starts  []time.Time
		reason  string
	}
	// questionTexts are formats; each %s is already safe to show.
	questionTexts struct {
		title, intro, schedule, next, input, webhook, byKey, byAuthor, environment, does, reason, steps,
		runs, after, when, onError, from string
	}
)

var (
	questionEnglish = questionTexts{
		title:       "Turn on the workflow %s",
		intro:       "The agent of the workflow %s wrote a workflow and asks to turn it on. If you approve, it starts by itself until somebody turns it off. The approval is for the version below only.",
		schedule:    "Starts on the schedule %s, timezone %s.",
		next:        "Next starts: %s.",
		input:       "Input of every run: %s",
		webhook:     "Starts when somebody sends a POST to %s with %s. What they send is the input of the run.",
		byKey:       "an API key of this Fuse",
		byAuthor:    "the token that the author of the agent chose",
		environment: "Environment: %s",
		does:        "What it does, in the words of the agent: %s",
		reason:      "Why, in the words of the agent: %s",
		steps:       "Steps:",
		runs:        "%d. %s runs %s",
		after:       ", after %s",
		when:        " (when %s)",
		onError:     " (when it fails)",
		from:        "taken from %s",
	}
	questionPortuguese = questionTexts{
		title:       "Ligar o workflow %s",
		intro:       "O agente do workflow %s escreveu um workflow e pede para ligar. Se você aprovar, ele começa sozinho até alguém desligar. A aprovação vale só para a versão abaixo.",
		schedule:    "Começa no horário %s, fuso %s.",
		next:        "Próximos inícios: %s.",
		input:       "Entrada de cada execução: %s",
		webhook:     "Começa quando alguém envia um POST para %s com %s. O que for enviado é a entrada da execução.",
		byKey:       "uma chave de API deste Fuse",
		byAuthor:    "o token escolhido por quem criou o agente",
		environment: "Ambiente: %s",
		does:        "O que faz, nas palavras do agente: %s",
		reason:      "Motivo, nas palavras do agente: %s",
		steps:       "Passos:",
		runs:        "%d. %s executa %s",
		after:       ", depois de %s",
		when:        " (quando %s)",
		onError:     " (quando falha)",
		from:        "vem de %s",
	}
)

func (q turnOnQuestion) write(language string) (title, message string, err error) {
	t := questionEnglish
	if language == "pt-BR" {
		t = questionPortuguese
	}
	parts := []string{fmt.Sprintf(t.intro, plain(q.agent)), q.when(t)}
	if q.doc.Description != "" {
		parts = append(parts, fmt.Sprintf(t.does, shown(q.doc.Description)))
	}
	parts = append(parts, fmt.Sprintf(t.reason, shown(q.reason)), q.what(t))
	message = strings.Join(parts, "\n\n")
	if utf8.RuneCountInString(message) > maxQuestion {
		return "", "", fmt.Errorf("the workflow is too long to show to the person who decides (%d characters at most): make it shorter", maxQuestion)
	}
	return fmt.Sprintf(t.title, plain(q.doc.Name)), message, nil
}

// when says what starts the workflow.
func (q turnOnQuestion) when(t questionTexts) string {
	if hook := q.trigger.Webhook; hook != nil {
		access := t.byKey
		if hook.Auth.Token != "" {
			access = t.byAuthor
		}
		return fmt.Sprintf(t.webhook, webhookPrefix+hook.Path, access) + "\n" + fmt.Sprintf(t.environment, plain(hook.Environment))
	}
	schedule := q.trigger.Cron
	next := make([]string, 0, shownStarts)
	for _, at := range q.starts[:min(len(q.starts), shownStarts)] {
		next = append(next, at.Format(startLayout))
	}
	lines := []string{fmt.Sprintf(t.schedule, shown(schedule.Expression), plain(schedule.Timezone)), fmt.Sprintf(t.next, strings.Join(next, ", "))}
	if len(schedule.Input) > 0 {
		lines = append(lines, fmt.Sprintf(t.input, shown(schedule.Input)))
	}
	return strings.Join(append(lines, fmt.Sprintf(t.environment, plain(schedule.Environment))), "\n")
}

// what lists the steps with every input the model filled in.
func (q turnOnQuestion) what(t questionTexts) string {
	lines := []string{t.steps}
	for i, node := range q.doc.Nodes {
		function := plain(node.Function)
		if step := q.steps[node.Function]; step.functionID != node.Function {
			function += " (" + plain(step.functionID) + ")"
		}
		lines = append(lines, fmt.Sprintf(t.runs, i+1, plain(node.ID), function))
		for _, edge := range q.doc.Edges {
			if edge.To != node.ID {
				continue
			}
			line := "   " + strings.TrimPrefix(fmt.Sprintf(t.after, plain(edge.From)), ", ")
			if c := edge.Conditional; c != nil {
				line += fmt.Sprintf(t.when, condition(c))
			}
			if edge.OnError {
				line += t.onError
			}
			lines = append(lines, line)
			for _, m := range edge.Input {
				value := shown(m.Value)
				if m.Source == mappingFlow {
					value = fmt.Sprintf(t.from, plain(m.Variable))
				}
				lines = append(lines, "   - "+plain(m.MapTo)+": "+value)
			}
		}
	}
	return strings.Join(lines, "\n")
}

func condition(c *workflowCondition) string {
	text := plain(c.Name)
	if c.Value != nil {
		text += " = " + shown(c.Value)
	}
	if c.Expression != "" {
		text += ", " + shown(c.Expression)
	}
	return text
}

// plain shows a short text, in quotes when it has more than letters, digits and a few signs.
func plain(text string) string {
	if plainName.MatchString(text) {
		return text
	}
	return shown(text)
}

// shown writes a value as JSON on one line. Characters that do not show, or that change the direction
// of the text, are written as their codes.
func shown(value any) string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "?"
	}
	var out strings.Builder
	for _, r := range strings.TrimSuffix(b.String(), "\n") {
		if unicode.IsPrint(r) {
			out.WriteRune(r)
			continue
		}
		fmt.Fprintf(&out, `\u{%x}`, r)
	}
	return out.String()
}
