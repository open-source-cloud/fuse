// Package pdf reads, renders and assembles PDF files with PDFium compiled to WebAssembly.
//
// PDFium parses untrusted input, so each document gets its own WebAssembly instance with a memory
// limit, no file system, no network and a deadline that stops it mid-instruction (ADR-0045). It
// needs no cgo and no system library, so it works in every build of the engine.
package pdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	pdfiumerrors "github.com/klippa-app/go-pdfium/errors"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

const (
	// DefaultTimeout bounds the work on one document (PDF_TIMEOUT)
	DefaultTimeout = 5 * time.Minute
	// DefaultMaxMemoryMB caps the memory of one document's instance (PDF_MAX_MEMORY_MB)
	DefaultMaxMemoryMB = 512
	// DefaultMaxConcurrent caps the documents open at the same time (PDF_MAX_CONCURRENT)
	DefaultMaxConcurrent = 2
	// maxPixels caps one rendered page. A page may declare any size, so the resolution is
	// lowered to stay under it.
	maxPixels = 40_000_000
	// maxPagesOpen is how many pages are read before the document is reopened to free memory.
	maxPagesOpen = 50
	// minTextChars is how many letters and digits a page needs to count as having text. A
	// scanned page often carries a short stamp or page number as real text.
	minTextChars = 20
	// maxInspected and minOutlines decide if a page without text is a picture of text.
	maxInspected  = 1000
	minOutlines   = 50
	wasmPagesInMB = 16
	maxWasmMB     = 4096
)

var (
	// ErrInvalid is returned when a file is not a PDF or is damaged past reading
	ErrInvalid = errors.New("the file is not a readable PDF")
	// ErrPassword is returned when a PDF needs a password, or the one given is wrong
	ErrPassword = errors.New("the PDF is encrypted: set password (or check the one given)")
	// ErrTimeout is returned when a document takes longer than the limit
	ErrTimeout = errors.New("reading the PDF took longer than the limit (PDF_TIMEOUT)")
	// ErrTooLarge is returned when a result is over its size limit
	ErrTooLarge = errors.New("the resulting PDF is over the size limit")
)

// Options are the limits of an Engine. Zero values mean the defaults.
type Options struct {
	Timeout       time.Duration
	MaxMemoryMB   int
	MaxConcurrent int
}

// Engine opens documents. It is safe for concurrent use.
type Engine struct {
	timeout time.Duration
	memory  uint32
	slots   chan struct{}
	cache   wazero.CompilationCache
}

// New creates an Engine. PDFium is compiled when the first document is opened, which takes a few
// seconds; the compiled code is kept for the next ones.
func New(opts Options) *Engine {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.MaxMemoryMB <= 0 {
		opts.MaxMemoryMB = DefaultMaxMemoryMB
	}
	if opts.MaxConcurrent <= 0 {
		opts.MaxConcurrent = DefaultMaxConcurrent
	}
	return &Engine{
		timeout: opts.Timeout,
		memory:  uint32(min(opts.MaxMemoryMB, maxWasmMB)) * wasmPagesInMB, //nolint:gosec // G115: capped at 4096
		slots:   make(chan struct{}, opts.MaxConcurrent),
		cache:   wazero.NewCompilationCache(),
	}
}

// Session is one sandboxed PDFium instance. It is not safe for concurrent use.
type Session struct {
	instance pdfium.Pdfium
}

// Document is an open PDF. It is valid until the function given to Engine.Do returns.
type Document struct {
	session  *Session
	ref      references.FPDF_DOCUMENT
	pages    int
	data     []byte
	password string
	current  int // page last read
	turned   int // pages read since the document was opened
}

// Do runs fn with a new sandboxed instance and discards the instance afterwards. It waits for a
// free slot. The context given to fn ends when the time is up.
func (e *Engine) Do(ctx context.Context, fn func(context.Context, *Session) error) (err error) {
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	case <-ctx.Done():
		return ErrTimeout
	}
	// A trap in the sandbox (out of memory, a stopped instance) can surface as a panic in the
	// bindings. It must fail this document, not the engine.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrInvalid, r)
		}
		if err != nil && ctx.Err() != nil {
			err = ErrTimeout
		}
	}()

	pool, err := webassembly.Init(webassembly.Config{
		Context:  ctx,
		MaxTotal: 1,
		FSConfig: wazero.NewFSConfig(), // nothing mounted
		Stdout:   io.Discard,
		Stderr:   io.Discard,
		RuntimeConfig: wazero.NewRuntimeConfig().
			WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
			WithCompilationCache(e.cache).
			WithMemoryLimitPages(e.memory).
			WithCloseOnContextDone(true),
	})
	if err != nil {
		return fmt.Errorf("start pdfium: %w", err)
	}
	defer closeQuietly(pool)
	instance, err := pool.GetInstanceWithContext(ctx)
	if err != nil {
		return fmt.Errorf("start pdfium: %w", err)
	}
	return fn(ctx, &Session{instance: instance})
}

// Read opens data in a new instance and runs fn on it.
func (e *Engine) Read(ctx context.Context, data []byte, password string, fn func(context.Context, *Document) error) error {
	return e.Do(ctx, func(ctx context.Context, s *Session) error {
		doc, err := s.Open(data, password)
		if err != nil {
			return err
		}
		return fn(ctx, doc)
	})
}

// closeQuietly closes the pool. An instance stopped by its deadline can panic on close.
func closeQuietly(pool pdfium.Pool) {
	defer func() { _ = recover() }()
	_ = pool.Close()
}

// Open opens a document. data is read on demand and must not change while the session is used.
func (s *Session) Open(data []byte, password string) (*Document, error) {
	ref, err := s.open(data, password)
	if err != nil {
		return nil, err
	}
	count, err := s.instance.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: ref})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return &Document{session: s, ref: ref, pages: count.PageCount, data: data, password: password, current: -1}, nil
}

func (s *Session) open(data []byte, password string) (references.FPDF_DOCUMENT, error) {
	req := &requests.OpenDocument{FileReader: bytes.NewReader(data), FileReaderSize: int64(len(data))}
	if password != "" {
		req.Password = &password
	}
	opened, err := s.instance.OpenDocument(req)
	if err != nil {
		if errors.Is(err, pdfiumerrors.ErrPassword) {
			return "", ErrPassword
		}
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return opened.Document, nil
}

// turnTo prepares to read a page (0 based). PDFium keeps the fonts and images of every page it
// read until the document is closed, so a long document is reopened now and then. Without this a
// newspaper of hundreds of pages goes over the memory limit.
func (d *Document) turnTo(index int) error {
	if index == d.current {
		return nil
	}
	if d.turned >= maxPagesOpen {
		if _, err := d.session.instance.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: d.ref}); err != nil {
			return fmt.Errorf("read page %d: %w", index+1, err)
		}
		ref, err := d.session.open(d.data, d.password)
		if err != nil {
			return fmt.Errorf("read page %d: %w", index+1, err)
		}
		d.ref, d.turned = ref, 0
	}
	d.current = index
	d.turned++
	return nil
}

// PageCount returns the number of pages.
func (d *Document) PageCount() int { return d.pages }

func (d *Document) page(index int) requests.Page {
	return requests.Page{ByIndex: &requests.PageByIndex{Document: d.ref, Index: index}}
}

// Metadata returns the document information, keyed by its PDF name (Title, Author, ...). Empty
// values are left out.
func (d *Document) Metadata() map[string]string {
	out := map[string]string{}
	meta, err := d.session.instance.GetMetaData(&requests.GetMetaData{Document: d.ref})
	if err != nil {
		return out
	}
	for _, tag := range meta.Tags {
		if tag.Value != "" {
			out[tag.Tag] = tag.Value
		}
	}
	return out
}

// Text returns the plain text of a page (0 based), in the order the file stores it.
func (d *Document) Text(index int) (string, error) {
	text, err := d.StoredText(index)
	if err != nil {
		return "", err
	}
	res, err := d.session.instance.GetPageTextStructured(&requests.GetPageTextStructured{
		Page: d.page(index), Mode: requests.GetPageTextStructuredModeChars, CollectFontInformation: true,
	})
	if err != nil {
		return "", fmt.Errorf("read page %d: %w", index+1, err)
	}
	return cleanText(dropHiddenSpaces(text, toGlyphs(res.Chars))), nil
}

// StoredText is Text with every space the file has, also those that do not show on the page. It
// takes a third of the time, and is enough to tell if a page has text.
func (d *Document) StoredText(index int) (string, error) {
	if err := d.turnTo(index); err != nil {
		return "", err
	}
	res, err := d.session.instance.GetPageText(&requests.GetPageText{Page: d.page(index)})
	if err != nil {
		return "", fmt.Errorf("read page %d: %w", index+1, err)
	}
	return res.Text, nil
}

// LacksText reports whether a page shows something but has almost no text, as a scan does. A
// blank page does not count.
func (d *Document) LacksText(index int, text string) (bool, error) {
	if countAlphanumeric(text) >= minTextChars {
		return false, nil
	}
	if err := d.turnTo(index); err != nil {
		return false, err
	}
	objects, err := d.session.instance.FPDFPage_CountObjects(&requests.FPDFPage_CountObjects{Page: d.page(index)})
	if err != nil {
		return false, fmt.Errorf("read page %d: %w", index+1, err)
	}
	if objects.Count == 0 {
		return false, nil
	}
	paths := 0
	for i := range min(objects.Count, maxInspected) {
		obj, err := d.session.instance.FPDFPage_GetObject(&requests.FPDFPage_GetObject{Page: d.page(index), Index: i})
		if err != nil {
			continue
		}
		kind, err := d.session.instance.FPDFPageObj_GetType(&requests.FPDFPageObj_GetType{PageObject: obj.PageObject})
		if err != nil {
			continue
		}
		switch kind.Type {
		case enums.FPDF_PAGEOBJ_IMAGE, enums.FPDF_PAGEOBJ_FORM:
			return true, nil
		case enums.FPDF_PAGEOBJ_PATH:
			// Text converted to outlines is a page full of paths. A few are only rules or a frame.
			if paths++; paths > minOutlines {
				return true, nil
			}
		}
	}
	return false, nil
}

// Render draws a page (0 based) in gray. The resolution is lowered when the page would be over
// the pixel limit; the resolution used is returned.
func (d *Document) Render(index, dpi int) (*image.Gray, int, error) {
	if err := d.turnTo(index); err != nil {
		return nil, 0, err
	}
	size, err := d.session.instance.GetPageSize(&requests.GetPageSize{Page: d.page(index)})
	if err != nil {
		return nil, 0, fmt.Errorf("read page %d: %w", index+1, err)
	}
	dpi = fitDPI(size.Width, size.Height, dpi)
	res, err := d.session.instance.RenderPageInDPI(&requests.RenderPageInDPI{
		Page: d.page(index), DPI: dpi, ImageFormat: requests.RenderImageFormatGrayscale,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("render page %d: %w", index+1, err)
	}
	defer res.Cleanup()
	gray, ok := res.Result.RenderedImage.(*image.Gray)
	if !ok {
		return nil, 0, fmt.Errorf("render page %d: unexpected image type %T", index+1, res.Result.RenderedImage)
	}
	// The pixels live in the sandbox's memory until Cleanup.
	out := *gray
	out.Pix = bytes.Clone(gray.Pix)
	return &out, dpi, nil
}

func fitDPI(width, height float64, dpi int) int {
	pixels := width / 72 * height / 72 * float64(dpi) * float64(dpi)
	if pixels <= maxPixels || pixels <= 0 {
		return dpi
	}
	return max(1, int(float64(dpi)*math.Sqrt(maxPixels/pixels)))
}

// Part is a source document and the pages (0 based) taken from it. Nil pages means all.
type Part struct {
	Document *Document
	Pages    []int
}

// Assemble writes a new PDF with the pages of each part, in order.
func (s *Session) Assemble(parts []Part, limit int64) ([]byte, int, error) {
	created, err := s.instance.FPDF_CreateNewDocument(&requests.FPDF_CreateNewDocument{})
	if err != nil {
		return nil, 0, err
	}
	total := 0
	for _, part := range parts {
		pages := part.Pages
		if pages == nil {
			pages = allPages(part.Document.pages)
		}
		if _, err := s.instance.FPDF_ImportPagesByIndex(&requests.FPDF_ImportPagesByIndex{
			Source: part.Document.ref, Destination: created.Document, PageIndices: pages, Index: total,
		}); err != nil {
			return nil, 0, fmt.Errorf("copy pages: %w", err)
		}
		total += len(pages)
	}
	out := &limitedBuffer{limit: limit}
	if _, err := s.instance.FPDF_SaveAsCopy(&requests.FPDF_SaveAsCopy{Document: created.Document, FileWriter: out}); err != nil {
		if out.full {
			return nil, 0, ErrTooLarge
		}
		return nil, 0, fmt.Errorf("save pdf: %w", err)
	}
	if out.full {
		return nil, 0, ErrTooLarge
	}
	return out.Bytes(), total, nil
}

type limitedBuffer struct {
	bytes.Buffer
	limit int64
	full  bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if int64(b.Len()+len(p)) > b.limit {
		b.full = true
		return 0, ErrTooLarge
	}
	return b.Buffer.Write(p)
}

func allPages(n int) []int {
	pages := make([]int, n)
	for i := range pages {
		pages[i] = i
	}
	return pages
}

// lineEndHyphen is what PDFium returns for a hyphen that splits a word between two lines.
const lineEndHyphen = "\u0002"

// cleanText joins words split between lines and drops control characters.
func cleanText(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	s = strings.ReplaceAll(s, lineEndHyphen+"\n", "")
	s = strings.ReplaceAll(s, lineEndHyphen, "-")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == '\ufffe' || r == '\uffff' {
			return -1
		}
		return r
	}, s)
}

func countAlphanumeric(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return n
}
