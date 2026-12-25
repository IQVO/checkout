package kafka_test

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/IQVO/checkout/internal/adapters/outbound/kafka"
	"github.com/IQVO/checkout/internal/application/outbox"
)

// Every published message gets a producer span under the trace context stored
// with its row, records the write error, and keeps its headers verbatim.
func TestSinkStartsOneProducerSpanPerMessage(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	previous, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(previous); otel.SetTextMapPropagator(prop) })

	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	w := &fakeWriter{err: errors.New("broker down")}
	err := kafka.Sink{W: w}.Send(context.Background(),
		outbox.Message{Topic: "t1", Headers: []outbox.Header{{Key: "traceparent", Value: parent}}},
		outbox.Message{Topic: "t2"})
	if err == nil {
		t.Fatal("want the write error")
	}

	spans := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range rec.Ended() {
		spans[s.Name()] = s
	}
	if len(rec.Ended()) != 2 {
		t.Fatalf("spans = %d, want 2", len(rec.Ended()))
	}
	for _, name := range []string{"kafka.publish t1", "kafka.publish t2"} {
		s, ok := spans[name]
		if !ok || s.SpanKind() != trace.SpanKindProducer || s.Status().Code != codes.Error || len(s.Events()) == 0 {
			t.Fatalf("span %q = %+v, want a failed producer span", name, s)
		}
	}
	if got := spans["kafka.publish t1"].Parent().SpanID().String(); got != "00f067aa0ba902b7" {
		t.Errorf("parent = %s, want the stored context", got)
	}
	if spans["kafka.publish t2"].Parent().IsValid() {
		t.Error("a row without trace context must yield a root span")
	}
	if len(w.got[0].Headers) != 1 || string(w.got[0].Headers[0].Value) != parent {
		t.Errorf("headers = %+v, want them verbatim", w.got[0].Headers)
	}
}
