package elevenlabs

import (
	"math"
	"strings"
	"unicode"
)

const (
	defaultCaptionLength = 40
	// longPause is the silence, in seconds, that ends a caption
	longPause = 0.7
	// hold is how long, in seconds, a caption may stay while nothing is said, so that captions do not blink
	hold = 0.4
)

// alignment is when each character is said, in seconds.
type alignment struct {
	Characters []string  `json:"characters"`
	Starts     []float64 `json:"character_start_times_seconds"`
	Ends       []float64 `json:"character_end_times_seconds"`
}

type word struct {
	text       string
	start, end float64
	// joined says that no space comes before it
	joined bool
}

// words puts the characters together, without the directions in brackets, which are not said.
func (a *alignment) words() []word {
	if a == nil || len(a.Starts) != len(a.Characters) || len(a.Ends) != len(a.Characters) {
		return nil
	}
	var found []word
	var closing string
	apart := true
	for i, c := range a.Characters {
		switch {
		case closing != "":
			if c == closing {
				closing = ""
			}
		case c == "[" && closes(a.Characters[i:], "]"):
			closing, apart = "]", true
		case c == "<" && closes(a.Characters[i:], ">"):
			closing, apart = ">", true
		case strings.TrimSpace(c) == "":
			apart = true
		default:
			alone := withoutSpaces(c)
			if n := len(found); apart || alone {
				found = append(found, word{text: c, start: a.Starts[i], end: a.Ends[i], joined: !apart && n > 0})
			} else {
				found[n-1].text += c
				found[n-1].end = a.Ends[i]
			}
			apart = false
		}
	}
	return found
}

func closes(characters []string, end string) bool {
	for _, c := range characters {
		if c == end {
			return true
		}
	}
	return false
}

// withoutSpaces tells if the character is of a language that has no spaces between words.
func withoutSpaces(c string) bool {
	for _, r := range c {
		return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana)
	}
	return false
}

// captions splits what is said where a sentence ends, where there is a pause, or where the text gets
// longer than limit characters.
func captions(words []word, limit int) []map[string]any {
	found := []map[string]any{}
	var text string
	var start, end float64
	add := func(next float64) {
		found = append(found, map[string]any{"start": seconds(start), "end": seconds(max(end, min(next, end+hold))), "text": text})
	}
	for i, w := range words {
		space := " "
		if w.joined {
			space = ""
		}
		if i > 0 {
			longer := len([]rune(text+space+w.text)) > limit
			if longer || w.start-end > longPause || strings.ContainsAny(last(text), ".!?…。！？") {
				add(w.start)
				text = ""
			}
		}
		if text == "" {
			text, start = w.text, w.start
		} else {
			text += space + w.text
		}
		end = w.end
	}
	if text != "" {
		add(end + hold)
	}
	return found
}

// last returns the last character that is not a closing quote or bracket.
func last(text string) string {
	runes := []rune(strings.TrimRight(text, `"'”’»)`))
	if len(runes) == 0 {
		return ""
	}
	return string(runes[len(runes)-1])
}

// seconds rounds a time to the millisecond.
func seconds(v float64) float64 { return math.Round(v*1000) / 1000 }
