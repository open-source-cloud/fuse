package cli

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/fatih/color"
)

// uiFrame is how many lines are around the body: the title, the tabs, the head of the list, the message
// and the keys, with an empty line between them.
const uiFrame = 7

var (
	reverse = color.New(color.ReverseVideo).SprintFunc()
	padding = strings.Repeat(" ", 2)
)

// View draws the screen.
func (m *ui) View() tea.View {
	head, body := m.body()
	lines := []string{bold("fuse") + padding + m.target.String(), m.tabLine(), "", faint(head)}
	height := m.bodyHeight()
	for i := range height {
		if i < len(body) {
			lines = append(lines, body[i])
		} else {
			lines = append(lines, "")
		}
	}
	message, keys := m.footer()
	lines = append(lines, "", message, faint(keys))
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], m.width, "…")
	}
	view := tea.NewView(strings.Join(lines, "\n"))
	view.AltScreen = true
	view.WindowTitle = "fuse"
	return view
}

func (m *ui) bodyHeight() int { return max(1, m.height-uiFrame) }

func (m *ui) tabLine() string {
	names := []string{"1 Runs", "2 Workflows", "3 Servers"}
	for i, name := range names {
		if uiScreen(i) == m.tab() {
			names[i] = reverse(" " + name + " ")
		} else {
			names[i] = " " + name + " "
		}
	}
	return strings.Join(names, " ")
}

// body gives the head of the list and the lines that fit.
func (m *ui) body() (head string, lines []string) {
	if m.screen == uiRun {
		return "Run " + clean(m.runID), m.runBody()
	}
	var rows [][]string
	var state int // the column with a state, which gets a color
	switch m.screen {
	case uiRuns:
		rows = append(rows, []string{"STATE", "WORKFLOW", "STARTED", "TOOK", "RUN"})
		for _, r := range m.runs {
			rows = append(rows, []string{r.State, clean(r.SchemaID), ago(r.CreatedAt), runTook(r), clean(r.WorkflowID)})
		}
	case uiWorkflows:
		state = 1
		rows = append(rows, []string{"WORKFLOW", "STATE", "NAME"})
		for _, w := range m.workflows {
			rows = append(rows, []string{clean(w.SchemaID), onOrOff(w), clean(w.Name)})
		}
	default:
		state = -1
		rows = append(rows, []string{"NAME", "ADDRESS", ""})
		for _, s := range m.servers {
			here := ""
			if s.URL == m.target.URL {
				here = "shown here"
			}
			rows = append(rows, []string{s.Name, s.URL, here})
		}
	}
	return m.table(rows, state)
}

// table aligns the rows and gives the ones around the cursor.
func (m *ui) table(rows [][]string, state int) (head string, lines []string) {
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], ansi.StringWidth(cell))
		}
	}
	height, cursor := m.bodyHeight(), m.cursor[m.screen]
	first := max(0, min(cursor-height/2, len(rows)-1-height))
	for i, row := range rows {
		index := i - 1
		if index >= 0 && (index < first || index >= first+height) {
			continue
		}
		var line strings.Builder
		for c, cell := range row {
			padded := cell + strings.Repeat(" ", widths[c]-ansi.StringWidth(cell)) + padding
			if c == state && index >= 0 && index != cursor {
				padded = strings.Replace(padded, cell, stateColor(cell), 1)
			}
			line.WriteString(padded)
		}
		switch index {
		case -1:
			head = padding + line.String()
		case cursor: // the mark is for a terminal without colors
			lines = append(lines, reverse("> "+line.String()))
		default:
			lines = append(lines, padding+line.String())
		}
	}
	return head, lines
}

func (m *ui) runBody() []string {
	lines := m.traceLines()
	// The run may have changed since the last key.
	first := max(0, min(m.scroll, len(lines)-m.bodyHeight()))
	return lines[first:]
}

func (m *ui) traceLines() []string {
	if m.trace == nil {
		return nil
	}
	var text strings.Builder
	if err := printTrace(&text, m.trace, m.full); err != nil {
		return []string{red(err.Error())}
	}
	if m.trace.Error != nil {
		say(&text, "\n%s", red(clean(*m.trace.Error)))
	}
	return strings.Split(strings.TrimRight(text.String(), "\n"), "\n")
}

// footer is the line with a message, a question or the input, and the line with the keys.
func (m *ui) footer() (message, keys string) {
	switch {
	case m.starting != "":
		keys = fmt.Sprintf("enter run %s on %s   esc leave", m.starting, m.target)
		if m.note != "" {
			keys = m.note + "   " + keys
		}
		return m.input.View(), keys
	case m.question != nil:
		return yellow(m.question.text), "y yes   any other key no"
	}
	return m.message(), m.keys()
}

func (m *ui) message() string {
	switch {
	case m.note != "":
		return firstLine(m.note)
	case m.problem != "":
		return red(firstLine(m.problem))
	case !m.loaded && m.screen != uiServers:
		return faint("Loading")
	case m.screen == uiRuns:
		return m.runsMessage()
	case m.screen == uiWorkflows && len(m.workflows) == 0:
		return "No workflows. Publish a folder of them with: fuse apply <folder>"
	}
	return ""
}

func (m *ui) runsMessage() string {
	text := fmt.Sprintf("%d runs", m.totalRuns)
	if m.totalRuns > len(m.runs) {
		text = fmt.Sprintf("the last %d of %d runs", len(m.runs), m.totalRuns)
	}
	if m.onlySchema != "" {
		text += " of " + clean(m.onlySchema)
	}
	if m.onlyFailed {
		text += ", only the ones that failed"
	}
	return faint(text)
}

func (m *ui) keys() string {
	switch m.screen {
	case uiRuns:
		keys := "enter steps   c cancel   t retry   p run again   f only failed   tab next   q quit"
		if m.onlySchema != "" || m.onlyFailed {
			keys = "esc all runs   " + keys
		}
		return keys
	case uiWorkflows:
		return "enter its runs   r run   tab next   q quit"
	case uiServers:
		return "enter show it here   tab next   q quit"
	default:
		return "esc back   d inputs and outputs   c cancel   t retry   p run again   q quit"
	}
}

// firstLine keeps a message of several lines from moving the keys off the screen.
func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}
