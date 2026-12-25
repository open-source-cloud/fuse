package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// ZipWriteFunctionID is the id of the zip-write function
	ZipWriteFunctionID = "zip-write"

	// maxInline is the largest ZIP returned inline. Outputs are saved with the run.
	maxInline = 1 << 20

	// The content fields of an entry
	fieldFile   = "file"
	fieldText   = "text"
	fieldBase64 = "contentBase64"
)

var (
	// ErrEntriesRequired is returned when there is nothing to put in the ZIP
	ErrEntriesRequired = errors.New("entries must be a list with at least one file")
	// ErrTooManyToWrite is returned when entries has more files than zip-read accepts
	ErrTooManyToWrite = errors.New("entries has more than 50000 files")
	// ErrBadEntry is returned for an entry that is neither a file key nor an object with one content
	ErrBadEntry = errors.New("must be a file key, or an object with one of file, text or contentBase64")
	// ErrBadName is returned for a name that is missing or could be written outside the folder it is unzipped in
	ErrBadName = errors.New("name must be a relative path such as notes/1.xml")
	// ErrSameName is returned when two entries have the same name
	ErrSameName = errors.New("two files have this name: give each its own name")
	// ErrInlineTooLarge is returned for a ZIP over maxInline without an output key
	ErrInlineTooLarge = errors.New("the ZIP is over 1 MiB: set output to write it to the object store")
)

func zipWriteMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{Parameters: []workflow.ParameterSchema{
			{Name: "entries", Type: "[]any", Required: true, Description: "The files to put in the ZIP, in order. Each is a file key, or an object with name (with folder) and one of file (a file key), text or contentBase64"},
			{Name: "output", Type: "string", Description: "File key to write the ZIP to. When empty it is returned inline, up to 1 MiB"},
		}},
		Output: workflow.OutputMetadata{Parameters: []workflow.ParameterSchema{
			{Name: "file", Type: "string", Description: "Key the ZIP was written to, when output is set"},
			{Name: "contentBase64", Type: "string", Description: "The ZIP in base64, when output is not set"},
			{Name: "size", Type: "int", Description: "Size of the ZIP in bytes"},
			{Name: "count", Type: "int", Description: "How many files are in the ZIP"},
		}},
	}
}

func makeZipWrite(store *files.Store) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		out, err := zipWrite(execInfo.Context(), execInfo.Input, store)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(out), nil
	}
}

func zipWrite(ctx context.Context, input *workflow.FunctionInput, store *files.Store) (map[string]any, error) {
	entries := listOf(input.Get("entries"))
	if len(entries) == 0 {
		return nil, ErrEntriesRequired
	}
	if len(entries) > maxEntries {
		return nil, ErrTooManyToWrite
	}
	data, err := writeZip(ctx, entries, store)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"size": len(data), "count": len(entries)}
	if output := input.GetStr("output"); output != "" {
		out["file"], err = store.Put(ctx, output, data)
		return out, err
	}
	if len(data) > maxInline {
		return nil, ErrInlineTooLarge
	}
	out["contentBase64"] = base64.StdEncoding.EncodeToString(data)
	return out, nil
}

// listOf also takes the list of file keys that another function returns as []string.
func listOf(v any) []any {
	switch list := v.(type) {
	case []any:
		return list
	case []string:
		out := make([]any, len(list))
		for i, key := range list {
			out[i] = key
		}
		return out
	}
	return nil
}

func writeZip(ctx context.Context, entries []any, store *files.Store) ([]byte, error) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	names := make(map[string]struct{}, len(entries))
	now, total := time.Now().UTC(), int64(0)
	for i, entry := range entries {
		name, content, err := loadEntry(ctx, entry, store)
		if err != nil {
			return nil, fmt.Errorf("entries[%d]: %w", i, err)
		}
		if _, taken := names[name]; taken {
			return nil, fmt.Errorf("entries[%d]: %s: %w", i, name, ErrSameName)
		}
		names[name] = struct{}{}
		if total += int64(len(content)); total > store.MaxSize() {
			return nil, fmt.Errorf("%w: the files add up to more than %d bytes", files.ErrTooLarge, store.MaxSize())
		}
		f, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now})
		if err != nil {
			return nil, fmt.Errorf("add %s: %w", name, err)
		}
		if _, err := f.Write(content); err != nil {
			return nil, fmt.Errorf("add %s: %w", name, err)
		}
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("finish the ZIP: %w", err)
	}
	return buf.Bytes(), nil
}

// loadEntry returns the name in the ZIP and the content of one item of entries.
func loadEntry(ctx context.Context, entry any, store *files.Store) (name string, content []byte, err error) {
	var fields map[string]any
	switch e := entry.(type) {
	case string:
		fields = map[string]any{fieldFile: e}
	case map[string]any:
		fields = e
	default:
		return "", nil, ErrBadEntry
	}
	source, value, err := contentOf(fields)
	if err != nil {
		return "", nil, err
	}
	if name, err = entryName(fields["name"], source, value); err != nil {
		return "", nil, err
	}
	// An empty file is valid, but Load reads an empty value as one that is not set.
	if value == "" && source != fieldFile {
		return name, nil, nil
	}
	content, err = store.Load(ctx, func(string) string { return value }, sourceFor(source))
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	return name, content, nil
}

// contentOf returns the one content field that is set, and its value.
func contentOf(fields map[string]any) (source, value string, err error) {
	for _, field := range []string{fieldFile, fieldText, fieldBase64} {
		v := fields[field]
		if v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok || source != "" {
			return "", "", ErrBadEntry
		}
		source, value = field, s
	}
	if source == "" {
		return "", "", ErrBadEntry
	}
	return source, value, nil
}

func sourceFor(field string) files.Source {
	switch field {
	case fieldFile:
		return files.Source{Key: field}
	case fieldText:
		return files.Source{Text: field}
	}
	return files.Source{Base64: field}
}

// entryName checks the name. A file key without a name keeps its last part.
func entryName(name any, source, value string) (string, error) {
	if name == nil && source == fieldFile {
		name = path.Base(value)
	}
	text, _ := name.(string)
	// The rules of a file key are the ones that keep an entry inside the folder it is unzipped in.
	cleaned, err := files.CleanKey(text)
	if err != nil {
		return "", fmt.Errorf("%q: %w", text, ErrBadName)
	}
	return cleaned, nil
}
