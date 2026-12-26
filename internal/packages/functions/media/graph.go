package media

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// graph builds the inputs and the filters of one ffmpeg command.
type graph struct {
	args    []string
	filters []string
	inputs  int
}

// input adds a file, with the options that go before it, and returns its number. One thread reads
// each file, because every thread of a decoder keeps frames in memory.
func (g *graph) input(name string, options ...string) int {
	g.args = slices.Concat(g.args, readArgs(), options, []string{"-threads", "1", "-i", name})
	g.inputs++
	return g.inputs - 1
}

func (g *graph) filter(format string, args ...any) {
	g.filters = append(g.filters, fmt.Sprintf(format, args...))
}

// command returns the arguments that write the stream called out to a file.
func (g *graph) command(out, name string, options ...string) []string {
	return slices.Concat(g.args, []string{"-filter_complex", strings.Join(g.filters, ";"), "-map", "[" + out + "]"}, options, []string{name})
}

// sec writes a time for ffmpeg.
func sec(n float64) string { return strconv.FormatFloat(n, 'f', 6, 64) }
