package fiscal

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	maxOutlineLines = 400
	maxShapeLength  = 40
)

// ErrSeveralNotes is returned when a file in an unknown layout repeats the element of a field.
var ErrSeveralNotes = errors.New("the file repeats this element, so it may have several notes. Split it first")

// locatedField is a field that can be read from a layout the package does not know.
type locatedField struct {
	rule
	required    bool
	description string
}

var locatedFields = []locatedField{
	{rule: rule{name: "number", kind: text}, required: true, description: "Number of the note itself, not of the RPS"},
	{rule: rule{name: "verificationCode", kind: text}, description: "Code that verifies the note on the city's site"},
	{rule: rule{name: "issuedAt", kind: date}, required: true, description: "Date the note was issued"},
	{rule: rule{name: "issuer.taxId", kind: taxID}, required: true, description: "CNPJ or CPF of who provides the service (prestador)"},
	{rule: rule{name: "issuer.name", kind: text}, description: "Name of who provides the service"},
	{rule: rule{name: "recipient.taxId", kind: taxID}, description: "CNPJ or CPF of who takes the service (tomador)"},
	{rule: rule{name: "recipient.name", kind: text}, description: "Name of who takes the service"},
	{rule: rule{name: "service.description", kind: text}, description: "Description of the service"},
	{rule: rule{name: "totals.total", kind: decimal}, required: true, description: "Total amount of the services, before taxes withheld"},
	{rule: rule{name: "totals.net", kind: decimal}, description: "Net amount, after taxes withheld"},
	{rule: rule{name: "taxes.iss.base", kind: decimal}, description: "Base of the ISS tax"},
	{rule: rule{name: "taxes.iss.rate", kind: decimal}, description: "Rate of the ISS tax"},
	{rule: rule{name: "taxes.iss.amount", kind: decimal}, description: "Amount of the ISS tax"},
}

const locatePrompt = "You find where data is in the XML of a Brazilian fiscal note. You get the path of each element, " +
	"with the shape of its value: 9 stands for any digit and a for any letter. For each field answer with one path " +
	"copied exactly from the list. Leave a field out when no path clearly holds it."

// locateRequest asks a model where each field is. It gets the names of the elements and the shape of
// their values, never the values, so no taxpayer data leaves the engine.
func locateRequest(root *element) ai.StructuredRequest {
	fields := make([]workflow.ParameterSchema, len(locatedFields))
	for i, f := range locatedFields {
		fields[i] = workflow.ParameterSchema{Name: f.name, Type: "string", Required: f.required, Description: "Path of: " + f.description}
	}
	return ai.StructuredRequest{
		Function: PackageID + "/" + ReadAnyXMLFunctionID,
		System:   locatePrompt,
		Prompt:   "Paths:\n" + strings.Join(outline(root), "\n"),
		Fields:   fields,
		Check: func(answer map[string]any) error {
			_, _, err := readWithPaths(root, pathsOf(answer))
			return err
		},
	}
}

// outline lists the distinct paths that hold a value, each with the shape of its first value.
func outline(root *element) []string {
	var lines []string
	seen := map[string]bool{}
	add := func(path, value string) {
		if value != "" && !seen[path] && len(lines) < maxOutlineLines {
			seen[path] = true
			lines = append(lines, path+" = "+shape(value))
		}
	}
	var walk func(e *element, path string)
	walk = func(e *element, path string) {
		if e.name == "Signature" {
			return
		}
		for _, a := range e.attrs {
			if a.Name.Space != "xmlns" && a.Name.Local != "xmlns" {
				add(join(path, "@"+a.Name.Local), a.Value)
			}
		}
		add(path, e.text)
		for _, child := range e.children {
			walk(child, join(path, child.name))
		}
	}
	walk(root, "")
	return lines
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "/" + name
}

func shape(value string) string {
	masked := []rune(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsDigit(r):
			return '9'
		case unicode.IsLetter(r):
			return 'a'
		case unicode.IsSpace(r):
			return ' '
		default:
			return r
		}
	}, value))
	if len(masked) > maxShapeLength {
		return string(masked[:maxShapeLength]) + "..."
	}
	return string(masked)
}

// readWithPaths reads one note using the given paths. A value that does not fit its field is an error,
// not a warning, because the path is then probably wrong.
func readWithPaths(root *element, paths map[string]string) (string, []any, error) {
	for name := range paths {
		if !slices.ContainsFunc(locatedFields, func(f locatedField) bool { return f.name == name }) {
			return "", nil, fmt.Errorf("unknown field %q in paths", name)
		}
	}
	n := newNote("other")
	n.fields["status"] = statusUnknown
	for _, f := range locatedFields {
		path := strings.Trim(paths[f.name], "/ ")
		if path == "" {
			if f.required {
				return "", nil, fmt.Errorf("no path for %q", f.name)
			}
			continue
		}
		if err := n.locate(root, f, path); err != nil {
			return "", nil, fmt.Errorf("%s at %q: %w", f.name, path, err)
		}
	}
	return layoutUnknown, []any{n.done()}, nil
}

func (n *note) locate(root *element, f locatedField, path string) error {
	elementPath, _, _ := strings.Cut(path, "@")
	found := root.all(strings.TrimSuffix(elementPath, "/"))
	if strings.Contains(path, "*") || len(found) == 0 {
		return errors.New("no such element")
	}
	if len(found) > 1 && f.required {
		return ErrSeveralNotes
	}
	raw := root.value(path)
	if raw == "" {
		if f.required {
			return errors.New("is empty")
		}
		return nil
	}
	if f.kind == decimal && ambiguous.MatchString(raw) {
		return fmt.Errorf("%w: it can be read in two ways", errNotDecimal)
	}
	value, err := f.kind.convert(raw)
	if err != nil {
		return err
	}
	set(n.fields, f.name, value)
	return nil
}
