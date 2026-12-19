package checkoutsession_test

import (
	"strings"
	"time"

	"pgregory.net/rapid"

	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
	"github.com/IQVO/checkout/internal/domain/shared"
)

// smArg is a drawn argument and whether the documented rule accepts it (the oracle is the table,
// not the validator).
type smArg struct {
	v  string
	ok bool
}

var (
	smTokens = []smArg{
		{"tok_1", true}, {"tok_2", true}, {strings.Repeat("t", 512), true}, {strings.Repeat("é", 512), true},
		{"", false}, {" tok", false}, {"tok ", false}, {"tok\x01", false}, {"tok\x7f", false}, {strings.Repeat("t", 513), false},
	}
	smAuthIDs = []smArg{{"auth-1", true}, {"auth-2", true}, {"", false}, {"-auth", false}}
	smReasons = []smArg{
		{"insufficient-funds", true}, {strings.Repeat("r", 200), true}, {"", false}, {" r", false}, {strings.Repeat("r", 201), false},
	}
	smOrderIDs = []smArg{{"order-1", true}, {"order-2", true}, {"", false}, {"or der", false}}
	smCodes    = []smArg{{"PLACEMENT_REJECTED", true}, {"", false}, {"bad code", false}}
)

func smDraw(t *rapid.T, label string, from []smArg) smArg {
	return rapid.SampledFrom(from).Draw(t, label)
}

func smOffer(id string) cs.RequotedOffer {
	return cs.RequotedOffer{OfferID: id, GroupNo: 1, Tier: cs.TierTwoDay, DeliverByEarliest: "2026-10-27",
		DeliverByLatest: "2026-10-28", ExpiresAt: t0.Add(time.Hour)}
}

// smOffers draws the re-quoted offers: none, empty, valid ones, or one breaking a documented rule.
func smOffers(t *rapid.T) ([]cs.RequotedOffer, bool) {
	bad := smOffer("offer-9")
	switch rapid.IntRange(0, 6).Draw(t, "offers") {
	case 0:
		return nil, true
	case 1:
		return []cs.RequotedOffer{}, true
	case 2:
		return []cs.RequotedOffer{smOffer("offer-7")}, true
	case 3:
		return []cs.RequotedOffer{smOffer("offer-7"), smOffer("offer-8")}, true
	case 4:
		bad.DeliverByLatest = "2026-13-01"
	case 5:
		bad.GroupNo = 0
	default:
		bad.Tier = "OVERNIGHT"
	}
	return []cs.RequotedOffer{smOffer("offer-7"), bad}, false
}

func (h *smHarness) confirm(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doConfirm(t, i, smDraw(t, "token", smTokens), h.now(t, m))
}

func (h *smHarness) doConfirm(t *rapid.T, i int, tok smArg, now time.Time) {
	s, m := h.real[i], h.model[i]
	at := smUTC(now)
	label, want := "", error(nil)
	switch {
	case m.state == cs.StatePlacing:
		label, want = "inDoubt", cs.ErrPlacementInDoubt
	case m.state != cs.StateOpen && m.state != cs.StateDeclined:
		label, want = m.requireState(cs.StateOpen, cs.StateDeclined)
	case m.voidOwed != "":
		label, want = "voidPending", cs.ErrVoidPending
	case !tok.ok:
		label, want = "invalid", shared.ErrValidation
	case !at.Before(m.qe):
		label, want = "expired", cs.ErrPriceQuoteExpired
	}
	h.exec(t, i, "confirm", label, want, s.Confirm(tok.v, now), func() {
		if m.state == cs.StateDeclined {
			m.attempt++
		}
		m.touch(at)
		m.state, m.token, m.authSince, m.decline = cs.StateAuthorizing, tok.v, at, ""
	})
}

func (h *smHarness) authorize(t *rapid.T) {
	i, _, m := h.pick(t)
	id := smDraw(t, "authId", smAuthIDs)
	amount := rapid.SampledFrom([]int64{2100, 2100, 2099, 2101, 0}).Draw(t, "amount")
	cur := rapid.SampledFrom([]string{"USD", "USD", "EUR", "usd"}).Draw(t, "currency")
	req := rapid.SampledFrom([]string{`{"k":1}`, `{"k":2}`, ""}).Draw(t, "request")
	h.doAuthorize(t, i, id, amount, cur, []byte(req), h.now(t, m))
}

func (h *smHarness) doAuthorize(t *rapid.T, i int, id smArg, amount int64, cur string, req []byte, now time.Time) {
	s, m := h.real[i], h.model[i]
	at := smUTC(now)
	label, want := m.requireState(cs.StateAuthorizing)
	switch {
	case want != nil:
	case !id.ok:
		label, want = "invalid", shared.ErrValidation
	case amount != 2100 || cur != "USD":
		label, want = "mismatch", cs.ErrAuthorizationMismatch
	case len(req) == 0:
		label, want = "emptyRequest", shared.ErrValidation
	}
	body := append([]byte(nil), req...)
	err := s.RecordAuthorization(id.v, amount, cur, req, now)
	if len(req) > 0 {
		req[0] = 'X' // the stored request is the session's own copy
	}
	h.exec(t, i, "authorize", label, want, err, func() {
		if want != nil { // the documented mismatch: DECLINED with the void owed
			m.declineWith("authorization-mismatch", at)
			m.voidOwed = id.v
			return
		}
		m.touch(at)
		m.state, m.authID, m.token, m.authSince = cs.StatePlacing, id.v, "", time.Time{}
		m.body, m.since = body, at
	})
}

func (h *smHarness) declineCmd(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doDecline(t, i, smDraw(t, "reason", smReasons), h.now(t, m))
}

func (h *smHarness) doDecline(t *rapid.T, i int, reason smArg, now time.Time) {
	m := h.model[i]
	label, want := m.requireState(cs.StateAuthorizing)
	if want == nil && !reason.ok {
		label, want = "invalid", shared.ErrValidation
	}
	h.exec(t, i, "decline", label, want, h.real[i].RecordDecline(reason.v, now), func() { m.declineWith(reason.v, smUTC(now)) })
}

func (h *smHarness) inDoubt(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doInDoubt(t, i, h.now(t, m))
}

func (h *smHarness) doInDoubt(t *rapid.T, i int, now time.Time) {
	m := h.model[i]
	at := smUTC(now)
	label, want := m.requireState(cs.StatePlacing)
	if want == nil && m.tries+1 >= len(smBackoff) {
		h.cov.hit("inDoubt:cap") // the backoff reached its 15 min cap
	}
	h.exec(t, i, "inDoubt", label, want, h.real[i].RecordPlacementInDoubt(now), func() {
		m.touch(at)
		m.tries++
		m.nextAt = at.Add(smBackoffFor(m.tries))
		if m.tries == 1 {
			m.pending = append(m.pending, cs.CheckoutPlacementInDoubt{Header: m.header(at), SessionID: m.id, PlacingSince: m.since})
		}
	})
}

func (h *smHarness) placed(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doPlaced(t, i, smDraw(t, "orderId", smOrderIDs), h.now(t, m))
}

func (h *smHarness) doPlaced(t *rapid.T, i int, order smArg, now time.Time) {
	m := h.model[i]
	at := smUTC(now)
	label, want := m.requireState(cs.StatePlacing)
	if want == nil && !order.ok {
		label, want = "invalid", shared.ErrValidation
	}
	h.exec(t, i, "placed", label, want, h.real[i].RecordPlaced(order.v, now), func() {
		m.closeAs(cs.StateCompleted, at)
		m.orderID = order.v
		m.pending = append(m.pending, cs.CheckoutCompleted{Header: m.header(at), SessionID: m.id, OrderID: order.v,
			ShopperID: "shopper-1", CartID: "cart-1", AuthorizationID: m.authID, Currency: "USD", TotalMinor: 2100, Groups: smGroups()})
	})
}

func (h *smHarness) requote(t *rapid.T) {
	i, _, m := h.pick(t)
	offers, ok := smOffers(t)
	h.doRequote(t, i, offers, ok, h.now(t, m))
}

func (h *smHarness) doRequote(t *rapid.T, i int, offers []cs.RequotedOffer, ok bool, now time.Time) {
	m := h.model[i]
	at := smUTC(now)
	label, want := m.requireState(cs.StatePlacing)
	if want == nil && !ok {
		label, want = "invalid", shared.ErrValidation
	}
	var kept []cs.RequotedOffer
	if len(offers) > 0 {
		kept = append(kept, offers...)
	}
	err := h.real[i].RecordRequoteRequired(offers, now)
	for j := range offers {
		offers[j].OfferID = "scribbled" // the session and its event keep their own copy
	}
	h.exec(t, i, "requote", label, want, err, func() {
		m.closeAs(cs.StateRequoteRequired, at)
		m.requoted = kept
		m.voidOwed = m.authID
		m.pending = append(m.pending, cs.CheckoutRequoteRequired{Header: m.header(at), SessionID: m.id, RequotedOffers: kept})
	})
}

func (h *smHarness) fail(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doFail(t, i, smDraw(t, "code", smCodes), h.now(t, m))
}

func (h *smHarness) doFail(t *rapid.T, i int, code smArg, now time.Time) {
	m := h.model[i]
	at := smUTC(now)
	label, want := m.requireState(cs.StatePlacing)
	if want == nil && !code.ok {
		label, want = "invalid", shared.ErrValidation
	}
	h.exec(t, i, "fail", label, want, h.real[i].RecordFailure(code.v, now), func() {
		m.closeAs(cs.StateFailed, at)
		m.failure = code.v
		m.voidOwed = m.authID
		m.pending = append(m.pending, cs.CheckoutFailed{Header: m.header(at), SessionID: m.id, Code: code.v})
	})
}

func (h *smHarness) expire(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doExpire(t, i, h.now(t, m))
}

func (h *smHarness) doExpire(t *rapid.T, i int, now time.Time) {
	m := h.model[i]
	at := smUTC(now)
	label, want := m.requireState(cs.StateOpen, cs.StateDeclined)
	if want == nil && at.Before(m.qe) {
		label, want = "early", shared.ErrValidation
	}
	h.exec(t, i, "expire", label, want, h.real[i].ExpireSession(now), func() {
		m.closeAs(cs.StateExpired, at)
		m.pending = append(m.pending, cs.CheckoutSessionExpired{Header: m.header(at), SessionID: m.id})
	})
}

func (h *smHarness) void(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doVoid(t, i, h.now(t, m))
}

func (h *smHarness) doVoid(t *rapid.T, i int, now time.Time) {
	m := h.model[i]
	label, want := "", error(nil)
	if m.voidOwed == "" {
		label, want = "none", shared.ErrIllegalTransition
	}
	h.exec(t, i, "void", label, want, h.real[i].VoidCompleted(now), func() {
		m.touch(smUTC(now))
		m.voidOwed = ""
	})
}

func (h *smHarness) alert(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doAlert(t, i, h.now(t, m))
}

func (h *smHarness) doAlert(t *rapid.T, i int, now time.Time) {
	m := h.model[i]
	label, want := m.requireState(cs.StatePlacing)
	h.exec(t, i, "alert", label, want, h.real[i].MarkInDoubtAlerted(now), func() {
		m.touch(smUTC(now))
		m.alertedAt = smUTC(now)
	})
}

func (h *smHarness) purge(t *rapid.T) {
	i, _, m := h.pick(t)
	h.doPurge(t, i, h.now(t, m))
}

func (h *smHarness) doPurge(t *rapid.T, i int, now time.Time) {
	m := h.model[i]
	at := smUTC(now)
	label, want := "", error(nil)
	switch {
	case !smClosed[m.state]:
		label, want = "open", shared.ErrIllegalTransition
	case m.body == nil:
		label, want = "none", shared.ErrIllegalTransition
	case at.Before(m.terminalAt.Add(24 * time.Hour)):
		label, want = "early", shared.ErrIllegalTransition
	}
	h.exec(t, i, "purge", label, want, h.real[i].PurgePlacement(now), func() {
		m.touch(at)
		m.body, m.since = nil, time.Time{}
	})
}
