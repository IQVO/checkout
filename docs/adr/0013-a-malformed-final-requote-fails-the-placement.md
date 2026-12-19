# ADR 0013: A malformed final requote fails the placement; a policy sweep never stops on one session

## Status

Accepted (2026-12-19, owner decision). Closes observation O1 and O2 of `PBT.md`. Adds one row to the replay-class
table of [ADR 0011](/docs/adr/0011-every-problem-type-has-a-replay-class) (a RETRYABLE 502, as that ADR and the fleet
rule require of every 5xx). Builds on
[ADR 0003](/docs/adr/0003-synchronous-contracts-and-the-anti-corruption-layer) (the place-order outcome table) and
decisions H5 (void owed) and H6 (in-doubt resolver) of [ADR 0002](/docs/adr/0002-checkout-assumptions).

## Context

customer-ordering's definitive 409 (`offer-not-quotable`, `promise-capacity-exhausted`, `book-closed`) is mapped by
the Anti-Corruption Layer to a requote carrying the network's re-quoted offers. When such an offer is malformed (no
`expiresAt`, a tier the checkout does not know, no offer id, an unreadable date), `RecordRequoteRequired` refused
it with `ErrValidation` and the saga had no answer for that:

- `ConfirmSession` answered `422 validation-failed`, as if the shopper had sent something wrong; the session stayed
  `PLACING` with no in-doubt record and the authorization held.
- `ResolveInDoubtPlacements` re-sent the stored body, customer-ordering replayed the same answer (same
  Idempotency-Key), and the pass failed the same way every time: no backoff, no 22 h give-up (that path is only for
  an unknown outcome), no void (customer-payments' 24 h backstop was the only exit).
- The policy `sweep` stopped on the first error, so every later due session waited behind the broken one (O1). The
  same rule made an authorization mismatch stop `ResolveStuckAuthorizations` (O2).

## Decision

1. **A malformed final answer is an upstream contract violation, not shopper input.** `RecordRequoteRequired`
   refuses an offer that breaks the network's contract with `ErrContractViolation` (it still matches
   `shared.ErrValidation`) and leaves the session unchanged. `settlePlacement` (`internal/application/usecases/
   settle.go`) classifies that refusal of a definitive requote as a **terminal placement failure**: in the same
   unit of work the session goes `PLACING -> FAILED` through the existing `RecordFailure` with code
   `upstream-invalid-requote`, the void owed (H5) and the existing analytics event `CheckoutFailed`
   (`com.retailnetwork.storefront.checkout.checkoutsession.CheckoutFailed`, CloudEvents 1.0, unchanged type and
   payload: only a new `code` value). Then the alert `upstream-invalid-requote` is raised and the authorization is
   voided through the existing `settleVoid` path (`<sessionId>:void`; a failed void stays owed for
   `RetryOwedVoids`). No new state: `FAILED` already means "the placement ended without an order, the void is
   owed", and a 409 requote means the network placed nothing, so voiding is safe.
2. **The first Confirm answers 502 `upstream-invalid-answer`** (`/problems/upstream-invalid-answer`,
   `application/problem+json`, `ErrUpstreamInvalidAnswer`), distinct from `upstream-contract-violation` (a sibling
   answer that cannot open a session). It is a 5xx, so it follows the fleet rule
   `.claude/rules/fleet/idempotency-and-outbox.md` unchanged: class RETRYABLE, **never stored**, the key is
   released. No exception is carved. Retries stay deterministic because the command has already committed the
   terminal state: the same request again (same key) re-runs Confirm, which meets a closed session and answers the
   FINAL `409 session-closed`; that answer is stored and replayed from then on. A retry places nothing, voids nothing
   and publishes nothing again. The failure reason is read from `GET /checkout-sessions/{sessionId}`: `FAILED` with
   `failureCode` `upstream-invalid-requote` (the `session-closed` problem body is unchanged).
3. **A policy sweep never stops on one session.** `Deps.sweep` logs a per-session failure (`WARN`, with policy and
   sessionId), counts it on `checkout.policy.step.failures` (`policy` attribute) and goes on with the next session;
   only a cancelled context stops it, and a session another actor moved on or deleted is skipped as before. Settled
   outcomes are not failures: `ResolveStuckAuthorizations` counts a mismatch (DECLINED, void owed) and an invalid
   requote as handled (closes O2); `ResolveInDoubtPlacements` counts an invalid requote as handled.
4. **The 22 h give-up covers every still-PLACING session.** When the resolver gets a definitive answer it cannot
   record for any other reason, the outcome stays unknown: the session keeps the semantic lock, records the attempt
   with the in-doubt backoff (30 s doubling to 15 min) and, at or past 22 h, is given up and voided
   (`placement-unresolved`) like any unresolved placement. Sessions already stuck by a malformed requote before
   this change are failed and voided by the resolver's next pass.

## Consequences

- A shopper whose placement hit a broken requote gets a 502 at once instead of a misleading 422; a retry of that
  confirm gets `409 session-closed`, the money hold is released within the pass, and the BFF reads the failure
  from the session; analytics see `CheckoutFailed` with the new code.
- The checkout now trusts customer-ordering's requote less: any offer the domain refuses fails the placement
  instead of retrying. That is intended: the answer is replayed byte for byte under the same key, so a retry can
  never get a different one.
- Consumers that pin `apis/openapi.yaml` (the BFFs) see a new `502` response on the confirm route; it is additive.
  No AsyncAPI change (same event type, a new `code` value in a free-text field).
- One more metric instrument; observability and runbook docs name it.
- The Idempotency-Key middleware and the fleet replay-class test are unchanged.
