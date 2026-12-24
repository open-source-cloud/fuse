package objectstore

import (
	"bytes"
	"errors"
	"net/http"
	"path"
	"strings"
)

// ErrHTMLRefused is returned when a store that does not accept HTML files is given one.
var ErrHTMLRefused = errors.New("this object store does not accept HTML files (OBJECT_STORE_S3_REJECT_HTML)")

// htmlSniffLen is how much of a file is searched for the start of an HTML document.
const htmlSniffLen = 1024

// isHTML reports whether an object is an HTML file, by its name or by how its content starts. JSON
// that carries HTML inside a string is not one.
func isHTML(key string, data []byte) bool {
	ext := strings.ToLower(path.Ext(key))
	switch ext {
	case ".html", ".htm", ".xhtml":
		return true
	}
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	sniffed := strings.HasPrefix(http.DetectContentType(data), "text/html")
	// Markdown may start with HTML tags, and an XHTML page with an XML declaration. Both are HTML
	// only when they hold a whole document.
	if (sniffed && ext == ".md") || bytes.HasPrefix(data, []byte("<?xml")) {
		head := bytes.ToLower(data[:min(len(data), htmlSniffLen)])
		return bytes.Contains(head, []byte("<!doctype html")) || bytes.Contains(head, []byte("<html"))
	}
	return sniffed
}
