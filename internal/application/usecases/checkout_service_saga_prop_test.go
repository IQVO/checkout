package usecases_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/checkout/internal/application/ports"
	"github.com/IQVO/checkout/internal/application/usecases"
	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
	"github.com/IQVO/checkout/internal/domain/shared"
)

// open: OpenSession under a request key from a small pool, with the cart sometimes not ready and the
// selected offers sometimes not quotable (H3: the quote is issued, the minted id is spent, nothing
// is stored).
func (h *svHarness) open(t *rapid.T) {
	key := rapid.SampledFrom([]string{"key-1", "key-2", "key-3", strings.Repeat("k", 120)}).Draw(t, "requestKey")
	ready := rapid.IntRange(0, 7).Draw(t, "notReady") > 0
	cart := readyCart()
	cart.Snapshot.Ready = ready
	h.carts.Put(cart)
	offerMode := h.putOffers(t)
	v, err := usecases.OpenSession{Deps: h.deps}.Execute(h.ctx, usecases.OpenCommand{
		RequestKey: key, CartID: "cart-1", ShopperID: "shopper-1", ShipToAddressID: "addr-1",
	})
	if !ready {
		if !errors.Is(err, cs.ErrCartNotCheckoutReady) {
			t.Fatalf("open of a cart that is not ready: %v", err)
		}
		h.cov.hit("open:notReady")
		return
	}
	h.quoteKeys = append(h.quoteKeys, svQuoteKey(key))
	h.minted++
	if offerMode != "fresh" {
		if !errors.Is(err, cs.ErrOfferNotQuotable) {
			t.Fatalf("open with %s offers: %v", offerMode, err)
		}
		h.cov.hit("open:notQuotable")
		return
	}
	if err != nil || v.SessionID != svID(h.minted) || v.State != cs.StateOpen || v.Version != 1 || v.TotalMinor != 4400 {
		t.Fatalf("OpenSession = %+v, %v; want OPEN %s at version 1 for 4400", v, err, svID(h.minted))
	}
	h.checkQuote(t, key, v.PriceQuoteID)
	m := &svSess{id: v.SessionID, quoteID: v.PriceQuoteID, qe: h.now().Add(15 * time.Minute), state: cs.StateOpen, version: 1, updatedAt: h.now()}
	h.sessions = append(h.sessions, m)
	h.byID[m.id] = m
	h.event(m, "CheckoutOpened")
	h.cov.hit("open:ok")
	h.programFor(t, m.id)
}

// putOffers makes both selected offers quotable, or one of them not (H3).
func (h *svHarness) putOffers(t *rapid.T) string {
	mode := rapid.SampledFrom([]string{"fresh", "fresh", "fresh", "fresh", "margin", "unquoted"}).Draw(t, "offers")
	for _, id := range []string{"offer-1", "offer-2"} {
		h.offers.Put(cs.OfferStatus{OfferID: id, Quoted: true, ExpiresAt: h.now().Add(time.Hour)})
	}
	switch mode {
	case "margin": // expires exactly at now + the 2 min margin: not quotable
		h.offers.Put(cs.OfferStatus{OfferID: "offer-2", Quoted: true, ExpiresAt: h.now().Add(cs.OfferMargin)})
	case "unquoted":
		h.offers.Put(cs.OfferStatus{OfferID: "offer-1"})
	}
	return mode
}

// checkQuote: the same request key gets the same quote, another key another one.
func (h *svHarness) checkQuote(t *rapid.T, key, quoteID string) {
	if first, seen := h.quotes[key]; seen {
		if quoteID != first {
			t.Fatalf("the same request key got another quote: %s, first %s", quoteID, first)
		}
		h.cov.hit("open:sameKey")
	}
	for k, q := range h.quotes {
		if k != key && q == quoteID {
			t.Fatalf("request keys %q and %q share the quote %s", k, key, q)
		}
	}
	h.quotes[key] = quoteID
}

// svQuoteKey is the pricing key the use case must send: the request key plus ":price-quote", and
// for a key that would overflow the 128-character bound every sibling enforces, its SHA-256 hex.
func svQuoteKey(key string) string {
	if len(key)+len(":price-quote") <= 128 {
		return key + ":price-quote"
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]) + ":price-quote"
}

// svBackoff is H6's resolver backoff as a table: 30 s doubling to the 15 min cap.
var svBackoff = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

func svBackoffFor(tries int) time.Duration {
	if tries > len(svBackoff) {
		return 15 * time.Minute
	}
	return svBackoff[tries-1]
}

// confirm: ConfirmSession with a drawn token, predicted from the model state (H1, H5, the lock).
func (h *svHarness) confirm(t *rapid.T) {
	h.doConfirm(t, h.pick(t), rapid.SampledFrom([]string{"tok_1", "tok_2", ""}).Draw(t, "token"))
}

func (h *svHarness) doConfirm(t *rapid.T, m *svSess, token string) {
	if m == nil {
		_, err := usecases.ConfirmSession{Deps: h.deps}.Execute(h.ctx, "sess-unknown", token)
		if !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("confirm of an unknown session: %v", err)
		}
		h.cov.hit("confirm:notFound")
		return
	}
	if rapid.Bool().Draw(t, "reprogram") {
		h.programFor(t, m.id)
	}
	want := h.predictConfirm(m, token)
	v, err := usecases.ConfirmSession{Deps: h.deps}.Execute(h.ctx, m.id, token)
	if want != nil {
		if !errors.Is(err, want) {
			t.Fatalf("confirm %s in %s: error %v, want %v", m.id, m.state, err, want)
		}
		h.cov.hit("confirm:refused")
		return
	}
	if m.state == cs.StateDeclined {
		m.attempt++
	}
	h.touch(m)
	m.state, m.token, m.authSince, m.decline = cs.StateAuthorizing, token, h.now(), ""
	wantVersion, wantErr := h.authorize(m)
	if errors.Is(wantErr, cs.ErrUpstreamInvalidAnswer) {
		h.cov.hit("confirm:invalidRequote")
	}
	if !errors.Is(err, wantErr) || v.State != m.state || v.Version != wantVersion {
		t.Fatalf("confirm %s = %s v%d, %v; model %s v%d, %v", m.id, v.State, v.Version, err, m.state, wantVersion, wantErr)
	}
}

func (h *svHarness) predictConfirm(m *svSess, token string) error {
	switch {
	case m.state == cs.StatePlacing:
		return cs.ErrPlacementInDoubt
	case m.state == cs.StateCompleted || m.state == cs.StateExpired || m.state == cs.StateFailed || m.state == cs.StateRequoteRequired:
		return cs.ErrSessionClosed
	case m.state == cs.StateAuthorizing:
		return shared.ErrIllegalTransition
	case m.voidOwed:
		return cs.ErrVoidPending
	case token == "":
		return shared.ErrValidation
	case !h.now().Before(m.qe):
		return cs.ErrPriceQuoteExpired
	}
	return nil
}

// authorize is the saga from AUTHORIZING: one AuthorizePayment with <id>:auth:<attempt>, then the
// recorded answer. It returns the error the caller sees (the mismatch, or ErrUpstreamInvalidAnswer
// after an invalid requote, ADR 0013) and the version of the session the caller is shown: after a
// mismatch that is the declined session, read before the void is recorded (O3); after an invalid
// requote it is the FAILED session after the void.
func (h *svHarness) authorize(m *svSess) (int64, error) {
	h.authKeys = append(h.authKeys, m.id+":auth:"+itoa(m.attempt))
	switch h.payments.answer[m.id] {
	case svAuthOutage:
		h.cov.hit("confirm:outage") // stays AUTHORIZING for the stuck-authorization policy
		return m.version, nil
	case svAuthDecline:
		reason := h.payments.reason[m.id]
		if reason == "" {
			reason = "declined"
		}
		h.decline(m, reason)
		h.cov.hit("confirm:declined")
		return m.version, nil
	case svAuthMismatch:
		h.decline(m, "authorization-mismatch")
		m.voidOwed = true
		shown := m.version
		h.alertCodes = append(h.alertCodes, "authorization-mismatch")
		h.settleVoid(m)
		h.cov.hit("confirm:mismatch")
		return shown, cs.ErrAuthorizationMismatch
	}
	h.touch(m)
	m.state, m.authID, m.token, m.authSince = cs.StatePlacing, "auth-"+m.id+":auth:"+itoa(m.attempt), "", time.Time{}
	m.since, m.placement = h.now(), true
	err := h.place(m, false)
	return m.version, err
}

func (h *svHarness) decline(m *svSess, reason string) {
	h.touch(m)
	m.state, m.decline, m.token, m.authSince = cs.StateDeclined, reason, "", time.Time{}
	h.event(m, "CheckoutDeclined")
}

// place is one PlaceOrder with the stored body and its recorded answer; giveUp is the 22 h rule of
// the in-doubt resolver (an unknown outcome at or after 22 h fails the session and voids). It
// returns the error the caller sees: ErrUpstreamInvalidAnswer for a definitive requote whose offer
// breaks customer-ordering's contract, which fails the session (upstream-invalid-requote), alerts
// and voids at once, on the first answer and at any age (ADR 0013; it was O1: PLACING for good).
func (h *svHarness) place(m *svSess, giveUp bool) error {
	h.placeCalls++
	switch h.placer.answer[m.id] {
	case svInDoubt:
		h.cov.hit("place:inDoubt")
		if giveUp {
			h.closeAs(m, cs.StateFailed)
			m.failure, m.voidOwed = "placement-unresolved", true
			h.event(m, "CheckoutFailed")
			h.alertCodes = append(h.alertCodes, "placement-given-up-22h")
			h.settleVoid(m)
			h.cov.hit("inDoubt:giveUp")
			return nil
		}
		h.touch(m)
		m.tries++
		m.nextAt = h.now().Add(svBackoffFor(m.tries))
		if m.tries == 1 {
			h.event(m, "CheckoutPlacementInDoubt")
		}
	case svRequote:
		h.closeAs(m, cs.StateRequoteRequired)
		m.voidOwed = true
		h.event(m, "CheckoutRequoteRequired")
		h.settleVoid(m)
		h.cov.hit("place:requote")
	case svRejected:
		h.closeAs(m, cs.StateFailed)
		m.failure, m.voidOwed = "place-order-rejected", true
		h.event(m, "CheckoutFailed")
		h.alertCodes = append(h.alertCodes, "place-order-rejected")
		h.settleVoid(m)
		h.cov.hit("place:rejected")
	case svRequoteNoExpiry, svRequoteBadTier:
		h.closeAs(m, cs.StateFailed)
		m.failure, m.voidOwed = "upstream-invalid-requote", true
		h.event(m, "CheckoutFailed")
		h.alertCodes = append(h.alertCodes, "upstream-invalid-requote")
		h.settleVoid(m)
		h.cov.hit("place:invalidRequote")
		return cs.ErrUpstreamInvalidAnswer
	default:
		h.closeAs(m, cs.StateCompleted)
		m.orderID = "order-" + m.id
		h.event(m, "CheckoutCompleted")
		h.cov.hit("place:placed")
	}
	return nil
}

func (h *svHarness) closeAs(m *svSess, to cs.State) {
	h.touch(m)
	m.state, m.terminalAt, m.nextAt = to, h.now(), time.Time{}
}

// settleVoid voids an owed authorization with <id>:void; a failed void stays owed (H5).
func (h *svHarness) settleVoid(m *svSess) bool {
	if !m.voidOwed {
		return false
	}
	h.voidKeys = append(h.voidKeys, m.id+":void")
	if h.payments.voidFail {
		h.cov.hit("void:failed")
		return false
	}
	h.touch(m)
	m.voidOwed = false
	h.cov.hit("void:ok")
	return true
}

// due lists the model sessions keep selects, ordered by key then id, cut at limit.
func (h *svHarness) due(limit int, keep func(*svSess) bool, key func(*svSess) time.Time) []*svSess {
	var out []*svSess
	for _, m := range h.sessions {
		if keep(m) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *svSess) int {
		if c := key(a).Compare(key(b)); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func itoa(n int) string { return strings.TrimPrefix(svID(n), "sess-") }
