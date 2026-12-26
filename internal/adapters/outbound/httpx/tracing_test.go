package httpx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/IQVO/checkout/internal/adapters/outbound/httpx"
)

// A sibling call records a client span and propagates it, and the caller's
// shared *http.Client is left untouched.
func TestNewTracesSiblingCalls(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	previous, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(previous); otel.SetTextMapPropagator(prop) })

	var traceparent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceparent = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	shared := &http.Client{}
	ctx, parent := otel.Tracer("test").Start(context.Background(), "parent")
	if _, err := httpx.New(srv.URL, shared).Do(ctx, http.MethodGet, "/carts/c1", "", nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	parent.End()

	if shared.Transport != nil {
		t.Error("the caller's client was modified")
	}
	var client sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if s.SpanKind() == trace.SpanKindClient {
			client = s
		}
	}
	if client == nil || client.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Fatalf("client span = %v, want a child of the caller's span", client)
	}
	if !strings.Contains(traceparent, client.SpanContext().SpanID().String()) {
		t.Errorf("traceparent = %q, want the client span's id", traceparent)
	}
}
