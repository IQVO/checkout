# ADR 0014: Fleet observability standard v2

## Status

Accepted (2026-12-25). Extends ADR 0006.

## Context

ADR 0006 gave the three binaries telemetry setup, correlated JSON logs, a server
span and duration histogram per route, trace headers on the outbox and the
business counters. The fleet's standard v2 (reference: order-management ADR 0059)
asks for more: sibling calls, SQL and publishes were invisible in a trace,
`/readyz` still produced spans and metrics, the MCP tool had no span, and the A2A
span name carried whatever skill id the caller sent.

## Decision

1. **One HTTP chain.** `internal/adapters/httpobs.UseObservability` (RequestID,
   otelchi, request duration and active requests, request log, Recoverer) is used
   by the REST, MCP and A2A routers. `/healthz` and `/readyz` are excluded from
   spans, metrics and logs. It replaces `inbound/requestlog`; the request log
   line is unchanged.
2. **Sibling calls.** `httpx.New` wraps the transport in `otelhttp` on a copy of
   the client, so every gateway is traced and propagates `traceparent`.
3. **Postgres.** Every pool has the `otelpgx` tracer (statement text, no bound
   values) and `otelpgx.RecordStats`.
4. **Kafka.** The relay sink starts one `kafka.publish <topic>` producer span per
   message, parented on the context stored in the row, and records write errors.
   Stored headers reach the broker unchanged (ADR 0006). This context consumes no
   topic.
5. **MCP and A2A.** One span per tool call and per skill, errors recorded. An
   unadvertised skill id is reported as `unknown`, and the A2A span error carries
   the problem title only, never caller text.
6. **Fitness test.** `TestLoggersCarryTraceContextAndPoolsAreTraced` fails an
   unwrapped JSON handler or an untraced pool.

The business counters (`checkout.sessions.confirmed`,
`checkout.policy.step.failures`) and the chart's `otel.*` values already met the
standard; the chart render test now asserts them per component.

## Consequences

- One trace covers the request, its SQL, the sibling calls and the publish.
- Spans carry request URLs with session, cart, offer and authorization ids
  (references, never PII or card data).
- The scheduled policies start no span of their own, so their sibling calls are
  root traces and their SQL is not traced.
