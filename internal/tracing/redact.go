package tracing

import (
	"context"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// safeAttributes are the fields that leave the process whole. Anything else is dropped, because
// other libraries (adk-go) share the tracer and could record prompts, tool arguments or answers.
// A name that ends with a dot allows every field under it.
var safeAttributes = []string{
	"workflow.",
	"node.",
	"error.type",
	"exception.type",
	"gen_ai.operation.name",
	"gen_ai.provider.name",
	"gen_ai.system",
	"gen_ai.request.model",
	"gen_ai.response.model",
	"gen_ai.response.finish_reasons",
	"gen_ai.usage.",
	"gen_ai.tool.name",
	"gen_ai.agent.name",
}

// redactingExporter removes from each span whatever could hold the content of a workflow.
type redactingExporter struct {
	next sdktrace.SpanExporter
}

func (e redactingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	safe := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, span := range spans {
		safe[i] = redactedSpan{ReadOnlySpan: span}
	}
	return e.next.ExportSpans(ctx, safe)
}

func (e redactingExporter) Shutdown(ctx context.Context) error {
	return e.next.Shutdown(ctx)
}

type redactedSpan struct {
	sdktrace.ReadOnlySpan
}

// Attributes returns only the fields on the list.
func (s redactedSpan) Attributes() []attribute.KeyValue {
	return keepSafe(s.ReadOnlySpan.Attributes())
}

// Events keeps the name and the time of each event, and its fields on the list. The message of an
// error is not on it: an error of a node often quotes the data it failed on.
func (s redactedSpan) Events() []sdktrace.Event {
	events := s.ReadOnlySpan.Events()
	safe := make([]sdktrace.Event, len(events))
	for i, event := range events {
		event.Attributes = keepSafe(event.Attributes)
		safe[i] = event
	}
	return safe
}

// Status keeps the description only of spans made here, where it is a fixed text.
func (s redactedSpan) Status() sdktrace.Status {
	status := s.ReadOnlySpan.Status()
	if s.InstrumentationScope().Name != instrumentationName {
		status.Description = ""
	}
	return status
}

func keepSafe(attrs []attribute.KeyValue) []attribute.KeyValue {
	safe := make([]attribute.KeyValue, 0, len(attrs))
	for _, attr := range attrs {
		if isSafe(string(attr.Key)) {
			safe = append(safe, attr)
		}
	}
	return safe
}

func isSafe(key string) bool {
	for _, name := range safeAttributes {
		if key == name || (strings.HasSuffix(name, ".") && strings.HasPrefix(key, name)) {
			return true
		}
	}
	return false
}
