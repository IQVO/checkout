---
id: index
title: Architecture decision records
sidebar_label: ADR index
slug: /
sidebar_position: 0
---

# Architecture decision records

The decisions of `checkout`, in the order they were taken. The ADR bodies are
immutable; a changed decision gets a new ADR that supersedes the old one. The
*Status* column is copied from each ADR's own status line.

| ADR | Title | Status |
| --- | --- | --- |
| [0001](/docs/adr/0001-checkout-bounded-context) | Checkout is a bounded context of the storefront domain | Accepted (bootstrap). Design source: warehouse-docs `storefront/model/model.yaml`, context `checkout`. |
| [0002](/docs/adr/0002-checkout-assumptions) | Aggregate, invariants and assumptions | Accepted (2026-10-25). |
| [0003](/docs/adr/0003-synchronous-contracts-and-the-anti-corruption-layer) | Synchronous contracts and the Anti-Corruption Layer | Accepted (2026-10-25). |
| [0004](/docs/adr/0004-cloudevents-envelope-and-type-catalogue) | CloudEvents envelope and type catalogue | Accepted (2026-10-25). |
| [0005](/docs/adr/0005-mcp-server) | A read-only MCP server | Accepted (2026-10-25). |
| [0006](/docs/adr/0006-fleet-observability-standard) | Adopt the fleet observability standard (logs, metrics, traces) | Accepted (2026-10-26). |
| [0007](/docs/adr/0007-a2a-inbound-adapter) | A2A inbound adapter | Accepted (2026-10-30). |
| [0008](/docs/adr/0008-requoted-dates-in-the-destination-time-zone) | Requoted delivery dates in the destination's time zone | Accepted (2026-10-30). |
| [0009](/docs/adr/0009-adopt-the-fleet-rest-api-guideline) | Adopt the fleet REST API guideline | Accepted (2026-11-01). |
| [0010](/docs/adr/0010-accept-the-consolidated-tier-and-the-capacity-band) | Accept delivery-promise's CONSOLIDATED tier and carry the capacity band | Accepted (2026-11-18). Additive; pricing does not yet name the tier (open decision). |
| [0011](/docs/adr/0011-every-problem-type-has-a-replay-class) | Every problem type has a replay class; a retryable refusal is not stored | Accepted (2026-11-19). Supersedes one sentence of ADR 0009 item 2. |
| [0012](/docs/adr/0012-agent-authority-levels) | Agent authority levels on every MCP tool and A2A skill (AS-1) | Accepted (2026-12-06). Both surfaces L1; no L2/L3. |
| [0013](/docs/adr/0013-a-malformed-final-requote-fails-the-placement) | A malformed final requote fails the placement; a policy sweep never stops on one session | Accepted (2026-12-19). Amends ADR 0011 (one FINAL 5xx). |
| [0014](/docs/adr/0014-fleet-observability-standard-v2) | Fleet observability standard v2 | Accepted (2026-12-25). Extends ADR 0006. |
