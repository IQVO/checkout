package usecases_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/checkout/internal/adapters/kafka/cloudevents"
	"github.com/IQVO/checkout/internal/adapters/outbound/kafka"
	"github.com/IQVO/checkout/internal/adapters/outbound/memory"
	"github.com/IQVO/checkout/internal/application/exchange"
	"github.com/IQVO/checkout/internal/application/ports"
	"github.com/IQVO/checkout/internal/application/usecases"
	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
)

// The model-based test of the checkout saga (fleet rule section 2.8): OpenSession, ConfirmSession,
// GetSession and the five policies (ResolveStuckAuthorizations, ResolveInDoubtPlacements,
// ExpireOnQuoteExpiry, RetryOwedVoids, PurgeStoredPlacements) run over the in-memory store (atomic
// unit of work, outbox, repository) with the memory cart/offer/quote doubles, and with local
// payment and ordering fakes whose answer is programmed per session. The model is a record per
// session written from decisions H1-H9 plus the expected outbound calls:
//
//   - every CloudEvent the outbox holds, checked on the wire (the real kafka.Encoder, then
//     cloudevents.Decode): type, subject and count, in order;
//   - the Idempotency-Keys sent to the siblings: pricing <requestKey>:price-quote (the same request
//     key gets the same quote), customer-payments <sessionId>:auth:<attempt> (a stuck
//     authorization is re-called with the SAME key, H2/H4) and <sessionId>:void, and
//     customer-ordering's key = sessionId with the stored body replayed byte for byte (H9);
//   - the alerts raised, and the stored session (state, version, attempt, owed void, backoff,
//     alert mark, stored placement).
//
// The Idempotency-Key replay of the REST routes lives in the HTTP adapter and has its own model
// test there (TestIdempotencyKeyRouterModelProp).

var svEventType = func(name string) string { return "com.retailnetwork.storefront.checkout.checkoutsession." + name }

type svAuth int

const (
	svAuthOK svAuth = iota
	svAuthDecline
	svAuthOutage
	svAuthMismatch
)

type svPlace int

const (
	svPlaced svPlace = iota
	svInDoubt
	svRequote
	svRejected
	// A definitive requote whose offer breaks customer-ordering's contract (ADR 0013): no
	// expiresAt, or a tier the checkout does not know.
	svRequoteNoExpiry
	svRequoteBadTier
)

// svPayments is a customer-payments fake answering per session.
type svPayments struct {
	answer   map[string]svAuth
	reason   map[string]string
	voidFail bool
	authKeys []string
	tokens   []string
	totals   []int64
	voidKeys []string
}

func (p *svPayments) Authorize(_ context.Context, key string, req exchange.AuthorizeRequest) (exchange.Authorization, error) {
	p.authKeys, p.tokens = append(p.authKeys, key), append(p.tokens, req.Token)
	var sum int64
	for _, a := range req.Allocations {
		sum += a.AmountMinor
	}
	p.totals = append(p.totals, sum)
	a := exchange.Authorization{ID: "auth-" + key, Authorized: true, Currency: req.Currency, TotalMinor: req.TotalMinor}
	switch p.answer[req.SessionID] {
	case svAuthDecline:
		return exchange.Authorization{DeclineReason: p.reason[req.SessionID]}, nil
	case svAuthOutage:
		return exchange.Authorization{}, ports.ErrPaymentsUnavailable
	case svAuthMismatch:
		a.TotalMinor--
	}
	return a, nil
}

func (p *svPayments) Void(_ context.Context, key, _ string) error {
	p.voidKeys = append(p.voidKeys, key)
	if p.voidFail {
		return ports.ErrPaymentsUnavailable
	}
	return nil
}

// svPlacer is a customer-ordering fake answering per session.
type svPlacer struct {
	memory.Placer
	answer map[string]svPlace
	calls  []memory.PlaceCall
}

func (p *svPlacer) Place(_ context.Context, id string, body []byte) (exchange.PlaceOutcome, error) {
	p.calls = append(p.calls, memory.PlaceCall{SessionID: id, Body: append([]byte(nil), body...)})
	switch p.answer[id] {
	case svInDoubt:
		return exchange.PlaceOutcome{}, ports.ErrOrderingUnavailable
	case svRequote:
		return exchange.PlaceOutcome{Kind: exchange.OutcomeRequote, Offers: []cs.RequotedOffer{{OfferID: "offer-9", GroupNo: 1,
			Tier: cs.TierTwoDay, DeliverByEarliest: "2026-10-27", DeliverByLatest: "2026-10-28", ExpiresAt: t0.Add(48 * time.Hour)}}}, nil
	case svRejected:
		return exchange.PlaceOutcome{Kind: exchange.OutcomeRejected, Detail: "rejected"}, nil
	case svRequoteNoExpiry, svRequoteBadTier:
		offer := cs.RequotedOffer{OfferID: "offer-9", GroupNo: 1, Tier: cs.TierTwoDay, DeliverByEarliest: "2026-10-27",
			DeliverByLatest: "2026-10-28", ExpiresAt: t0.Add(48 * time.Hour)}
		if p.answer[id] == svRequoteNoExpiry {
			offer.ExpiresAt = time.Time{}
		} else {
			offer.Tier = "OVERNIGHT_DRONE"
		}
		return exchange.PlaceOutcome{Kind: exchange.OutcomeRequote, Offers: []cs.RequotedOffer{offer}}, nil
	}
	return exchange.PlaceOutcome{Kind: exchange.OutcomePlaced, OrderID: "order-" + id}, nil
}

// svSess is the model of one stored session.
type svSess struct {
	id, quoteID, token, authID, orderID, failure, decline string
	qe, authSince, since, nextAt, terminalAt, updatedAt   time.Time
	state                                                 cs.State
	attempt, tries                                        int
	version                                               int64
	alerted, voidOwed, placement                          bool
	body                                                  []byte // the first body sent to customer-ordering
}

// svStored is what the harness compares with the stored aggregate.
type svStored struct {
	State                                       cs.State
	Version                                     int64
	Attempt, Tries                              int
	QuoteID, AuthID, OrderID, Failure, Decline  string
	QE, AuthSince, Since, NextAt, Terminal, Upd time.Time
	Total                                       int64
	Alerted, VoidOwed, Placement, Token         bool
}

func (m *svSess) stored() svStored {
	return svStored{State: m.state, Version: m.version, Attempt: m.attempt, Tries: m.tries, QuoteID: m.quoteID, AuthID: m.authID,
		OrderID: m.orderID, Failure: m.failure, Decline: m.decline, QE: m.qe, AuthSince: m.authSince, Since: m.since, NextAt: m.nextAt,
		Terminal: m.terminalAt, Upd: m.updatedAt, Total: 4400, Alerted: m.alerted, VoidOwed: m.voidOwed, Placement: m.placement,
		Token: m.token != ""}
}

func svStoredOf(s *cs.CheckoutSession) svStored {
	v := svStored{State: s.State(), Version: s.Version(), Attempt: s.AuthAttempt(), Tries: s.PlacementAttempts(), QuoteID: s.PriceQuoteID(),
		AuthID: s.AuthorizationID(), OrderID: s.OrderID(), Failure: s.FailureCode(), Decline: s.DeclineReason(), QE: s.QuoteExpiresAt(),
		AuthSince: s.AuthorizingSince(), NextAt: s.NextAttemptAt(), Terminal: s.TerminalAt(), Upd: s.UpdatedAt(), Total: s.TotalMinor(),
		Alerted: !s.AlertedAt().IsZero(), VoidOwed: s.VoidOwed() != nil, Placement: s.Placement() != nil, Token: s.PendingToken() != ""}
	if p := s.Placement(); p != nil {
		v.Since = p.PlacingSince
	}
	return v
}

type svHarness struct {
	cov      *modelCoverage
	ctx      context.Context
	clock    *memory.Clock
	store    *memory.Store
	carts    *memory.Carts
	offers   *memory.Offers
	quoter   *memory.Quoter
	alerts   *memory.Alerts
	payments *svPayments
	placer   *svPlacer
	deps     usecases.Deps

	sessions   []*svSess
	byID       map[string]*svSess
	minted     int
	quotes     map[string]string // request key -> quote id first issued for it
	events     []string          // "<type> <subject>"
	alertCodes []string
	authKeys   []string
	voidKeys   []string
	quoteKeys  []string
	placeCalls int
}

func newSVHarness(t *rapid.T, cov *modelCoverage) *svHarness {
	clock := memory.NewClock(t0)
	store := memory.NewStore(clock)
	h := &svHarness{
		cov: cov, ctx: context.Background(), clock: clock, store: store, carts: memory.NewCarts(), offers: memory.NewOffers(),
		quoter: memory.NewQuoter(clock), alerts: &memory.Alerts{},
		payments: &svPayments{answer: map[string]svAuth{}, reason: map[string]string{}},
		placer:   &svPlacer{answer: map[string]svPlace{}}, byID: map[string]*svSess{}, quotes: map[string]string{},
	}
	h.deps = usecases.Deps{
		Sessions: store.Sessions(), Carts: h.carts, Offers: h.offers, Quoter: h.quoter, Payments: h.payments, Placer: h.placer,
		Outbox: store.Outbox(), UoW: store.UnitOfWork(), Clock: clock, IDs: &memory.SequentialIDs{}, Alerter: h.alerts,
		Log: slog.New(slog.DiscardHandler),
	}
	h.carts.Put(readyCart())
	return h
}

func (h *svHarness) now() time.Time { return h.clock.Now() }

// touch is "every saved change bumps the version and stamps the clock".
func (h *svHarness) touch(m *svSess) {
	m.version++
	m.updatedAt = h.now()
}

func (h *svHarness) event(m *svSess, name string) {
	h.events = append(h.events, svEventType(name)+" "+m.id)
	h.cov.hit("event:" + name)
}

// TestCheckoutServiceModelProp: see the file comment.
func TestCheckoutServiceModelProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { runServiceModel(t, nil) })
}

// TestCheckoutServiceModelPropCoverage is the generator check at rapid's default 100 checks.
func TestCheckoutServiceModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	rapid.Check(t, func(t *rapid.T) { runServiceModel(t, cov) })
	t.Logf("outcomes %v", cov.outcomes)
	cov.require(t, []string{"AUTHORIZING", "DECLINED", "PLACING", "REQUOTE_REQUIRED", "COMPLETED", "EXPIRED", "FAILED"}, svRequired...)
}

var svRequired = []string{
	"open:ok", "open:sameKey", "open:notReady", "open:notQuotable", "confirm:notFound", "confirm:refused", "confirm:outage",
	"confirm:declined", "confirm:mismatch", "confirm:invalidRequote", "place:placed", "place:inDoubt", "place:requote",
	"place:rejected", "place:invalidRequote", "void:ok", "void:failed", "stuck:resolved", "stuck:mismatch",
	"inDoubt:alert", "inDoubt:giveUp", "inDoubt:resolved", "inDoubt:invalidRequote", "expire:swept",
	"voids:retried", "purge:swept", "get:notFound", "event:CheckoutOpened", "event:CheckoutDeclined",
	"event:CheckoutPlacementInDoubt", "event:CheckoutCompleted", "event:CheckoutRequoteRequired", "event:CheckoutFailed",
	"event:CheckoutSessionExpired",
}

func runServiceModel(t *rapid.T, cov *modelCoverage) {
	h := newSVHarness(t, cov)
	h.open(t)
	actions := map[string]func(*rapid.T){
		"open": h.open, "open2": h.open, "confirm": h.confirm, "confirm2": h.confirm, "program": h.program, "get": h.get,
		"stuck": h.resolveStuck, "inDoubt": h.resolveInDoubt, "expire": h.expire, "voids": h.retryVoids, "purge": h.purge,
		"voidFail": h.toggleVoid, "tick": h.tick, "tick2": h.tick, "advance": h.advance, "advance2": h.advance, "advance3": h.advance,
	}
	counted := map[string]func(*rapid.T){"": h.check}
	for name, act := range actions {
		cov.declare(name)
		counted[name] = func(t *rapid.T) { cov.ran(name); act(t) }
	}
	t.Repeat(counted)
}

// check compares every stored session, the outbox on the wire and every outbound call with the model.
func (h *svHarness) check(t *rapid.T) {
	for _, m := range h.sessions {
		h.cov.reach(string(m.state))
		s, err := h.store.Sessions().Get(h.ctx, cs.ID(m.id))
		if err != nil {
			t.Fatalf("session %s: %v", m.id, err)
		}
		if got, want := svStoredOf(s), m.stored(); !reflect.DeepEqual(got, want) {
			t.Fatalf("session %s stored:\n got %+v\nwant %+v", m.id, got, want)
		}
	}
	if got := h.store.Counts().Sessions; got != len(h.sessions) {
		t.Fatalf("store holds %d sessions, model %d", got, len(h.sessions))
	}
	h.checkWire(t)
	h.checkCalls(t)
}

func (h *svHarness) checkWire(t *rapid.T) {
	msgs, err := (&kafka.Encoder{}).Encode(h.store.Outbox().Events()...)
	if err != nil {
		t.Fatalf("encode outbox: %v", err)
	}
	got := make([]string, 0, len(msgs))
	for _, msg := range msgs {
		ev, err := cloudevents.Decode(msg.Value)
		if err != nil {
			t.Fatalf("outbox row is not a CloudEvent: %v", err)
		}
		got = append(got, ev.Type()+" "+ev.Subject())
	}
	if !equalStrings(got, h.events) {
		t.Fatalf("CloudEvents on the wire:\n got %v\nwant %v", got, h.events)
	}
}

func (h *svHarness) checkCalls(t *rapid.T) {
	for _, c := range []struct {
		name      string
		got, want []string
	}{
		{"pricing keys", h.quoter.Keys, h.quoteKeys}, {"authorize keys", h.payments.authKeys, h.authKeys},
		{"void keys", h.payments.voidKeys, h.voidKeys}, {"alerts", h.alerts.Codes(), h.alertCodes},
	} {
		if !equalStrings(c.got, c.want) {
			t.Fatalf("%s:\n got %v\nwant %v", c.name, c.got, c.want)
		}
	}
	for i, total := range h.payments.totals {
		if total != 4400 {
			t.Fatalf("authorization %d allocates %d, the quote total is 4400", i, total)
		}
	}
	if len(h.placer.calls) != h.placeCalls {
		t.Fatalf("%d place-order calls, model %d", len(h.placer.calls), h.placeCalls)
	}
	for _, c := range h.placer.calls {
		m := h.byID[c.SessionID]
		if m == nil {
			t.Fatalf("place-order for unknown session %s", c.SessionID)
		}
		if m.body == nil {
			m.body = c.Body
		}
		if string(c.Body) != string(m.body) {
			t.Fatalf("place-order for %s sent another body than the first one (H9)", c.SessionID)
		}
	}
}

// tick moves the clock by a step or to a policy boundary.
func (h *svHarness) tick(t *rapid.T) {
	h.clock.Advance(rapid.SampledFrom([]time.Duration{time.Second, 30 * time.Second, time.Minute, 2 * time.Minute,
		5 * time.Minute, 15 * time.Minute, 2 * time.Hour, 20 * time.Hour, 22 * time.Hour, 24 * time.Hour}).Draw(t, "tick"))
}

func (h *svHarness) toggleVoid(t *rapid.T) {
	h.payments.voidFail = rapid.IntRange(0, 2).Draw(t, "voidFail") == 0
}

// pick draws a known session, or nil for an unknown id.
func (h *svHarness) pick(t *rapid.T) *svSess {
	if len(h.sessions) == 0 || rapid.IntRange(0, 9).Draw(t, "unknown") == 0 {
		return nil
	}
	return rapid.SampledFrom(h.sessions).Draw(t, "session")
}

// program sets what payments and ordering will answer for a session from now on.
func (h *svHarness) program(t *rapid.T) {
	if m := h.pick(t); m != nil {
		h.programFor(t, m.id)
	}
}

func (h *svHarness) programFor(t *rapid.T, id string) {
	h.payments.answer[id] = rapid.SampledFrom([]svAuth{svAuthOK, svAuthOK, svAuthOK, svAuthDecline, svAuthOutage, svAuthMismatch}).Draw(t, "auth")
	h.payments.reason[id] = rapid.SampledFrom([]string{"", "insufficient-funds"}).Draw(t, "reason")
	h.placer.answer[id] = rapid.SampledFrom([]svPlace{svPlaced, svPlaced, svInDoubt, svInDoubt, svRequote, svRejected,
		svRequoteNoExpiry, svRequoteBadTier}).Draw(t, "place")
}

func (h *svHarness) get(t *rapid.T) {
	m := h.pick(t)
	id := "sess-unknown"
	if m != nil {
		id = m.id
	}
	v, err := usecases.GetSession{Deps: h.deps}.Execute(h.ctx, id)
	if m == nil {
		if !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("GetSession(unknown) = %v", err)
		}
		h.cov.hit("get:notFound")
		return
	}
	if err != nil || v.SessionID != m.id || v.State != m.state || v.Version != m.version || v.OrderID != m.orderID ||
		v.AuthorizationID != m.authID || v.FailureCode != m.failure || v.TotalMinor != 4400 || v.PriceQuoteID != m.quoteID {
		t.Fatalf("GetSession(%s) = %+v, %v; model %+v", m.id, v, err, m.stored())
	}
}

func svID(n int) string { return fmt.Sprintf("sess-%d", n) }
