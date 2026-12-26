package apikit

import (
	"bytes"
	"mime"
	"mime/multipart"
	"net/textproto"
	"path"
)

const defaultContentType = "application/octet-stream"

// Form is a multipart body
type Form struct {
	Fields map[string]string
	// Field is the name of the file part. Empty means no file.
	Field, Name, ContentType string
	Data                     []byte
}

// Encode returns the body and its content type.
func (f Form) Encode() ([]byte, string, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for name, value := range f.Fields {
		if value == "" {
			continue
		}
		if err := w.WriteField(name, value); err != nil {
			return nil, "", err
		}
	}
	if f.Field != "" {
		contentType := f.ContentType
		if contentType == "" {
			contentType = mime.TypeByExtension(path.Ext(f.Name))
		}
		if contentType == "" {
			contentType = defaultContentType
		}
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", multipart.FileContentDisposition(f.Field, f.Name))
		header.Set("Content-Type", contentType)
		part, err := w.CreatePart(header)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(f.Data); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), w.FormDataContentType(), nil
}
