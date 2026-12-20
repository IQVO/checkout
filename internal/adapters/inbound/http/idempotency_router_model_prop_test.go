package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	httpadapter "github.com/IQVO/checkout/internal/adapters/inbound/http"
	"github.com/IQVO/checkout/internal/adapters/kafka/cloudevents"
	"github.com/IQVO/checkout/internal/adapters/outbound/kafka"
	"github.com/IQVO/checkout/internal/adapters/outbound/memory"
	"github.com/IQVO/checkout/internal/application/exchange"
	"github.com/IQVO/checkout/internal/application/idempotency"
	"github.com/IQVO/checkout/internal/application/ports"
	"github.com/IQVO/checkout/internal/application/usecases"
	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
)

// The model-based test of the Idempotency-Key guard on the real router (both POST routes, the real
// handlers and use cases over the in-memory store, served through httptest.NewRecorder). The model
// keeps what the guard promises (ADR 0011), not how it does it: which keys hold a stored answer (a
// 2xx, or a problem whose catalogue class is FINAL or OUTCOME) and when it was stored. A retry with
// the same key and request inside the TTL replays the stored answer byte for byte, marked
// Idempotency-Replayed, and changes nothing (no session, no version, no outbox row); the same key
// with another request is 409 idempotency-key-reused; a POST without a key is 400; an answer that
// is not stored leaves the key free and the request runs again. Every new outbox row is the event
// the answer implies, checked on the wire through the real encoder and cloudevents.Decode.

type ckRequest struct{ path, key, body string }

type ckStored struct {
	req    ckRequest
	status int
	body   string
	at     time.Time
}

type ckHarness struct {
	t        *rapid.T
	cov      *modelCoverage
	router   http.Handler
	store    *memory.Store
	clock    *memory.Clock
	payments *memory.Payments
	placer   *memory.Placer
	carts    *memory.Carts
	classes  map[string]string // problem slug -> replay class

	sessions []string
	keys     int
	stored   map[string]ckStored
	invalid  map[string]ckRequest // the request whose last answer under the key was the released 502 upstream-invalid-answer
	last     *ckRequest
	events   int
}

func newCKHarness(t *rapid.T, cov *modelCoverage) *ckHarness {
	clock := memory.NewClock(t0)
	s := memory.NewStore(clock)
	carts, offers := memory.NewCarts(), memory.NewOffers()
	h := &ckHarness{t: t, cov: cov, store: s, clock: clock, payments: &memory.Payments{}, placer: &memory.Placer{}, carts: carts,
		classes: map[string]string{}, stored: map[string]ckStored{}, invalid: map[string]ckRequest{}}
	deps := usecases.Deps{
		Sessions: s.Sessions(), Carts: carts, Offers: offers, Quoter: memory.NewQuoter(clock), Payments: h.payments,
		Placer: h.placer, Outbox: s.Outbox(), UoW: s.UnitOfWork(), Clock: clock, IDs: &memory.SequentialIDs{}, Alerter: &memory.Alerts{},
	}
	api := &httpadapter.Server{
		OpenSession: usecases.OpenSession{Deps: deps}, ConfirmSession: usecases.ConfirmSession{Deps: deps},
		GetSession: usecases.GetSession{Deps: deps}, IdempotencyStore: s.Idempotency(), Clock: clock, Readiness: httpadapter.NewReadiness(0, 0),
	}
	h.router = httpadapter.NewRouter(api, slog.New(slog.DiscardHandler), "")
	carts.Put(readyCart())
	for _, id := range []string{"offer-1", "offer-2"} {
		offers.Put(cs.OfferStatus{OfferID: id, Quoted: true, ExpiresAt: t0.Add(1000 * time.Hour)})
	}
	for _, e := range httpadapter.ReplayCatalogue() {
		h.classes[e.Slug] = e.Class
	}
	return h
}

// TestIdempotencyKeyRouterModelProp: see the file comment.
func TestIdempotencyKeyRouterModelProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { runRouterModel(t, nil) })
}

// TestIdempotencyKeyRouterModelPropCoverage is the generator check at rapid's default 100 checks.
func TestIdempotencyKeyRouterModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	rapid.Check(t, func(t *rapid.T) { runRouterModel(t, cov) })
	t.Logf("outcomes %v", cov.outcomes)
	t.Logf("rare: fresh:invalidAnswerReleased=%d retry:invalidAnswerSessionClosed=%d",
		cov.outcomes["fresh:invalidAnswerReleased"], cov.outcomes["retry:invalidAnswerSessionClosed"])
	cov.require(t, nil, "fresh:stored2xx", "fresh:storedProblem", "fresh:released", "retry:replayed", "retry:rerun",
		"retry:expired", "reuse:conflict", "reuse:free", "nokey:required", "event:CheckoutOpened", "event:CheckoutCompleted",
		"event:CheckoutPlacementInDoubt", "event:CheckoutFailed", "confirm:202", "fresh:5xx", "fresh:invalidAnswerReleased",
		"retry:invalidAnswerSessionClosed")
}

func runRouterModel(t *rapid.T, cov *modelCoverage) {
	h := newCKHarness(t, cov)
	actions := map[string]func(*rapid.T){
		"open": h.open, "open2": h.open, "confirm": h.confirm, "confirm2": h.confirm, "program": h.program,
		"retry": h.retry, "retry2": h.retry, "reuse": h.reuse, "nokey": h.nokey, "clock": h.tick,
		"malformed": h.malformedRequote,
	}
	counted := map[string]func(*rapid.T){"": func(*rapid.T) {}}
	for name, act := range actions {
		cov.declare(name)
		counted[name] = func(t *rapid.T) { cov.ran(name); act(t) }
	}
	t.Repeat(counted)
}

func (h *ckHarness) send(path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://example.test"+path, strings.NewReader(body))
	if key != "" {
		req.Header.Set(httpadapter.IdempotencyKeyHeader, key)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

// ckSlug reads the slug of an application/problem+json answer ("" for any other answer).
func ckSlug(rec *httptest.ResponseRecorder) string {
	var p struct {
		Type string `json:"type"`
	}
	if rec.Header().Get("Content-Type") != "application/problem+json" || json.Unmarshal(rec.Body.Bytes(), &p) != nil {
		return ""
	}
	return strings.TrimPrefix(p.Type, "/problems/")
}

func (h *ckHarness) held(key string) bool {
	_, err := h.store.Idempotency().Get(context.Background(), key)
	return err == nil
}

// fresh sends a keyed POST the guard has not stored and checks what it must do with the answer.
func (h *ckHarness) fresh(r ckRequest) *httptest.ResponseRecorder {
	before := h.store.Counts()
	rec := h.send(r.path, r.key, r.body)
	if rec.Header().Get(httpadapter.ReplayedHeader) != "" {
		h.t.Fatalf("POST %s (key %s): a first run is marked replayed", r.path, r.key)
	}
	ok := rec.Code >= 200 && rec.Code < 300
	if rec.Code >= 500 {
		h.cov.hit("fresh:5xx")
	}
	slug := ckSlug(rec)
	class := h.classes[slug]
	wantStored := ok || rec.Code < 500 && (class == "FINAL" || class == "OUTCOME")
	switch {
	case h.held(r.key) != wantStored:
		h.t.Fatalf("POST %s -> %d %s (class %q): key held = %v, want %v", r.path, rec.Code, rec.Body.String(), class, !wantStored, wantStored)
	case wantStored:
		h.stored[r.key] = ckStored{req: r, status: rec.Code, body: rec.Body.String(), at: h.clock.Now()}
		h.cov.hit(map[bool]string{true: "fresh:stored2xx", false: "fresh:storedProblem"}[ok])
	default:
		delete(h.stored, r.key)
		h.cov.hit("fresh:released")
	}
	h.checkAfterInvalidAnswer(r, rec, slug)
	if !ok && slug != ckInvalidAnswer {
		if after := h.store.Counts(); after != before {
			h.t.Fatalf("POST %s -> %d changed the store: %+v -> %+v", r.path, rec.Code, before, after)
		}
	}
	h.checkEvents(r, ok, rec)
	h.last = &r
	return rec
}

// ckAnswer is the part of a session answer the model reads.
type ckAnswer struct {
	SessionID string `json:"sessionId"`
	State     string `json:"state"`
}

// checkEvents: a 201 open publishes one CheckoutOpened for the new session; a 2xx confirm publishes
// what its answered state implies (COMPLETED: CheckoutCompleted; PLACING after an unknown placement:
// CheckoutPlacementInDoubt; AUTHORIZING after an unknown authorization: nothing); a refusal nothing.
func (h *ckHarness) checkEvents(r ckRequest, ok bool, rec *httptest.ResponseRecorder) {
	all := h.store.Outbox().Events()
	fresh := all[h.events:]
	h.events = len(all)
	var a ckAnswer
	_ = json.Unmarshal(rec.Body.Bytes(), &a)
	var want []string
	switch {
	case ok && r.path == "/checkout-sessions":
		want = []string{"CheckoutOpened " + a.SessionID}
	case ok && a.State == "COMPLETED":
		want = []string{"CheckoutCompleted " + a.SessionID}
	case ok && a.State == "PLACING":
		want = []string{"CheckoutPlacementInDoubt " + a.SessionID}
	case ckSlug(rec) == ckInvalidAnswer: // the session failed before the 502 (ADR 0013)
		want = []string{"CheckoutFailed " + strings.TrimSuffix(strings.TrimPrefix(r.path, "/checkout-sessions/"), "/confirmations")}
	}
	msgs, err := (&kafka.Encoder{NewID: func() string { return "ce-1" }}).Encode(fresh...)
	if err != nil {
		h.t.Fatalf("encode: %v", err)
	}
	var got []string
	for _, m := range msgs {
		ev, err := cloudevents.Decode(m.Value)
		if err != nil {
			h.t.Fatalf("outbox row is not a CloudEvent: %v", err)
		}
		name := strings.TrimPrefix(ev.Type(), "com.retailnetwork.storefront.checkout.checkoutsession.")
		got = append(got, name+" "+ev.Subject())
		h.cov.hit("event:" + name)
	}
	if !reflect.DeepEqual(got, want) {
		h.t.Fatalf("POST %s -> %d %s published %v, want %v", r.path, rec.Code, rec.Body.String(), got, want)
	}
}

func (h *ckHarness) newKey() string {
	h.keys++
	return fmt.Sprintf("key-%d", h.keys)
}

func (h *ckHarness) sessionID(t *rapid.T) string {
	if len(h.sessions) == 0 || rapid.IntRange(0, 5).Draw(t, "unknownSession") == 0 {
		return "sess-missing"
	}
	return rapid.SampledFrom(h.sessions).Draw(t, "session")
}

func (h *ckHarness) open(t *rapid.T) {
	body := rapid.SampledFrom([]string{
		`{"cartId":"cart-1","shopperId":"shopper-1","shipToAddressId":"addr-1"}`,
		`{"cartId":"cart-1","shopperId":"shopper-1","shipToAddressId":"addr-1"}`,
		`{"cartId":"cart-9","shopperId":"shopper-1","shipToAddressId":"addr-1"}`,
		`{"cartId":"cart-1","shopperId":"","shipToAddressId":"addr-1"}`,
		`{"cartId":`,
	}).Draw(t, "openBody")
	rec := h.fresh(ckRequest{path: "/checkout-sessions", key: h.newKey(), body: body})
	if rec.Code == http.StatusCreated {
		var a ckAnswer
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil || a.SessionID == "" {
			t.Fatalf("open answered %s without a sessionId", rec.Body.String())
		}
		h.sessions = append(h.sessions, a.SessionID)
	}
}

func (h *ckHarness) confirm(t *rapid.T) {
	token := rapid.SampledFrom([]string{"tok_1", "tok_1", ""}).Draw(t, "token")
	rec := h.fresh(ckRequest{path: "/checkout-sessions/" + h.sessionID(t) + "/confirmations", key: h.newKey(),
		body: fmt.Sprintf(`{"paymentMethodToken":%q}`, token)})
	if rec.Code == http.StatusAccepted {
		h.cov.hit("confirm:202")
	}
}

// ckInvalidAnswer is the slug of the 502 of a malformed final requote (ADR 0013): a 5xx, so it is
// never stored, although the confirm has already moved the session to FAILED.
const ckInvalidAnswer = "upstream-invalid-answer"

// checkAfterInvalidAnswer: a confirm answered 502 upstream-invalid-answer left its session FAILED
// and its key released, so the same request again re-runs Confirm and must answer the FINAL 409
// session-closed (fresh stores it as any FINAL refusal) and change nothing: no event (checkEvents)
// and no store change (the Counts check in fresh).
func (h *ckHarness) checkAfterInvalidAnswer(r ckRequest, rec *httptest.ResponseRecorder, slug string) {
	if prev, ok := h.invalid[r.key]; ok && prev == r {
		if rec.Code != http.StatusConflict || slug != "session-closed" {
			h.t.Fatalf("POST %s (key %s) after a 502 upstream-invalid-answer = %d %s, want 409 session-closed",
				r.path, r.key, rec.Code, rec.Body.String())
		}
		h.cov.hit("retry:invalidAnswerSessionClosed")
	}
	delete(h.invalid, r.key)
	if slug == ckInvalidAnswer {
		h.invalid[r.key] = r
		h.cov.hit("fresh:invalidAnswerReleased")
	}
}

// program makes the next authorizations or placements unknown (202 answers), shopping-cart
// unreachable (a 5xx, never stored), the next placement a definitive requote whose offer has no
// expiresAt (the 502 upstream-invalid-answer: not stored, the session FAILED), or clears that.
func (h *ckHarness) program(t *rapid.T) {
	h.payments.AuthErr, h.placer.Fail, h.carts.Err, h.placer.Script = nil, nil, nil, nil
	switch rapid.IntRange(0, 4).Draw(t, "outage") {
	case 0:
		h.payments.AuthErr = ports.ErrPaymentsUnavailable
	case 1:
		h.placer.Fail = ports.ErrOrderingUnavailable
	case 2:
		h.carts.Err = ports.ErrShoppingCartUnavailable
	case 3:
		h.scriptMalformedRequote()
	}
}

// scriptMalformedRequote makes the next placement a definitive requote whose offer has no expiresAt.
func (h *ckHarness) scriptMalformedRequote() {
	h.placer.Script = []memory.PlaceStep{{Outcome: exchange.PlaceOutcome{Kind: exchange.OutcomeRequote, Offers: []cs.RequotedOffer{{
		OfferID: "offer-9", GroupNo: 1, Tier: cs.TierTwoDay, DeliverByEarliest: "2026-10-27", DeliverByLatest: "2026-10-28",
	}}}}}
}

// malformedRequote draws the malformed-requote path on purpose (a uniform program -> open -> confirm
// -> retry chain reaches it in only a few of 100 runs): in one draw in three it lifts the outages
// for its own requests (and puts them back after), scripts the
// malformed final requote, opens a session and confirms it through the same checked helpers (fresh
// predicts the 502 released and the CheckoutFailed), and then, in most draws, re-sends that confirm
// with the same key at once through retry, which must answer the FINAL 409 session-closed. Nothing
// here is asserted that the other actions do not assert too; it only makes the chain likely.
func (h *ckHarness) malformedRequote(t *rapid.T) {
	if rapid.IntRange(0, 2).Draw(t, "malformedNow") != 0 { // keep the other chains (outage -> confirm) as likely as before
		return
	}
	authErr, placeFail, cartsErr, script := h.payments.AuthErr, h.placer.Fail, h.carts.Err, h.placer.Script
	defer func() { // the programmed outage stays in force for the next actions
		h.payments.AuthErr, h.placer.Fail, h.carts.Err, h.placer.Script = authErr, placeFail, cartsErr, script
	}()
	h.payments.AuthErr, h.placer.Fail, h.carts.Err = nil, nil, nil
	h.scriptMalformedRequote()
	rec := h.fresh(ckRequest{path: "/checkout-sessions", key: h.newKey(),
		body: `{"cartId":"cart-1","shopperId":"shopper-1","shipToAddressId":"addr-1"}`})
	var a ckAnswer
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &a) != nil || a.SessionID == "" {
		t.Fatalf("open with a ready cart and no outage = %d %s, want 201 with a sessionId", rec.Code, rec.Body.String())
	}
	// the FAILED session stays out of h.sessions: confirm/reuse draw open sessions as often as before
	h.fresh(ckRequest{path: "/checkout-sessions/" + a.SessionID + "/confirmations", key: h.newKey(), body: `{"paymentMethodToken":"tok_1"}`})
	if rapid.IntRange(0, 3).Draw(t, "retryAfterInvalidAnswer") > 0 {
		h.retry(t)
	}
}

// tick moves the clock, sometimes exactly to or past the TTL of the stored answers.
func (h *ckHarness) tick(t *rapid.T) {
	h.clock.Advance(rapid.SampledFrom([]time.Duration{time.Minute, idempotency.TTL, idempotency.TTL + time.Microsecond}).Draw(t, "advance"))
}

// retry re-sends the previous keyed POST with the same key and body.
func (h *ckHarness) retry(t *rapid.T) {
	if h.last == nil {
		return
	}
	r := *h.last
	s, ok := h.stored[r.key]
	if !ok || h.clock.Now().Sub(s.at) > idempotency.TTL {
		h.cov.hit(map[bool]string{true: "retry:expired", false: "retry:rerun"}[ok])
		delete(h.stored, r.key)
		h.fresh(r)
		return
	}
	before, rows := h.store.Counts(), h.events
	rec := h.send(r.path, r.key, r.body)
	if rec.Code != s.status || rec.Body.String() != s.body || rec.Header().Get(httpadapter.ReplayedHeader) != "true" {
		t.Fatalf("retry of %s (key %s) = %d %q replayed=%q, want the stored %d %q", r.path, r.key, rec.Code, rec.Body.String(),
			rec.Header().Get(httpadapter.ReplayedHeader), s.status, s.body)
	}
	if after := h.store.Counts(); after != before || len(h.store.Outbox().Events()) != rows {
		t.Fatalf("a replay changed the store: %+v -> %+v", before, after)
	}
	h.cov.hit("retry:replayed")
}

// reuse sends the previous key with another request on the other wrapped route.
func (h *ckHarness) reuse(t *rapid.T) {
	if h.last == nil {
		return
	}
	key := h.last.key
	other := ckRequest{path: "/checkout-sessions", key: key, body: `{"cartId":"cart-1","shopperId":"shopper-2","shipToAddressId":"addr-1"}`}
	if h.last.path == "/checkout-sessions" {
		other = ckRequest{path: "/checkout-sessions/" + h.sessionID(t) + "/confirmations", key: key, body: `{"paymentMethodToken":"tok_9"}`}
	}
	if rapid.Bool().Draw(t, "samePath") { // same route, another body
		other = ckRequest{path: h.last.path, key: key, body: h.last.body + " "}
	}
	s, ok := h.stored[key]
	if !ok || h.clock.Now().Sub(s.at) > idempotency.TTL {
		h.cov.hit("reuse:free")
		delete(h.stored, key)
		h.fresh(other)
		return
	}
	before := h.store.Counts()
	rec := h.send(other.path, key, other.body)
	if rec.Code != http.StatusConflict || ckSlug(rec) != "idempotency-key-reused" || h.store.Counts() != before {
		t.Fatalf("key %s reused on %s = %d %s, want 409 idempotency-key-reused and no change", key, other.path, rec.Code, rec.Body.String())
	}
	h.cov.hit("reuse:conflict")
}

func (h *ckHarness) nokey(t *rapid.T) {
	before := h.store.Counts()
	path := rapid.SampledFrom([]string{"/checkout-sessions", "/checkout-sessions/" + h.sessionID(t) + "/confirmations"}).Draw(t, "nokeyPath")
	rec := h.send(path, "", `{"paymentMethodToken":"tok_1"}`)
	if rec.Code != http.StatusBadRequest || ckSlug(rec) != "idempotency-key-required" || h.store.Counts() != before {
		t.Fatalf("POST %s without a key = %d %s, want 400 idempotency-key-required and no change", path, rec.Code, rec.Body.String())
	}
	h.cov.hit("nokey:required")
}
