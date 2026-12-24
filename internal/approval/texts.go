package approval

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Languages of the messages and the answer page.
const (
	LanguageEnglish    = "en"
	LanguagePortuguese = "pt-BR"
)

// Texts are the fixed words of the messages and the answer page in one language.
type Texts struct {
	Lang        string
	Subject     string // before the title, in the e-mail subject
	Intro       string
	Open        string
	LinkNote    string // the link is personal
	ExpiresIn   string // %s is the time left
	Approve     string
	Reject      string
	Comment     string
	Approved    string
	Rejected    string
	Expired     string
	Closed      string // the workflow no longer waits for it
	Invalid     string
	TryAgain    string
	AnsweredBy  string // %s is who answered
	Recorded    string
	day, days   string
	hour, hours string
	minutes     string
}

var texts = map[string]Texts{
	LanguageEnglish: {
		Lang: LanguageEnglish, Subject: "Approval needed", Intro: "Your answer is needed to continue:",
		Open:      "Review and answer",
		LinkNote:  "This link is yours. Whoever opens it can answer for you, so don't forward it.",
		ExpiresIn: "Answer within %s.", Approve: "Approve", Reject: "Reject", Comment: "Comment (optional)",
		Approved: "Approved", Rejected: "Rejected", Expired: "The time to answer has passed",
		Closed: "This request is no longer waiting for an answer", Invalid: "This link is not valid",
		TryAgain:   "Your answer could not be sent. Please try again.",
		AnsweredBy: "Answered by %s.", Recorded: "Your answer was recorded. You can close this page.",
		day: "day", days: "days", hour: "hour", hours: "hours", minutes: "minutes",
	},
	LanguagePortuguese: {
		Lang: LanguagePortuguese, Subject: "Aprovação necessária", Intro: "Precisamos da sua resposta para continuar:",
		Open:      "Ver e responder",
		LinkNote:  "Este link é só seu. Quem abrir pode responder no seu lugar, então não encaminhe.",
		ExpiresIn: "Responda em até %s.", Approve: "Aprovar", Reject: "Recusar", Comment: "Comentário (opcional)",
		Approved: "Aprovado", Rejected: "Recusado", Expired: "O prazo para responder acabou",
		Closed: "Este pedido não está mais esperando resposta", Invalid: "Este link não é válido",
		TryAgain:   "Não foi possível enviar sua resposta. Tente de novo.",
		AnsweredBy: "Respondido por %s.", Recorded: "Sua resposta foi registrada. Você já pode fechar esta página.",
		day: "dia", days: "dias", hour: "hora", hours: "horas", minutes: "minutos",
	},
}

// TextsFor returns the texts of a language, and false when it has none.
func TextsFor(language string) (Texts, bool) {
	for name, t := range texts {
		if strings.EqualFold(name, language) {
			return t, true
		}
	}
	return texts[LanguageEnglish], false
}

// Clean removes what the databases and message providers refuse: invalid UTF-8 and control
// characters other than line breaks and tabs.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// Deadline says how long is left to answer, rounded down, so nobody counts on time they
// don't have.
func (t Texts) Deadline(left time.Duration) string {
	hours := int(left.Hours())
	var amount string
	switch {
	case hours >= 48:
		amount = fmt.Sprintf("%d %s", hours/24, t.days)
	case hours >= 24:
		amount = "1 " + t.day
	case hours > 1:
		amount = fmt.Sprintf("%d %s", hours, t.hours)
	case hours == 1:
		amount = "1 " + t.hour
	default:
		amount = fmt.Sprintf("%d %s", max(int(left.Minutes()), 1), t.minutes)
	}
	return fmt.Sprintf(t.ExpiresIn, amount)
}
