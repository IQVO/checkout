package a2a

import (
	"fmt"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// A failed skill records its error on the span, and a skill id the agent does
// not advertise never reaches the span name, attributes or error.
func TestSkillSpanRecordsErrorsWithBoundedName(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	newWire(t, seededSessions(t)).skill(t, "caller_chosen_id", nil)

	for _, s := range rec.Ended() {
		if !strings.HasPrefix(s.Name(), "a2a.skill ") {
			continue
		}
		dump := fmt.Sprint(s.Name(), s.Attributes(), s.Events(), s.Status())
		if s.Name() != "a2a.skill unknown" || strings.Contains(dump, "caller_chosen_id") {
			t.Errorf("span leaks the caller's skill id: %s", dump)
		}
		if len(s.Events()) != 1 || s.Events()[0].Name != "exception" {
			t.Errorf("events = %v, want the recorded error", s.Events())
		}
		return
	}
	t.Fatal("no a2a.skill span recorded")
}
