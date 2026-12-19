# Property-based and fuzz tests

> Fleet rule: `.claude/rules/fleet/property-and-fuzz-testing.md`. Run: `make prop` (rapid, 1000 checks), `make fuzz-smoke` (every `Fuzz*`, 10s each).

## Fuzz targets (Go native fuzzing)

| Target | Package | Contract |
|---|---|---|
| `FuzzDecodeStrictAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/a2a` | FuzzDecodeStrictAcceptsOnlyOneJSONValue: any bytes either decode or are rejected; an accepted document is one JSON value (trailing data, including a stray closing bracket, is never accepted), or empty (documented: an absent docume |
| `FuzzDecodeJSONAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/http` | FuzzDecodeJSONAcceptsOnlyOneJSONValue: any request body either decodes or is rejected; an accepted body is exactly one JSON value (trailing data, including a stray closing bracket, is never accepted). |
| `FuzzContainsNULAgreesWithJSONStrings` | `internal/adapters/inbound/http` | FuzzContainsNULAgreesWithJSONStrings: containsNUL never panics on any bytes, and for a JSON string it agrees with the string itself (raw NUL byte or the \u0000 escape found; an escaped backslash followed by "u0000" is not a NUL). |
| `FuzzPlaceAnswerIsClassified` | `internal/adapters/outbound/customerordering` | Whatever customer-ordering answers (any contract status, any bytes, served by a RoundTripper, no listener), Place never panics and classifies it as documented: a 2xx with an orderId is placed, a 409 with a definitive slug is a requote with ISO dates and a UTC expiry, a 400/422 is a rejection, everything else is ErrOrderingUnavailable with no outcome. |

## Properties (pgregory.net/rapid)

| Test | Package | Property |
|---|---|---|
| `TestCheckoutSessionModelProp` (+ `...Coverage`) | `internal/domain/checkoutsession` | Model-based test of the CheckoutSession aggregate (see "Model-based coverage"). Replaces wave 1's `TestCheckoutSessionTransitionsProp`. |
| `TestPropOpenAllocationSumsToTheQuoteTotal` | `internal/domain/checkoutsession` | Any valid cart opens with lines numbered 1..n in cart order and allocations that sum to the quote total exactly: each group gets its items and delivery charge plus its floor share of the tax (pro-rata by base), the remainder goes to group 1. |
| `TestPropOpenRefusesOneBrokenAnswer` | `internal/domain/checkoutsession` | Any one broken sibling answer (16 single faults: cart not ready, quantity bounds, offer at the margin or not quoted, missing status, group order, a free line grouped twice, unknown line, total off by one, negative charge, currency case, unpriced line, expired quote, ids) is refused with its documented error and opens nothing. |
| `TestPropValidIDMatchesTheGrammar` | `internal/domain/shared` | `ValidID` agrees with a regular-expression oracle of its doc comment, on ids of boundary lengths (0, 1, 63, 64, 65) with one foreign byte in half the draws. |
| `TestPropValidTextNMatchesItsRule` | `internal/domain/shared` | `ValidTextN` agrees with a rune walk of the rule (non-blank, trimmed, at most limit characters, no C0 control or DEL). |
| `TestPropUTCIsIdempotentAndKeepsTheInstant` | `internal/domain/shared` | `UTC` keeps zero, otherwise returns the same instant truncated to the microsecond, in UTC; applying it twice changes nothing. |
| `TestCheckoutServiceModelProp` (+ `...Coverage`) | `internal/application/usecases` | Model-based test of the checkout saga and its five policies (see below). |
| `TestIdempotencyKeyRouterModelProp` (+ `...Coverage`) | `internal/adapters/inbound/http` | Model-based test of the Idempotency-Key guard on the real router (see below). |

Every rapid test name contains `Prop`, so `make prop` runs it at 1000 checks.

## Model-based coverage

Wave 2 (fleet rule sections 1-2). Every package under `internal/domain/` and the use-case service, classified:

| Package | Class | What holds state / what is tested | Test |
|---|---|---|---|
| `internal/domain/checkoutsession` (aggregate) | A | `CheckoutSession`: Confirm, RecordAuthorization, RecordDecline, RecordPlacementInDoubt, RecordPlaced, RecordRequoteRequired, RecordFailure, ExpireSession, VoidCompleted, MarkInDoubtAlerted, PurgePlacement, MarkPersisted, PullEvents, the six read predicates, Snapshot/Restore | `TestCheckoutSessionModelProp` + `TestCheckoutSessionModelPropCoverage` (new; replaces the wave-1 transition-graph property) |
| `internal/domain/checkoutsession` (`Open` factory: numbering, H3 pre-check, allocation) | B | Pure validation and arithmetic over the sibling answers | `TestPropOpenAllocationSumsToTheQuoteTotal`, `TestPropOpenRefusesOneBrokenAnswer` (new) |
| `internal/domain/shared` | B | Value rules `ValidID`, `ValidTextN`, `UTC`; `Invalid`/`Corrupt` wrappers (examples) | three oracle properties (new; wave 1 had examples only) |
| `internal/application/usecases` | A (service) | The saga over the in-memory store | `TestCheckoutServiceModelProp` + coverage twin (new) |
| `internal/adapters/inbound/http` (Idempotency-Key guard) | A (adapter) | Stored answers per key (ADR 0011) | `TestIdempotencyKeyRouterModelProp` + coverage twin (new) |
| `internal/adapters/outbound/customerordering` | D | customer-ordering's answer bytes | `FuzzPlaceAnswerIsClassified` (new) |

The service has no Kafka consumers and no projections, so there is no class C package.

**CheckoutSession model.** The model is a plain record per session (state enum, attempt and in-doubt counters,
instants, the owed void, the stored request, the expected pending events), written from the package doc and decisions
H1-H9, never from the aggregate's code: the closed set, the backoff (a table 30 s, 1 m, 2 m, 4 m, 8 m, then 15 m) and the
allocations (literals) are its own. Every command has an action drawn with legal and illegal arguments (tokens, ids,
reasons, codes at and beyond their bounds, multi-byte text, a mismatching amount or currency, an empty request, re-quoted
offers that break one rule) in every state, so each command is also sent in the wrong state: a refusal must be the
documented error (`errors.Is`: ErrPlacementInDoubt, ErrSessionClosed, ErrIllegalTransition, ErrVoidPending,
ErrPriceQuoteExpired, ErrValidation) and must leave every getter unchanged; the authorization mismatch is the documented
exception (DECLINED, void owed, CheckoutDeclined). After every command every getter is compared as one value with the
model; `pull` compares `PullEvents()` whole (header version and instant, every field) and a second pull is empty. The
`now` passed in is sometimes in another zone and carries sub-microsecond noise (ADR 0002 A3). `query` probes the six
read predicates one microsecond before and at each boundary (quote expiry, 2 min stuck, next attempt, 20 h, 22 h). The
invariant restores every session from a Snapshot with every instant re-zoned and expects the model back (UTC), then
scribbles over every slice and pointer that Snapshot, Restore's input, the getters, the pulled events and the caller's
inputs (request body, re-quoted offers, the cart's eligibility flag) share, and expects the session unchanged.
Several sessions run side by side with their own clocks, and an `advance` action (3 of 21 actions) runs the drawn
session's next legal command through the same checked helpers (confirm or expire around the quote expiry, authorize /
decline / mismatch / empty request, in-doubt bursts to the backoff cap, the 20 h / 22 h probes, place / requote / fail,
void, purge 1 us before and at 24 h, reopen): one session ends quickly, so without it the deep states starve at 100
checks. The coverage twin requires every action, the seven non-initial states and 43 outcomes (each command accepted,
each refusal kind, the backoff cap, each predicate true): 0 misses in 300 runs.

**Service model.** `TestCheckoutServiceModelProp` runs OpenSession (a pool of request keys including one that overflows
the 128-character sibling bound, the cart sometimes not ready, an offer sometimes not quoted or expiring exactly at the
margin), ConfirmSession (drawn token, unknown ids), GetSession and the five policies over the in-memory store (atomic
unit of work, repository, outbox) with the memory cart, offer and quote doubles, plus local payment and ordering fakes
whose answer is programmed per session (authorized, declined with or without a reason, outage, amount mismatch; placed,
unknown, definitive requote, rejected, a definitive requote whose offer has no `expiresAt` or an unknown tier (ADR 0013:
FAILED `upstream-invalid-requote`, void, alert, `ErrUpstreamInvalidAnswer` from confirm, handled by both resolvers);
voids that fail). A mismatch or an invalid requote in `ResolveStuckAuthorizations` is a handled session and the sweep
goes on. After every step every stored session (state, version, attempt,
token, owed void, authorization and order ids, failure code, decline reason, backoff and alert mark, stored placement and
its start) equals the model; the outbox holds exactly the expected CloudEvents, encoded with the real Kafka encoder and
decoded with `cloudevents.Decode` (type `com.retailnetwork.storefront.checkout.checkoutsession.<Event>`, subject =
session id, count, order); the keys sent to the siblings are exactly `<requestKey>:price-quote` (its SHA-256 hex for a
long key; the same key gets the same quote, another key another one), `<id>:auth:<attempt>` (a stuck authorization is
re-called with the SAME key, H2/H4), `<id>:void`, and every place-order call for a session carries the body of the first
one (H9); the alerts are exactly the expected codes; every authorization allocates the quote total. Sweeps are predicted
in the repository's order (key, then id) with limits 1, 2 and 50. Ids minted by OpenSession are counted only when the
open reaches the unit of work (a refused H3 open spends one). The Idempotency-Key replay of the REST routes lives in the
HTTP middleware, so the model checks idempotency through the sibling keys here and through the router model below. An
`advance` action moves the clock to the drawn session's next policy boundary and runs that policy; the coverage twin
requires 31 outcomes (every saga branch, every policy, every event type) and the seven states: 0 misses in 300 runs.

**Idempotency-Key model.** The guard is the inbound adapter's middleware, so its model runs the real router
(`httptest.NewRecorder`, no listener) over the memory store, the memory idempotency store and the real handlers. Every
fresh POST (open with valid, unknown-cart, invalid and truncated bodies; confirm with valid and blank tokens and unknown
sessions; outages of payments (202), ordering (202) and shopping-cart (503)) must leave the key held exactly when the
answer is a 2xx or a non-5xx problem whose catalogue class (`ReplayCatalogue()`) is FINAL or OUTCOME; a refusal changes
no session, version or outbox row; a 201 open publishes exactly one CheckoutOpened for the new session, a 2xx confirm
exactly what its answered state implies (COMPLETED: CheckoutCompleted, PLACING: CheckoutPlacementInDoubt, AUTHORIZING:
nothing), decoded as CloudEvents. `retry` re-sends the previous request with the same key: inside the 24 h TTL
(inclusive) it replays status and body byte for byte with `Idempotency-Replayed: true` and changes nothing; past the TTL
or after a released answer it runs again. `reuse` sends the key with another body on the same route or with a request on
the other route: 409 idempotency-key-reused and no change while stored. A POST without a key is 400. 0 misses in 300 runs.

**Hand mutations.** Every new property failed and shrank on hand mutants (`go test -overlay`, worktree untouched):
54 mutants, 54 killed after the generator fixes below, e.g. Confirm keeping the decline reason, a mismatch or failure
owing no void, the stored request or the CheckoutCompleted groups aliasing the session, the in-doubt event raised on
every pass, close keeping the next attempt, Restore keeping a zone, VoidCompleted not bumping the version, purge 1 us
early, `Groups()` aliasing, the attempt not bumped, touch keeping the zone, the backoff tripling, the alert due again,
the owed void ignored, the empty-request check moved before the mismatch, the tax remainder to the last group, an offer
at the margin quotable, a line grouped twice, lower-case currency, tax rounded up; `ValidID`/`ValidTextN`/`UTC` edges;
the authorization key without its attempt, the bare pricing key, a resolver that sends another body or never gives up,
no void after a requote, another void key, missing alerts, an expiry sweep one over its limit, a fresh authorization
counted stuck, RetryOwedVoids counting failures, the 20 h mark not saved, a placement due now not listed; a replay not
marked, a reused key replaying, the TTL made exclusive, FINAL problems or RETRYABLE answers (the 503s) stored, a
fingerprint without the body; and a requote keeping its zone, a 422 read as unknown, a 2xx without orderId placed.
Generators strengthened while doing so: the CheckoutCompleted groups are scribbled after a pull; the "grouped twice" fault
uses a free line (else the total check refuses it first); ids are drawn at boundary lengths from the alphabet edges; the
router reuse also sends another body on the same route. Equivalent hand mutant: "a 5xx is stored" (every 5xx problem of
the catalogue is RETRYABLE, so the class check alone already releases it).

## Not covered, and why

- Projector replay and database-backed behaviour: integration tests (testcontainers) cover them.
- The other outbound gateways (shopping-cart, delivery-promise, pricing, customer-payments) decode sibling answers with
  contract tests only; customer-ordering got the fuzz target because its answer drives the semantic lock.

## Findings

- decodeJSON and the A2A decodeStrict accepted a body with a stray closing bracket (`{}}`); fixed, seeds in the fuzz targets.

- cloudevents.Decode tolerates member order and numbers beyond float64 inside `data` (harness-template decision 0003): the SDK failed the envelope, dropped the members after `data` or cut `data` short, so a valid event was rejected as not-a-CloudEvent. `cloudevents_order_test.go` pins it.

- Wave 2: no code defect found in the aggregate, the factory, the value rules, the saga keys or the Idempotency-Key guard;
  the observations below are behaviour choices for the owner and are not changed here.

## Observations

- **O1 (RESOLVED, ADR 0013) A definitive requote with a malformed offer kept the session PLACING for good.** Was:
  `RecordRequoteRequired` refused the offer with ErrValidation, confirm answered 422 validation-failed, the session stayed
  PLACING, ResolveInDoubtPlacements replayed the same answer every pass (no backoff, no 22 h give-up, no void) and its
  error stopped the sweep. Now: the refusal is `ErrContractViolation`, the session goes FAILED with
  `upstream-invalid-requote` (void owed, CheckoutFailed, alert) in the same unit of work, the void is sent, confirm
  answers the 502 `upstream-invalid-answer` (a 5xx, never stored: a retry under the same key re-runs Confirm and answers
  the stored FINAL 409 `session-closed`), and the resolver counts such a
  session as handled. A definitive answer the resolver cannot record for any other reason keeps the lock with the
  in-doubt backoff and is given up and voided at 22 h. The service model, the router model and the BDD features predict
  the new outcome (`place:invalidRequote`, `confirm:invalidRequote`, `inDoubt:invalidRequote`,
  `fresh:invalidAnswerReleased`, `retry:invalidAnswerSessionClosed`).
- **O2 (RESOLVED, ADR 0013) A mismatch stopped ResolveStuckAuthorizations.** Now no per-session failure stops any policy
  sweep (logged, counted on `checkout.policy.step.failures`, next session; only a cancelled context stops it), and a
  mismatch is a handled session: the model predicts every listed session handled (`stuck:mismatch`).
- **O3 The mismatch answer shows the session before the void.** ConfirmSession returns the declined session read before
  `settleVoid` records the void, so its version is one lower than the stored one when the void succeeded (the state is
  the same). The model pins it.
