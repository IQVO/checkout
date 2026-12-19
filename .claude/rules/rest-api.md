---
paths:
  - "internal/adapters/inbound/http/**"
  - "apis/openapi*.yaml"
  - "apis/openapi/**"
---

# REST API (inbound adapter)

Every route -> use case mapping, kept in sync with `apis/openapi.yaml` (routes live
in `internal/adapters/inbound/http/server.go`). This file is documentation for an
agent, not generated: keep it manually accurate.

- `POST /checkout-sessions` -> `OpenSession` (201; 409 `cart-not-checkout-ready`; 422 `offer-not-quotable`; 502 `upstream-contract-violation`; 503 `<sibling>-unavailable`)
- `GET /checkout-sessions/{sessionId}` -> `GetSession` (the polling endpoint while PLACING)
- `POST /checkout-sessions/{sessionId}/confirmations` -> `ConfirmSession` (200 definitive; 202 while AUTHORIZING or PLACING; 409 `session-closed`, `authorization-mismatch`, `placement-in-doubt`, `void-pending`; 422 `price-quote-expired`; 502 `upstream-invalid-answer`, RETRYABLE (never stored), the session is FAILED so a same-key retry answers 409 `session-closed`, ADR 0013)
- `GET /healthz` (liveness) and `GET /readyz` (drain gate + Postgres ping + Kafka metadata)

## Conventions

- Error shape: RFC 9457 `application/problem+json`, `type` = `/problems/<slug>`
  (catalogue in `errors.go`); every POST needs an `Idempotency-Key` (missing = 400
  `idempotency-key-required`, same key with another body = 409
  `idempotency-key-reused`, replay marked `Idempotency-Replayed: true`); a 2xx and a
  FINAL or OUTCOME refusal are stored, a RETRYABLE refusal and a 5xx are not (the key is
  released, a retry runs again; ADR 0013's 502 `upstream-invalid-answer` is RETRYABLE too, and a
  same-key retry meets the FAILED session and answers the FINAL 409 `session-closed`); every problem type declares its replay class on its
  catalogue entry in `errors.go` and a new one without a class fails
  `TestEveryProblemTypeDeclaresAReplayClass` (ADR 0011); a NUL in the
  path, query or body is a 400 before any key is recorded.
- Auth: none. Fleet-wide auth was deliberately reverted 2026-09-11; do not add
  bearer/JWT/API-key middleware (`TestNoAuthMiddlewareReintroduced`).
