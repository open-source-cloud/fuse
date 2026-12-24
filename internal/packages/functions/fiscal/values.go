package fiscal

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"
)

// kind says how the text of a field is checked and written.
type kind int

const (
	text kind = iota
	decimal
	date
	taxID
)

var (
	plainDecimal   = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	groupedDecimal = regexp.MustCompile(`^-?(\d+|\d{1,3}(\.\d{3})+),\d+$`)
	ambiguous      = regexp.MustCompile(`^-?\d{1,3}\.\d{3}$`)
	taxIDMarks     = strings.NewReplacer(".", "", "/", "", "-", "", " ", "")
	cnpjFormat     = regexp.MustCompile(`^[A-Z0-9]{12}\d{2}$`)
	cpfFormat      = regexp.MustCompile(`^\d{11}$`)
	accessKey      = regexp.MustCompile(`^[A-Z0-9]{43}\d$`)

	dateLayouts = []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", time.DateOnly, "02/01/2006 15:04:05", "02/01/2006 15:04", "02/01/2006"}
)

var (
	errNotDecimal = errors.New("is not an amount")
	errNotDate    = errors.New("is not a date")
	errNotTaxID   = errors.New("is not a valid CNPJ or CPF")
)

// convert returns the value of a field in the form the output uses.
func (k kind) convert(raw string) (string, error) {
	switch k {
	case decimal:
		return toDecimal(raw)
	case date:
		return toDate(raw)
	case taxID:
		return toTaxID(raw)
	default:
		return raw, nil
	}
}

// toDecimal accepts "1234.50" and "1.234,50".
func toDecimal(raw string) (string, error) {
	raw = strings.TrimSpace(strings.TrimPrefix(raw, "R$"))
	if groupedDecimal.MatchString(raw) {
		return strings.Replace(strings.ReplaceAll(raw, ".", ""), ",", ".", 1), nil
	}
	if !plainDecimal.MatchString(raw) {
		return "", errNotDecimal
	}
	return raw, nil
}

// toDate keeps a time of day and an offset when the file has them.
func toDate(raw string) (string, error) {
	for _, layout := range dateLayouts {
		t, err := time.Parse(layout, raw)
		switch {
		case err != nil:
			continue
		case layout == time.RFC3339:
			return raw, nil
		case strings.Contains(layout, "15"):
			return t.Format("2006-01-02T15:04:05"), nil
		default:
			return t.Format(time.DateOnly), nil
		}
	}
	return "", errNotDate
}

func toTaxID(raw string) (string, error) {
	id := strings.ToUpper(taxIDMarks.Replace(raw))
	if !validCNPJ(id) && !validCPF(id) {
		return "", errNotTaxID
	}
	return id, nil
}

// checkDigit is the modulo 11 digit of CNPJ, CPF and access keys. A letter, which CNPJ may have
// since July 2026, counts as its ASCII code minus 48. Weights go from 2 to maxWeight and start again.
func checkDigit(s string, maxWeight int) byte {
	sum, weight := 0, 2
	for i := len(s) - 1; i >= 0; i-- {
		sum += int(s[i]-'0') * weight
		if weight++; weight > maxWeight {
			weight = 2
		}
	}
	if digit := 11 - sum%11; digit < 10 {
		return byte('0' + digit)
	}
	return '0'
}

func hasCheckDigits(s string, digits, maxWeight int) bool {
	for i := len(s) - digits; i < len(s); i++ {
		if checkDigit(s[:i], maxWeight) != s[i] {
			return false
		}
	}
	return strings.Trim(s, s[:1]) != ""
}

func validCNPJ(s string) bool { return cnpjFormat.MatchString(s) && hasCheckDigits(s, 2, 9) }
func validCPF(s string) bool  { return cpfFormat.MatchString(s) && hasCheckDigits(s, 2, 11) }
func validKey(s string) bool  { return accessKey.MatchString(s) && hasCheckDigits(s, 1, 9) }

// sum adds decimal texts exactly.
func sum(values []string) *big.Rat {
	total := new(big.Rat)
	for _, v := range values {
		if n, ok := new(big.Rat).SetString(v); ok {
			total.Add(total, n)
		}
	}
	return total
}

// note builds the output of one note.
type note struct {
	fields   map[string]any
	warnings []any
}

func newNote(kind string) *note {
	return &note{fields: map[string]any{"kind": kind, "currency": "BRL"}}
}

func (n *note) warn(field, format string, args ...any) {
	n.warnings = append(n.warnings, map[string]any{"field": field, "message": fmt.Sprintf(format, args...)})
}

func (n *note) done() map[string]any {
	if n.warnings == nil {
		n.warnings = []any{}
	}
	n.fields["warnings"] = n.warnings
	return n.fields
}

// rule says where a field of the output is in the XML. A dot in the name makes an object.
type rule struct {
	name  string
	kind  kind
	paths []string
}

func at(name string, k kind, paths ...string) rule { return rule{name: name, kind: k, paths: paths} }

// read copies the fields the element has into target. A value in the wrong form is left out with a
// warning, except a tax id, which is kept as it is in the file.
func (n *note) read(target map[string]any, from *element, prefix string, rules []rule) {
	for _, r := range rules {
		raw := from.value(r.paths...)
		if raw == "" {
			continue
		}
		value, err := r.kind.convert(raw)
		if err != nil {
			n.warn(prefix+r.name, "%q %s", raw, err)
			if r.kind != taxID {
				continue
			}
			value = raw
		}
		set(target, r.name, value)
	}
}

func set(target map[string]any, name string, value any) {
	for {
		head, rest, nested := strings.Cut(name, ".")
		if !nested {
			target[head] = value
			return
		}
		child, ok := target[head].(map[string]any)
		if !ok {
			child = map[string]any{}
			target[head] = child
		}
		target, name = child, rest
	}
}
