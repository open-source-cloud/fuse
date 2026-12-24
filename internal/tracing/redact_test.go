package tracing

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const private = "maria@example.com owes 1200"

func exportOne(t *testing.T, tracerName, description string) tracetest.SpanStub {
	t.Helper()
	memory := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(redactingExporter{next: memory}))

	_, span := tp.Tracer(tracerName).Start(context.Background(), "span")
	span.SetAttributes(
		attribute.String("workflow.id", "w1"),
		attribute.String("gen_ai.request.model", "some/model"),
		attribute.Int("gen_ai.usage.input_tokens", 12),
		attribute.String("gen_ai.input.messages", private),
		attribute.String("gen_ai.tool.call.arguments", private),
		attribute.String("gen_ai.usage", private),
		attribute.String("workflow", private),
	)
	span.RecordError(errors.New(private))
	span.SetStatus(codes.Error, description)
	span.End()

	spans := memory.GetSpans()
	require.Len(t, spans, 1)
	return spans[0]
}

func TestRedactingExporter_keepsOnlyFieldsOnTheList(t *testing.T) {
	span := exportOne(t, instrumentationName, "workflow cancelled")

	assert.ElementsMatch(t, []attribute.KeyValue{
		attribute.String("workflow.id", "w1"),
		attribute.String("gen_ai.request.model", "some/model"),
		attribute.Int("gen_ai.usage.input_tokens", 12),
	}, span.Attributes)
	require.Len(t, span.Events, 1)
	assert.Equal(t, []attribute.KeyValue{attribute.String("exception.type", "*errors.errorString")}, span.Events[0].Attributes)
	assert.Equal(t, sdktrace.Status{Code: codes.Error, Description: "workflow cancelled"}, span.Status)
}

func TestRedactingExporter_dropsTheErrorTextOfOtherLibraries(t *testing.T) {
	span := exportOne(t, "gcp.vertex.agent", private)

	assert.Equal(t, sdktrace.Status{Code: codes.Error}, span.Status)
}
