package openapi

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

// The document is untrusted and a small one can reference the same large schema from every
// operation, so every step of a conversion is paid from one budget instead of capping each
// shape of amplification on its own.
const (
	// maxWork bounds the steps of one conversion: each resolve hop, schema key or property
	// visited, parameter, security alternative, content type, server variable and input.
	maxWork = 2_000_000
	// maxOutputBytes bounds the generated package (ids, paths, URLs, names, descriptions,
	// defaults and skip reasons), roughly as it would be serialized.
	maxOutputBytes = 8 << 20

	maxDescriptionBytes = 1024
	maxEnumValues       = 20
	maxEnumValueBytes   = 64
	maxDefaultBytes     = 256
	maxRefBytes         = 1024
	maxRefSegments      = 32
	maxURLBytes         = 2048
	maxReasonNameBytes  = 64

	ctxCheckEvery = 1024
)

var (
	errWorkBudget   = fmt.Errorf("%w: document is too large or complex to import (more than %d conversion steps)", ErrInvalidDocument, maxWork)
	errOutputBudget = fmt.Errorf("%w: the generated package would be larger than %d MB", ErrInvalidDocument, maxOutputBytes>>20)
	errURLTooLong   = fmt.Errorf("%w: a server URL is longer than %d bytes", ErrInvalidDocument, maxURLBytes)
)

// budget meters a conversion. The first failure (budget or ctx) sticks in err, and every loop
// stops once it is set.
type budget struct {
	ctx         context.Context
	work        int
	output      int
	sinceCtxChk int
	err         error
}

// charge pays n work steps and reports whether the conversion may go on.
func (b *budget) charge(n int) bool {
	if b.err != nil {
		return false
	}
	b.work += n
	if b.work > maxWork {
		b.err = errWorkBudget
		return false
	}
	if b.sinceCtxChk += n; b.sinceCtxChk >= ctxCheckEvery {
		b.sinceCtxChk = 0
		return b.checkCtx()
	}
	return true
}

func (b *budget) checkCtx() bool {
	if b.err != nil {
		return false
	}
	if err := b.ctx.Err(); err != nil {
		b.err = err
		return false
	}
	return true
}

// emit pays n bytes of generated package and reports whether the conversion may go on.
func (b *budget) emit(n int) bool {
	if b.err != nil {
		return false
	}
	b.output += n
	if b.output > maxOutputBytes {
		b.err = errOutputBudget
		return false
	}
	return true
}

func (b *budget) fail(err error) {
	if b.err == nil {
		b.err = err
	}
}

// clip cuts s to at most n bytes on a rune boundary, marking the cut with "...".
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len("...")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

// describe builds an input description from the description and a short list of enum values.
func describe(description string, schema map[string]any) string {
	desc := strings.TrimSpace(clip(description, maxDescriptionBytes))
	if desc == "" {
		desc = strings.TrimSpace(clip(asString(schema["description"]), maxDescriptionBytes))
	}
	if enum := asSlice(schema["enum"]); len(enum) > 0 {
		shown := enum[:min(len(enum), maxEnumValues)]
		values := make([]string, 0, len(shown)+1)
		for _, v := range shown {
			values = append(values, clip(scalarString(v), maxEnumValueBytes))
		}
		if len(enum) > len(shown) {
			values = append(values, "...")
		}
		desc = strings.TrimSpace(desc + " One of: " + strings.Join(values, ", ") + ".")
	}
	return clip(desc, maxDescriptionBytes)
}

func scalarString(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case bool, int, int64, uint64, float64, nil:
		return fmt.Sprint(val)
	}
	return "..."
}

// scalarDefault keeps a default only when it is a scalar small enough to show in an editor.
func scalarDefault(v any) any {
	switch val := v.(type) {
	case string:
		if len(val) > maxDefaultBytes {
			return nil
		}
		return val
	case bool, int, int64, uint64, float64:
		return val
	}
	return nil
}

// defaultBytes is roughly how many bytes a default adds to the serialized package.
func defaultBytes(v any) int {
	if s, ok := v.(string); ok {
		return len(s) + 2
	}
	if v == nil {
		return 0
	}
	return 24
}
