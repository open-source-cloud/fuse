package document

import (
	"strings"
	"unicode"
)

// word is a piece of a line with one format: letters, or the spaces between them
type word struct {
	Run
	width float64
	space bool
}

type line []word

func (l line) width() float64 {
	total := 0.0
	for _, w := range l {
		total += w.width
	}
	return total
}

// wrap breaks runs into lines of at most width, at a font size, both in the same unit.
func (s fontSet) wrap(runs []Run, size, width float64) []line {
	var lines []line
	var current line
	used := 0.0
	flush := func() {
		for len(current) > 0 && current[len(current)-1].space {
			current = current[:len(current)-1]
		}
		lines = append(lines, current)
		current, used = nil, 0
	}
	for _, chunk := range s.chunks(runs, size) {
		if chunk[0].Break {
			flush()
			continue
		}
		total := line(chunk).width()
		if used+total > width && len(current) > 0 {
			if chunk[0].space {
				continue // the line ends here, and the next word starts another
			}
			flush()
		}
		if chunk[0].space && len(current) == 0 {
			continue
		}
		for _, w := range chunk {
			if used+w.width > width {
				for _, part := range s.split(w, size, width-used, width) {
					if used+part.width > width && len(current) > 0 {
						flush()
					}
					current, used = append(current, part), used+part.width
				}
				continue
			}
			current, used = append(current, w), used+w.width
		}
	}
	if len(current) > 0 || len(lines) == 0 {
		flush()
	}
	return lines
}

// chunks groups runs into what cannot be broken: spaces, or letters without a space between them,
// even when their format changes, as in **a**b.
func (s fontSet) chunks(runs []Run, size float64) [][]word {
	var out [][]word
	for _, r := range runs {
		if r.Break {
			out = append(out, []word{{Run: r}})
			continue
		}
		for _, text := range pieces(r.Text) {
			w := word{Run: r, space: unicode.IsSpace([]rune(text)[0])}
			w.Text = text
			if w.space {
				w.Text = " "
			}
			w.width = s.of(r).width(w.Text) * size
			if n := len(out); n > 0 && !w.space && !out[n-1][0].space && !out[n-1][0].Break {
				out[n-1] = append(out[n-1], w)
				continue
			}
			out = append(out, []word{w})
		}
	}
	return out
}

// pieces splits text into words and the spaces between them. A no-break space is a letter.
func pieces(text string) []string {
	var out []string
	start, space := 0, false
	for i, r := range text {
		is := unicode.IsSpace(r) && r != '\u00a0' && r != '\u202f'
		if i > 0 && is != space {
			out = append(out, text[start:i])
			start = i
		}
		space = is
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}

// split cuts a word that is wider than a line. The first part fits in first.
func (s fontSet) split(w word, size, first, width float64) []word {
	m := s.of(w.Run)
	var out []word
	var b strings.Builder
	used, limit := 0.0, first
	cut := func() {
		part := w
		part.Text, part.width = b.String(), used
		out = append(out, part)
		b.Reset()
		used, limit = 0, width
	}
	for _, r := range w.Text {
		n := m.width(string(r)) * size
		if used+n > limit {
			if b.Len() > 0 {
				cut()
			} else {
				limit = width
			}
		}
		b.WriteRune(r)
		used += n
	}
	if b.Len() > 0 {
		cut()
	}
	return out
}
