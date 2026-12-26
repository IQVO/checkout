package kafka

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/IQVO/checkout/internal/application/outbox"
)

// tracerName is the OTel instrumentation scope of the producer spans.
const tracerName = "github.com/IQVO/checkout/internal/adapters/outbound/kafka"

// startProducerSpan starts the `kafka.publish <topic>` span of one outbox
// message. Its parent is the remote context stored in the row's headers (the
// request that wrote it); a row without one yields a root span. The headers
// themselves reach the broker verbatim, so a consumer still parents on the
// originating request, not on a later relay pass.
func startProducerSpan(ctx context.Context, m outbox.Message) trace.Span {
	carrier := propagation.MapCarrier{}
	for _, h := range m.Headers {
		carrier[h.Key] = h.Value
	}
	_, span := otel.Tracer(tracerName).Start(
		otel.GetTextMapPropagator().Extract(ctx, carrier),
		"kafka.publish "+m.Topic,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(m.Topic),
			semconv.MessagingOperationName("publish"),
			semconv.MessagingMessageID(m.EventID),
			semconv.CloudEventsEventType(m.EventType),
		),
	)
	return span
}
