package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/sfnt"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	captionsFile = "captions.ass"
	fontsDir     = "fonts"
	maxCues      = 5000
	maxCaptions  = 2 << 20 // bytes of a caption file
)

var (
	errCaptions = errors.New("captions must be the key of an .srt or .vtt file, or a list of objects with start, end and text")
	errNoCues   = errors.New("the captions file has no captions")
	errManyCues = fmt.Errorf("there are more than %d captions", maxCues)
	errCueTimes = errors.New("end must be after start")
	errFont     = errors.New("the font must be a TrueType or OpenType file (.ttf or .otf)")
)

// cue is a text shown for some time.
type cue struct {
	Start seconds `json:"start"`
	End   seconds `json:"end"`
	Text  string  `json:"text"`
}

// captionStyle is how captions look. Size is a percentage of the shorter side of the video.
type captionStyle struct {
	Position  string  `json:"position"`
	Size      seconds `json:"size"`
	Color     string  `json:"color"`
	Outline   string  `json:"outline"`
	Uppercase bool    `json:"uppercase"`
	Font      string  `json:"font"`

	family string
	bold   bool
}

var captionPositions = map[string]int{"bottom": 2, "middle": 5, "top": 8} // the alignments of the ASS format

func captionStyleInput(input *workflow.FunctionInput) (captionStyle, error) {
	style := captionStyle{}
	object, err := input.GetObject("captionStyle")
	if err != nil {
		return style, err
	}
	if object != nil {
		if err := decode(object, &style); err != nil {
			return style, fmt.Errorf("captionStyle: %w", err)
		}
	}
	if style.Position, err = choice("captionStyle.position", style.Position, []string{"bottom", "middle", "top"}); err != nil {
		return style, err
	}
	if style.Size == 0 {
		style.Size = 6
	}
	if _, err := inRange("captionStyle.size", float64(style.Size), 2, 20); err != nil {
		return style, err
	}
	if style.Color, err = colorOf("captionStyle.color", style.Color, "#ffffff"); err != nil {
		return style, err
	}
	style.Outline, err = colorOf("captionStyle.outline", style.Outline, "#000000")
	return style, err
}

// captionsInput reads the captions a workflow gave: a file, or a list.
func (j *job) captionsInput(ctx context.Context, value any) ([]cue, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return nil, nil
		}
		if !strings.HasPrefix(text, "[") {
			return j.captionsFile(ctx, text)
		}
	}
	var cues []cue
	if err := decodeList(value, &cues); err != nil {
		return nil, fmt.Errorf("%w (%w)", errCaptions, err)
	}
	return checkCues(cues)
}

func (j *job) captionsFile(ctx context.Context, key string) ([]cue, error) {
	data, err := j.Files.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("captions: %w", err)
	}
	if len(data) > maxCaptions {
		return nil, errManyCues
	}
	cues := parseCues(string(data))
	if len(cues) == 0 {
		return nil, errNoCues
	}
	return checkCues(cues)
}

func checkCues(cues []cue) ([]cue, error) {
	if len(cues) > maxCues {
		return nil, errManyCues
	}
	for i, c := range cues {
		if c.Start < 0 || c.End <= c.Start {
			return nil, itemError("captions", i, errCueTimes)
		}
	}
	return cues, nil
}

// cueTimes is the line with the times of a caption, in SRT (00:00:01,500) and in WebVTT (00:01.500).
var cueTimes = regexp.MustCompile(`^\s*(?:(\d+):)?(\d{1,2}):(\d{1,2})[.,](\d{1,3})\s*-->\s*(?:(\d+):)?(\d{1,2}):(\d{1,2})[.,](\d{1,3})`)

// parseCues reads SRT and WebVTT.
func parseCues(text string) []cue {
	var cues []cue
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\ufeff", "").Replace(text)
	for _, block := range strings.Split(text, "\n\n") {
		lines := strings.Split(strings.Trim(block, "\n"), "\n")
		at := slices.IndexFunc(lines, cueTimes.MatchString)
		if at < 0 {
			continue
		}
		m := cueTimes.FindStringSubmatch(lines[at])
		words := strings.TrimSpace(strings.Join(lines[at+1:], "\n"))
		if words != "" {
			cues = append(cues, cue{Start: clock(m[1:5]), End: clock(m[5:9]), Text: words})
		}
	}
	return cues
}

// clock adds up hours, minutes, seconds and a fraction.
func clock(parts []string) seconds {
	fraction := number("0." + parts[3])
	return seconds(number(parts[0])*3600 + number(parts[1])*60 + number(parts[2]) + fraction)
}

// splitCaption cuts a text in lines that are easy to read and gives each a share of the time, by
// its length. It is close to the voice, though not exact: exact times come from a transcription.
func splitCaption(text string, start, length float64, letters int) []cue {
	all := sentences(text)
	lines := make([]string, 0, len(all))
	total := 0
	for _, sentence := range all {
		lines = append(lines, balanced(sentence, letters)...)
	}
	for _, line := range lines {
		total += utf8.RuneCountInString(line)
	}
	cues := make([]cue, 0, len(lines))
	for _, line := range lines {
		end := start + length*float64(utf8.RuneCountInString(line))/float64(total)
		cues = append(cues, cue{Start: seconds(start), End: seconds(end), Text: line})
		start = end
	}
	return cues
}

// sentences returns the words of each sentence.
func sentences(text string) [][]string {
	words := strings.Fields(text)
	var all [][]string
	first := 0
	for i, word := range words {
		if i == len(words)-1 || strings.ContainsAny(word[len(word)-1:], ".!?") {
			all = append(all, words[first:i+1])
			first = i + 1
		}
	}
	return all
}

// balanced wraps words in as few lines as fit, and makes the lines as even as it can, so that no
// word is left alone at the end.
func balanced(words []string, letters int) []string {
	best := wrap(words, letters)
	for width := letters - 1; width > 0; width-- {
		lines := wrap(words, width)
		if len(lines) > len(best) {
			break
		}
		best = lines
	}
	return best
}

func wrap(words []string, letters int) []string {
	lines := []string{words[0]}
	for _, word := range words[1:] {
		last := &lines[len(lines)-1]
		if utf8.RuneCountInString(*last)+1+utf8.RuneCountInString(word) > letters {
			lines = append(lines, word)
			continue
		}
		*last += " " + word
	}
	return lines
}

// useFont puts the font of the captions in the folder: a file of the workflow, a font of Google
// Fonts, or Go Bold (BSD license), so that captions look the same on every server.
func (j *job) useFont(ctx context.Context, style *captionStyle) error {
	if err := os.MkdirAll(j.path(fontsDir), 0o700); err != nil {
		return err
	}
	data, bold, err := j.captionFont(ctx, style.Font)
	if err != nil {
		return fmt.Errorf("captionStyle.font: %w", err)
	}
	family, err := fontFamily(data)
	if err != nil {
		return err
	}
	style.family, style.bold = family, bold
	return os.WriteFile(j.path(fontsDir+"/captions.ttf"), data, 0o600)
}

func (j *job) captionFont(ctx context.Context, font string) (data []byte, bold bool, err error) {
	switch {
	case font == "":
		return gobold.TTF, true, nil
	case fontName.MatchString(font): // the key of a file has a dot
		return newGoogleFonts(j.HTTPClient).trueType(ctx, font)
	}
	data, err = j.Files.Get(ctx, font)
	return data, false, err
}

func fontFamily(data []byte) (string, error) {
	font, err := sfnt.Parse(data)
	if err != nil {
		return "", errFont
	}
	name, err := font.Name(nil, sfnt.NameIDFamily)
	if err != nil || name == "" || strings.ContainsAny(name, ",\n\r") {
		return "", errFont
	}
	return name, nil
}

// writeCaptions writes the captions in the ASS format, which ffmpeg draws on the frames.
func (j *job) writeCaptions(cues []cue, style captionStyle, width, height int) error {
	short := min(width, height)
	size := float64(short) * float64(style.Size) / 100
	// Apps cover the bottom of an upright video with the profile and the buttons.
	margin := height * 8 / 100
	if height > width {
		margin = height * 20 / 100
	}
	bold := 0
	if style.bold {
		bold = -1
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "[Script Info]\nScriptType: v4.00+\nPlayResX: %d\nPlayResY: %d\nWrapStyle: 0\nScaledBorderAndShadow: yes\n\n", width, height)
	b.WriteString("[V4+ Styles]\nFormat: Name, Fontname, Fontsize, PrimaryColour, OutlineColour, Bold, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV\n")
	fmt.Fprintf(&b, "Style: Default,%s,%.1f,%s,%s,%d,1,%.1f,0,%d,%d,%d,%d\n\n",
		style.family, size, assColor(style.Color), assColor(style.Outline), bold, size*0.09, captionPositions[style.Position], width/12, width/12, margin)
	b.WriteString("[Events]\nFormat: Layer, Start, End, Style, Text\n")
	for _, c := range cues {
		fmt.Fprintf(&b, "Dialogue: 0,%s,%s,Default,%s\n", assTime(float64(c.Start)), assTime(float64(c.End)), assText(c.Text, style.Uppercase))
	}
	return os.WriteFile(j.path(captionsFile), b.Bytes(), 0o600)
}

// assColor turns 1a2b3c into the order ASS uses, blue first.
func assColor(hex string) string { return "&H00" + hex[4:6] + hex[2:4] + hex[0:2] }

func assTime(s float64) string {
	c := int(s*100 + 0.5)
	return fmt.Sprintf("%d:%02d:%02d.%02d", c/360000, c/6000%60, c/100%60, c%100)
}

var tags = regexp.MustCompile(`</?[A-Za-z][^<>]*>|\{\\[^{}]*\}`)

// assText keeps the words and takes away the commands of the caption formats. A joiner after
// each backslash and a backslash before each brace make libass draw them.
func assText(text string, uppercase bool) string {
	text = tags.ReplaceAllString(text, "")
	if uppercase {
		text = strings.ToUpper(text)
	}
	text = strings.ReplaceAll(text, `\`, "\\\u2060")
	text = strings.NewReplacer("{", `\{`, "}", `\}`, "\r", "").Replace(text)
	return strings.ReplaceAll(strings.TrimSpace(text), "\n", `\N`)
}
