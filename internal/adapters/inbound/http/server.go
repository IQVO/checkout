// Package http is the REST inbound adapter: every route of apis/openapi.yaml on
// a chi router, RFC 9457 problem documents for every error and the liveness and
// readiness endpoints. It has no auth middleware (fleet decision 2026-09-11;
// internal/architecture's TestNoAuthMiddlewareReintroduced).
package http

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/IQVO/checkout/internal/adapters/httpobs"
	"github.com/IQVO/checkout/internal/application/ports"
	"github.com/IQVO/checkout/internal/application/usecases"
)

// Server holds the use cases the handlers call.
type Server struct {
	OpenSession    usecases.OpenSession
	ConfirmSession usecases.ConfirmSession
	GetSession     usecases.GetSession

	// IdempotencyStore and Clock back the Idempotency-Key middleware of the
	// POST routes.
	IdempotencyStore ports.IdempotencyStore
	Clock            ports.Clock
	// Readiness backs GET /readyz; nil means always ready (unit tests).
	Readiness *Readiness
}

// DefaultServiceName names the server spans and the HTTP metrics when the
// composition root passes no service name.
const DefaultServiceName = "checkout"

// NewRouter builds the chi router for every endpoint of apis/openapi.yaml. A nil
// logger defaults to slog.Default(); an empty serviceName to DefaultServiceName.
//
// The observability chain is httpobs.UseObservability (ADR 0014); probes are
// kept out of spans, metrics and request logs. telemetry.Setup must have run
// before this call: otelchimetric binds the global MeterProvider when it is
// constructed.
func NewRouter(s *Server, logger *slog.Logger, serviceName string) http.Handler {
	if serviceName == "" {
		serviceName = DefaultServiceName
	}
	r := chi.NewRouter()
	httpobs.UseObservability(r, r, serviceName, logger)
	// A NUL (U+0000) in the path, the query or a body is a uniform client error,
	// never a Postgres 22021 -> 500; it runs before the Idempotency-Key
	// middleware so a rejected request never records its key.
	r.Use(rejectNUL)

	r.Get("/healthz", handleHealthz)
	r.Get("/readyz", s.handleReadyz)

	// One middleware for every POST: the Idempotency-Key is global to the
	// service, so the routes share its key locks.
	idem := RequireIdempotencyKey(s.IdempotencyStore, s.Clock)
	r.With(idem).Post("/checkout-sessions", s.handleOpen)
	r.Get("/checkout-sessions/{sessionId}", s.handleGet)
	r.With(idem).Post("/checkout-sessions/{sessionId}/confirmations", s.handleConfirm)
	return r
}
