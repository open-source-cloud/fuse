package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const multipartFormData = "multipart/form-data"

// upload is a file read from a function input.
type upload struct {
	name        string
	contentType string
	data        []byte
}

// loadUpload reads a file input: a file key, or an object with "file", "content" or
// "contentBase64", and optionally "filename" and "contentType".
func loadUpload(ctx context.Context, store *files.Store, value any) (upload, error) {
	source := map[string]any{}
	switch v := value.(type) {
	case string:
		source["file"] = v
	case map[string]any:
		source = v
	default:
		return upload{}, fmt.Errorf("a file must be a file key or an object with file, content or contentBase64, got %T", value)
	}
	get := func(name string) string {
		s, _ := source[name].(string)
		return s
	}
	data, err := store.Load(ctx, get, files.Source{Key: "file", Text: "content", Base64: "contentBase64"})
	if err != nil {
		return upload{}, err
	}
	u := upload{name: get("filename"), contentType: get("contentType"), data: data}
	if u.name == "" && get("file") != "" {
		u.name = path.Base(get("file"))
	}
	if u.name == "" {
		u.name = "file"
	}
	if u.contentType == "" {
		u.contentType = mime.TypeByExtension(path.Ext(u.name))
	}
	if u.contentType == "" {
		u.contentType = http.DetectContentType(data)
	}
	return u, nil
}

// buildFileBody sends one file as the whole body.
func buildFileBody(ctx context.Context, store *files.Store, spec *workflow.HTTPRequestBody, input *workflow.FunctionInput) (io.Reader, string, error) {
	value := input.Get(spec.Input)
	if value == nil {
		return nil, "", nil
	}
	file, err := loadUpload(ctx, store, value)
	if err != nil {
		return nil, "", fmt.Errorf("input %q: %w", spec.Input, err)
	}
	contentType := spec.ContentType
	if strings.Contains(contentType, "*") {
		contentType = file.contentType // the API accepts a range, such as image/*
	}
	return bytes.NewReader(file.data), contentType, nil
}

// buildMultipartBody writes one part per field. A list becomes one part per item, and an object is
// sent as JSON, as OpenAPI defines.
func buildMultipartBody(ctx context.Context, store *files.Store, spec *workflow.HTTPRequestBody, input *workflow.FunctionInput) (io.Reader, string, error) {
	if len(spec.Fields) == 0 && spec.Input != "" {
		return nil, "", errors.New("a multipart body needs one input per field")
	}
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	parts := 0
	for _, field := range spec.Fields {
		value := input.Get(field.Input)
		if value == nil {
			continue
		}
		items, isList := value.([]any)
		if !isList {
			items = []any{value}
		}
		for _, item := range items {
			if err := writePart(ctx, form, store, field, item); err != nil {
				return nil, "", fmt.Errorf("input %q: %w", field.Input, err)
			}
			parts++
		}
	}
	if parts == 0 {
		return nil, "", nil
	}
	if err := form.Close(); err != nil {
		return nil, "", err
	}
	return &buf, form.FormDataContentType(), nil
}

func writePart(ctx context.Context, form *multipart.Writer, store *files.Store, field workflow.HTTPBodyField, value any) error {
	if field.File {
		file, err := loadUpload(ctx, store, value)
		if err != nil {
			return err
		}
		return writePartData(form, multipart.FileContentDisposition(field.Name, file.name), file.contentType, file.data)
	}
	if object, ok := value.(map[string]any); ok {
		data, err := json.Marshal(revealSecrets(object))
		if err != nil {
			return err
		}
		disposition := mime.FormatMediaType("form-data", map[string]string{"name": field.Name})
		return writePartData(form, disposition, "application/json", data)
	}
	return form.WriteField(field.Name, stringValue(value))
}

func writePartData(form *multipart.Writer, disposition, contentType string, data []byte) error {
	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {disposition},
		"Content-Type":        {contentType},
	})
	if err != nil {
		return err
	}
	_, err = part.Write(data)
	return err
}
