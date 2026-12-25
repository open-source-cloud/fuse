package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

func TestStepPrinter_SaysOnceHowAStepWasUndone(t *testing.T) {
	now, took, reason := time.Now(), "2ms", "the hotel does not answer"
	step := fuse.TraceStep{FunctionNodeID: "book", Status: stepCompleted, StartedAt: now, CompletedAt: &now, Duration: &took}
	tests := map[string]struct {
		undo fuse.StepUndo
		want string
	}{
		"undone":  {fuse.StepUndo{Status: "undone", CompletedAt: &now, Duration: &took}, "undone   book  2ms"},
		"failed":  {fuse.StepUndo{Status: "failed", CompletedAt: &now, Duration: &took, Error: &reason}, "undo     book  failed  2ms\n           the hotel does not answer"},
		"unknown": {fuse.StepUndo{Status: "unknown"}, "undo     book  unknown"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			printer := newStepPrinter(&out)
			trace := &fuse.ExecutionTrace{Steps: []fuse.TraceStep{step}}
			printer.print(trace)
			trace.Steps[0].Undo = &fuse.StepUndo{Status: stepRunning}
			printer.print(trace)
			assert.NotContains(t, out.String(), "undo", "it is still being undone")

			trace.Steps[0].Undo = &tt.undo
			printer.print(trace)
			printer.print(trace)

			assert.Equal(t, 1, strings.Count(out.String(), tt.want), out.String())
		})
	}
}
