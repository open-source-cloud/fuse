package fiscal

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/net/html/charset"
)

const (
	maxDepth    = 64
	maxElements = 500_000
)

var (
	// ErrNotXML is returned when the file is not well-formed XML.
	ErrNotXML = errors.New("the file is not valid XML")
	// ErrDoctype is returned for a file with a DOCTYPE. Fiscal notes never have one, and it is how
	// entity attacks get in.
	ErrDoctype = errors.New("XML with a DOCTYPE is not accepted")
	// ErrTooComplex is returned when the XML is nested too deep or has too many elements.
	ErrTooComplex = errors.New("the XML is too deep or has too many elements")
)

// element is one XML element. Names have no namespace, because cities use different ones for the
// same layout.
type element struct {
	name     string
	attrs    []xml.Attr
	text     string
	children []*element
	// read is the text so far. A comment can cut it into many pieces.
	read []byte
}

func parseXML(data []byte) (*element, error) {
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	dec.CharsetReader = charset.NewReaderLabel
	document := &element{}
	stack := []*element{document}
	count := 0
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotXML, err)
		}
		current := stack[len(stack)-1]
		switch t := token.(type) {
		case xml.Directive:
			return nil, ErrDoctype
		case xml.StartElement:
			if count++; count > maxElements || len(stack) > maxDepth {
				return nil, ErrTooComplex
			}
			child := &element{name: t.Name.Local, attrs: t.Copy().Attr}
			current.children = append(current.children, child)
			stack = append(stack, child)
		case xml.EndElement:
			current.text, current.read = strings.TrimSpace(string(current.read)), nil
			stack = stack[:len(stack)-1]
		case xml.CharData:
			// Text around child elements is only indentation.
			if len(current.children) == 0 {
				current.read = append(current.read, t...)
			}
		}
	}
	if len(document.children) != 1 {
		return nil, ErrNotXML
	}
	return document.children[0], nil
}

// all returns the elements at a path such as "det/prod". "*" matches any name.
func (e *element) all(path string) []*element {
	if e == nil {
		return nil
	}
	if path == "" {
		return []*element{e}
	}
	name, rest, _ := strings.Cut(path, "/")
	var found []*element
	for _, child := range e.children {
		if name == "*" || child.name == name {
			found = append(found, child.all(rest)...)
		}
	}
	return found
}

func (e *element) first(path string) *element {
	if found := e.all(path); len(found) > 0 {
		return found[0]
	}
	return nil
}

// value returns the first text found at one of the paths. A last segment such as "@Id" reads an
// attribute.
func (e *element) value(paths ...string) string {
	for _, path := range paths {
		path, attr, isAttr := strings.Cut(path, "@")
		for _, found := range e.all(strings.TrimSuffix(path, "/")) {
			text := found.text
			if isAttr {
				text = found.attr(attr)
			}
			if text != "" {
				return text
			}
		}
	}
	return ""
}

func (e *element) attr(name string) string {
	for _, a := range e.attrs {
		if a.Name.Local == name {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

// descendants returns the outermost elements with the given name, e included.
func (e *element) descendants(name string) []*element {
	if e.name == name {
		return []*element{e}
	}
	var found []*element
	for _, child := range e.children {
		found = append(found, child.descendants(name)...)
	}
	return found
}
