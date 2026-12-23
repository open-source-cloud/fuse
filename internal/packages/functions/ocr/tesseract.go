package ocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg" // decoder
	"image/png"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	pdfengine "github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultLanguages = "por+eng"
	defaultOCRDPI    = 300
	maxOCRPages      = 1000
	maxImagePixels   = 40_000_000
	pageTimeout      = 3 * time.Minute
	maxOutput        = 32 << 20
	maxErrorText     = 500
)

// languagePattern keeps the value a language name: Tesseract also reads it as a path.
var languagePattern = regexp.MustCompile(`^[A-Za-z]{3}(_[A-Za-z]+)*(\+[A-Za-z]{3}(_[A-Za-z]+)*)*$`)

var (
	// ErrNoTesseract is returned when the program is not installed
	ErrNoTesseract = errors.New("tesseract is not installed on this server: use the container image, set OCR_TESSERACT_PATH, or use ocr/datalab")
	// ErrBadLanguages is returned for a languages value that is not a list of language codes
	ErrBadLanguages = errors.New("languages must be Tesseract language codes joined with +, e.g. por+eng")
	// ErrBadLayout is returned for an unknown page segmentation mode
	ErrBadLayout = errors.New("layout must be a Tesseract page segmentation mode: 1, 3, 4, 6, 11 or 12")
	// ErrBadImage is returned when a file is not a PDF nor an image that can be read
	ErrBadImage = errors.New("the file must be a PDF, PNG or JPEG")
	// ErrImageTooLarge is returned for an image with too many pixels
	ErrImageTooLarge = fmt.Errorf("the image has more than %d pixels", maxImagePixels)
	// ErrTooManyPages is returned when too many pages are asked for at once
	ErrTooManyPages = fmt.Errorf("at most %d pages can be read at once: set pages", maxOCRPages)
	errOutputLimit  = errors.New("tesseract wrote more output than expected")
)

func tesseractMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		pdf.FileParam, pdf.ContentParam, pdf.PasswordParam, pdf.PagesParam,
		pdf.Param("languages", "string", "Tesseract language codes joined with + (default por+eng)", defaultLanguages),
		pdf.Param("dpi", "int", "Resolution PDF pages are drawn at, 36 to 600 (default 300)", defaultOCRDPI),
		pdf.Param("layout", "int", "Page segmentation mode: 3 automatic (default), 1 also turns rotated pages, 4 one column, 6 one block, 11 sparse text", 3),
		pdf.OutputParam, pdf.PageMarkersParam,
	}, []workflow.ParameterSchema{
		pdf.Param("text", "string", "The text of the pages", nil),
		pdf.Param("pages", "[]any", "Pages: page, text and confidence", nil),
		pdf.Param("pageCount", "int", "Pages in the file (1 for an image)", nil),
		pdf.Param("confidence", "float64", "Average confidence of the words, 0 to 100", nil),
		pdf.Param("size", "int", "Size of the text in bytes", nil),
		pdf.Param("file", "string", "Key the text was written to, when output is set", nil),
	})
}

type tesseractArgs struct {
	languages string
	dpi       int
	layout    int
}

func tesseractInput(input *workflow.FunctionInput) (tesseractArgs, error) {
	args := tesseractArgs{languages: input.GetStr("languages"), layout: input.GetInt("layout")}
	if args.languages == "" {
		args.languages = defaultLanguages
	}
	if !languagePattern.MatchString(args.languages) {
		return args, ErrBadLanguages
	}
	switch args.layout {
	case 0:
		args.layout = 3
	case 1, 3, 4, 6, 11, 12:
	default:
		return args, ErrBadLayout
	}
	var err error
	args.dpi, err = pdf.DPIInput(input, defaultOCRDPI)
	return args, err
}

func (o *ocrPkg) tesseract(ctx context.Context, execInfo *workflow.ExecutionInfo) (map[string]any, error) {
	input := execInfo.Input
	args, err := tesseractInput(input)
	if err != nil {
		return nil, err
	}
	program, err := exec.LookPath(o.TesseractPath)
	if err != nil {
		return nil, ErrNoTesseract
	}
	data, err := pdf.Load(ctx, o.Files, input)
	if err != nil {
		return nil, err
	}

	var words wordStats
	var pages []pdf.PageText
	read := func(page int, img *image.Gray, dpi int) error {
		text, stats, err := o.runTesseract(ctx, program, img, dpi, args)
		if err != nil {
			return fmt.Errorf("page %d: %w", page, err)
		}
		words.add(stats)
		pages = append(pages, pdf.PageText{Page: page, Text: text, Extra: map[string]any{"confidence": stats.average()}})
		return nil
	}

	count := 1
	if isPDF(data) {
		count, err = o.eachPage(ctx, data, input, args.dpi, read)
	} else {
		var img *image.Gray
		if img, err = decodeImage(data); err == nil {
			err = read(1, img, 0)
		}
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{"pageCount": count, "confidence": words.average()}
	return out, pdf.TextResult(ctx, o.Files, input, "text", pages, out)
}

// eachPage draws the selected pages one at a time. Each page opens the file again, so the PDF
// engine is free for other nodes while Tesseract works.
func (o *ocrPkg) eachPage(
	ctx context.Context, data []byte, input *workflow.FunctionInput, dpi int, read func(page int, img *image.Gray, dpi int) error,
) (int, error) {
	password := input.GetStr("password")
	count := 0
	var pages []int
	err := o.Engine.Read(ctx, data, password, func(_ context.Context, doc *pdfengine.Document) (err error) {
		count = doc.PageCount()
		pages, err = pdfengine.ParsePages(pdf.PagesInput(input), count)
		return err
	})
	if err != nil {
		return 0, err
	}
	if len(pages) > maxOCRPages {
		return 0, ErrTooManyPages
	}
	for _, page := range pages {
		var img *image.Gray
		used := dpi
		err := o.Engine.Read(ctx, data, password, func(_ context.Context, doc *pdfengine.Document) (err error) {
			img, used, err = doc.Render(page, dpi)
			return err
		})
		if err != nil {
			return 0, err
		}
		if err := read(page+1, img, used); err != nil {
			return 0, err
		}
	}
	return count, nil
}

// decodeImage reads an uploaded image in Go and returns its pixels, so the bytes a user sent
// never reach Tesseract's image libraries.
func decodeImage(data []byte) (*image.Gray, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, ErrBadImage
	}
	if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > maxImagePixels {
		return nil, ErrImageTooLarge
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadImage, err)
	}
	gray := image.NewGray(image.Rect(0, 0, config.Width, config.Height))
	draw.Draw(gray, gray.Rect, image.White, image.Point{}, draw.Src) // transparent parts are paper
	draw.Draw(gray, gray.Rect, src, src.Bounds().Min, draw.Over)
	return gray, nil
}

// runTesseract reads one page. The program gets the pixels on stdin and no shell, no file name
// and no environment from the engine. dpi is 0 when it is not known.
func (o *ocrPkg) runTesseract(ctx context.Context, program string, img *image.Gray, dpi int, args tesseractArgs) (string, wordStats, error) {
	select {
	case o.slots <- struct{}{}:
		defer func() { <-o.slots }()
	case <-ctx.Done():
		return "", wordStats{}, ErrTimeout
	}
	var stdin bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&stdin, img); err != nil {
		return "", wordStats{}, err
	}
	argv := []string{"stdin", "stdout", "-l", args.languages, "--psm", strconv.Itoa(args.layout)}
	if dpi > 0 {
		argv = append(argv, "--dpi", strconv.Itoa(max(dpi, 70)))
	}
	argv = append(argv, "tsv")

	ctx, cancel := context.WithTimeout(ctx, pageTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, argv...) //nolint:gosec // G204: the program comes from the server config and the arguments are checked in tesseractInput
	cmd.Env = tesseractEnv()
	cmd.Stdin = &stdin
	stdout, stderr := &cappedBuffer{limit: maxOutput}, &cappedBuffer{limit: maxErrorText, drop: true}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", wordStats{}, fmt.Errorf("tesseract stopped after %s", pageTimeout)
		}
		return "", wordStats{}, fmt.Errorf("tesseract: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	text, stats := parseTSV(stdout.String())
	return text, stats, nil
}

// cappedBuffer keeps up to limit bytes. Past it, it fails the write, or drops the rest.
type cappedBuffer struct {
	bytes.Buffer
	limit int
	drop  bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := b.limit - b.Len()
	if len(p) <= room {
		return b.Buffer.Write(p)
	}
	if !b.drop {
		return 0, errOutputLimit
	}
	_, _ = b.Buffer.Write(p[:max(room, 0)])
	return len(p), nil
}

type wordStats struct {
	words int
	sum   float64
}

func (s *wordStats) add(other wordStats) {
	s.words += other.words
	s.sum += other.sum
}

func (s wordStats) average() float64 {
	if s.words == 0 {
		return 0
	}
	return math.Round(10*s.sum/float64(s.words)) / 10
}

// Columns of Tesseract's TSV output
const (
	tsvLevel = iota
	_
	tsvBlock
	tsvParagraph
	tsvLine
	_
	_
	_
	_
	_
	tsvConfidence
	tsvText
	tsvColumns
)

const tsvWordLevel = "5"

// parseTSV rebuilds the text from the words: a line break between lines, and a blank line
// between paragraphs and blocks.
func parseTSV(tsv string) (string, wordStats) {
	var b strings.Builder
	var stats wordStats
	var paragraph, lineNo string
	for _, record := range strings.Split(tsv, "\n") {
		f := strings.SplitN(strings.TrimSuffix(record, "\r"), "\t", tsvColumns)
		if len(f) < tsvColumns || f[tsvLevel] != tsvWordLevel || strings.TrimSpace(f[tsvText]) == "" {
			continue
		}
		p := f[tsvBlock] + "." + f[tsvParagraph]
		switch {
		case b.Len() == 0:
		case p != paragraph:
			b.WriteString("\n\n")
		case f[tsvLine] != lineNo:
			b.WriteByte('\n')
		default:
			b.WriteByte(' ')
		}
		paragraph, lineNo = p, f[tsvLine]
		b.WriteString(f[tsvText])
		if confidence, err := strconv.ParseFloat(f[tsvConfidence], 64); err == nil && confidence >= 0 {
			stats.words++
			stats.sum += confidence
		}
	}
	return b.String(), stats
}
