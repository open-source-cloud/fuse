package document

import (
	"errors"
	"testing"
)

func FuzzParse_anyMarkdown_givesBlocksOrAnError(f *testing.F) {
	for _, text := range []string{
		"# Title\n\nText with **bold** and `code`.", "| a | b |\n| --- | --- |\n| 1 | 2 |", "- one\n  - two\n    1. three",
		"![logo](logo.png)", "> quote\n\n```go\ncode\n```", "[link](https://example.com)", "| a |\n|",
	} {
		f.Add(text)
	}
	noImage := func(string) ([]byte, error) { return nil, errors.New("no image") }
	f.Fuzz(func(_ *testing.T, text string) {
		_, _ = Parse(text, noImage)
	})
}
