// Package archive reads the text files inside a ZIP, for exports that arrive as one archive of XML,
// CSV or JSON files, and makes a ZIP out of files.
package archive

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

const (
	// PackageID is the id of the archive package
	PackageID = "fuse/pkg/archive"
	// ZipReadFunctionID is the id of the zip-read function
	ZipReadFunctionID = "zip-read"

	// maxText is the most text one node returns, the same as the data package accepts.
	maxText = 64 << 20
	// maxEntries keeps a small archive from listing millions of empty files.
	maxEntries    = 50_000
	flagEncrypted = 0x1
)

var (
	// ErrNotZip is returned when the file is not a ZIP, such as an error page saved as one
	ErrNotZip = errors.New("the file is not a readable ZIP")
	// ErrEncrypted is returned for an entry that needs a password
	ErrEncrypted = errors.New("the ZIP is protected by a password, which is not supported")
	// ErrTooMuchText is returned when the chosen files unzip to more than the limit
	ErrTooMuchText = errors.New("the files unzip to more than 64 MiB: choose fewer with match")
	// ErrTooManyEntries is returned when the archive lists too many files
	ErrTooManyEntries = errors.New("the ZIP has more than 50000 files")
	// ErrNotText is returned when a file is not in the given encoding
	ErrNotText = errors.New("not text in this encoding: set match to leave it out, or encoding")
	// ErrBadEncoding is returned for an unknown encoding
	ErrBadEncoding = errors.New("encoding must be utf-8, latin1 or windows-1252")
	// ErrBadMatch is returned for a malformed pattern
	ErrBadMatch = errors.New("match must be a pattern such as *.xml")
)

// New creates the archive package. store may be nil, then only inline content works.
func New(store *files.Store) *workflow.Package {
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(ZipReadFunctionID, zipReadMetadata(), makeZipRead(store)),
		workflow.NewFunction(ZipWriteFunctionID, zipWriteMetadata(), makeZipWrite(store)),
	).Repeatable()
}

func zipReadMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{Parameters: []workflow.ParameterSchema{
			{Name: "file", Type: "string", Description: "File key of the ZIP"},
			{Name: "contentBase64", Type: "string", Description: "Inline ZIP in base64, used when file is not set"},
			{Name: "match", Type: "string", Description: "Which files to read, by name without folder: *.xml. Case is ignored", Default: "*"},
			{Name: "encoding", Type: "string", Validations: []string{"in=utf-8,latin1,windows-1252"}, Description: "Text encoding: utf-8 (default), latin1 (ISO-8859-1) or windows-1252", Default: "utf-8"},
		}},
		Output: workflow.OutputMetadata{Parameters: []workflow.ParameterSchema{
			{Name: "entries", Type: "[]any", Description: "The files read, in the order of the ZIP: name (with folder), size in bytes and text"},
			{Name: "count", Type: "int", Description: "How many files were read"},
			{Name: "skipped", Type: "int", Description: "How many files did not match"},
		}},
	}
}

func makeZipRead(store *files.Store) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		decoder, err := decoderFor(input.GetStr("encoding"))
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		data, err := store.Load(execInfo.Context(), input.GetStr, files.Source{Key: "file", Base64: "contentBase64"})
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		entries, skipped, err := readZip(data, input.GetStr("match"), decoder)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(map[string]any{
			"entries": entries, "count": len(entries), "skipped": skipped,
		}), nil
	}
}

func readZip(data []byte, match string, decoder *encoding.Decoder) (entries []any, skipped int, err error) {
	pattern := strings.ToLower(match)
	if pattern == "" {
		pattern = "*"
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return nil, 0, ErrBadMatch
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, 0, ErrNotZip
	}
	if len(archive.File) > maxEntries {
		return nil, 0, ErrTooManyEntries
	}
	entries, left := []any{}, int64(maxText)
	for _, f := range archive.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if ok, _ := path.Match(pattern, strings.ToLower(path.Base(f.Name))); !ok {
			skipped++
			continue
		}
		raw, err := readEntry(f, left)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", f.Name, err)
		}
		left -= int64(len(raw))
		text, err := decode(raw, decoder)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", f.Name, err)
		}
		entries = append(entries, map[string]any{"name": f.Name, "size": len(raw), "text": text})
	}
	return entries, skipped, nil
}

// readEntry reads one file, up to limit bytes. The size in the header is not trusted.
func readEntry(f *zip.File, limit int64) ([]byte, error) {
	if f.Flags&flagEncrypted != 0 {
		return nil, ErrEncrypted
	}
	r, err := f.Open()
	if err != nil {
		return nil, ErrNotZip
	}
	defer func() { _ = r.Close() }()
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotZip, err)
	}
	if int64(len(raw)) > limit {
		return nil, ErrTooMuchText
	}
	return raw, nil
}

// decoderFor returns nil for UTF-8, which needs no conversion.
func decoderFor(name string) (*encoding.Decoder, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "utf-8", "utf8":
		return nil, nil
	case "latin1", "latin-1", "iso-8859-1":
		return charmap.ISO8859_1.NewDecoder(), nil
	case "windows-1252", "cp1252":
		return charmap.Windows1252.NewDecoder(), nil
	}
	return nil, ErrBadEncoding
}

func decode(raw []byte, decoder *encoding.Decoder) (string, error) {
	if decoder != nil {
		converted, err := decoder.Bytes(raw)
		if err != nil {
			return "", ErrNotText
		}
		return string(converted), nil
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(raw) {
		return "", ErrNotText
	}
	return string(raw), nil
}
