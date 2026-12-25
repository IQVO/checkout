package mcp_test

import (
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Every tool call gets one span, and a failed call records its error on it.
func TestToolCallsAreTracedAndFailuresRecorded(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	session := seeded(t)
	call(t, session, "sess-1")
	call(t, session, "ghost")

	spans := rec.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans = %d, want 2", len(spans))
	}
	for i, failed := range []bool{false, true} {
		s := spans[i]
		if s.Name() != "mcp.tool get_checkout_session" || (s.Status().Code == codes.Error) != failed || (len(s.Events()) > 0) != failed {
			t.Errorf("span %d = %q status %v events %v, want failed=%v", i, s.Name(), s.Status(), s.Events(), failed)
		}
	}
}
