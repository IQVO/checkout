# ADR 0012: Agent authority levels on every MCP tool and A2A skill (AS-1)

## Status

Accepted (2026-12-06). Adopts Agentic Standard v2 AS-1 (warehouse-docs
`docs/architecture/agentic-standard.md` and `agentic-coordination.md`). Builds on
[ADR 0005](/docs/adr/0005-mcp-server) (read-only MCP server) and
[ADR 0007](/docs/adr/0007-a2a-inbound-adapter) (read-only A2A agent); changes neither surface.

## Context

The fleet capability graph (warehouse-docs `docs/architecture/agent-capability-graph.json`) listed checkout's A2A
skill `checkout_session_status` as `unclassified`, and checkout's one MCP tool carried no level either (the
catalogue also failed to read this repo's registry golden). AS-1 requires every agent-reachable operation to
declare exactly one authority level so a calling agent, a reviewer and the catalogue all know what invoking it
can do:

- **L1** reads facts and changes nothing.
- **L2** is a read-only recommendation or proposal (`readOnlyHint` true, raises no event).
- **L3** changes state; the caller is accountable and supplies an idempotency key.
- **L4** is an autonomous write with no human gate; no ADR of this repo grants it.

Checkout sits in the storefront domain, where a commerce agent never completes a purchase: opening and confirming
a checkout session move a shopper's money and stay on REST (ADR 0005, ADR 0007). Both agent surfaces are
read-only by construction (`cmd/mcp` and `cmd/a2a` are wired from the read repository only).

## Decision

Every MCP tool declares its level in `tools/list` `_meta` under `com.warehouse/authority`
(`internal/adapters/inbound/mcp/authority.go`: `authorityMetaKey`, `authorityL1`, `authorityMeta`), and every A2A
skill carries one `authority:L<n>` tag on the Agent Card. The level is a declaration for callers and reviewers, not
access control: both surfaces stay unauthenticated like REST (fleet-wide revert 2026-09-11).

| Surface | Name | Level | Handler | Why |
| --- | --- | --- | --- | --- |
| MCP | `get_checkout_session` | L1 | `Deps.getCheckoutSession` -> `GetSession.Execute` | Reads one session (mirrors `GET /checkout-sessions/{sessionId}`); `readOnlyHint: true`, `idempotentHint: true`; returns stored facts, recommends nothing, raises no event. |
| A2A | `checkout_session_status` | L1 | `Deps.checkoutSessionStatus` -> `GetSession.Execute` | The goal-shaped form of the same read; tagged `read`; persists nothing, recommends nothing. |

There is no L2 operation (neither surface proposes or ranks anything) and no L3 operation (no write is reachable
over MCP or A2A, and this ADR does not add one). No `readOnlyHint` needed fixing: the one tool already declared
`readOnlyHint: true`. Only `authorityL1` is declared as a constant; the repo's unused checker fails on dead ones,
so a future L2/L3 tool adds its constant with the ADR that introduces it.

## Consequences

- `TestEveryAgentToolDeclaresAuthority` (MCP half: lists every tool over the real in-memory session; A2A half: walks
  the Agent Card) fails the build when a tool or skill has no level, more than one, an unknown one, an L1/L2 level
  on a write (`readOnlyHint` false or tagged `write`), or an L3/L4 level on a read. The expected level of each
  name is pinned, so an unexpected new tool or skill fails until it is classified here.
- `internal/adapters/inbound/mcp/testdata/tool_registry.golden.json` (this repo's golden is the JSON `tools/list`
  snapshot) carries `_meta.com.warehouse/authority` on every tool, so a level change is a reviewed golden diff.
- Adding a write to either surface would need a new ADR superseding ADR 0005/0007, an L3 level and an idempotency
  key; a purchase-completing operation stays out of scope for any agent.
