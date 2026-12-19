package checkoutsession_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
	"github.com/IQVO/checkout/internal/domain/shared"
)

// The model-based test of the CheckoutSession aggregate (fleet rule section 2). The model is a
// plain record per session (state enum, counters, instants, the owed void, the expected pending
// events) written from the package doc and decisions H1-H9, not from the aggregate's code. Every
// public command has an action, drawn with legal AND illegal arguments for the current state; a
// refusal must carry the documented error (errors.Is) and leave every getter and the pending
// events unchanged; an accepted command must produce exactly the getters and the events the model
// predicts. The invariant action restores every session from a re-zoned Snapshot and compares it
// with the model, and scribbles over every slice/pointer a getter or Snapshot hands out.
//
// Several sessions run side by side (each action draws one) with their own clocks, plus an
// `advance` action that runs the next legal happy-path command of the drawn session through the
// same checked helpers: a single session ends quickly (expire, fail, requote are terminal), so
// without it the deep states (6 in-doubt passes, alert, purge) are starved at 100 checks.

var smZone = time.FixedZone("BRT", -3*3600)

// smClosed is the documented set of closed states (ErrSessionClosed).
var smClosed = map[cs.State]bool{
	cs.StateCompleted: true, cs.StateExpired: true, cs.StateFailed: true, cs.StateRequoteRequired: true,
}

// smBackoff is decision H6's resolver backoff, written as a table: 30 s doubling to the 15 min cap.
var smBackoff = []time.Duration{
	30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute,
}

func smBackoffFor(tries int) time.Duration {
	if tries > len(smBackoff) {
		return 15 * time.Minute
	}
	return smBackoff[tries-1]
}

// smUTC is ADR 0002 A3: instants are stored in UTC at microsecond precision.
func smUTC(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC().Truncate(time.Microsecond)
}

func smEligible() *bool { v := true; return &v }

// smInput is the cart every model session opens from: group 1 ships line 1 (2 x ITEM-A, NEXT_DAY),
// group 2 ships line 2 (1 x ITEM-B, CONSOLIDATED with its optional offer fields). Items 1000 + 500,
// delivery 300 + 200, tax 100, total 2100.
func smInput(id cs.ID, quoteExpires time.Time) cs.OpenInput {
	in := validInput()
	in.ID = id
	in.Cart.Groups[1].Tier = cs.TierConsolidated
	in.Cart.Groups[1].ConsolidationEligible = smEligible()
	in.Cart.Groups[1].CapacityBand = cs.BandTight
	in.Quote.ExpiresAt = quoteExpires
	return in
}

// smGroups are the allocations the model expects: base 1300 and 700, tax 100 split 65/35.
func smGroups() []cs.Group {
	return []cs.Group{
		{GroupNo: 1, OfferID: "offer-1", Tier: cs.TierNextDay, LineNos: []int{1}, AmountMinor: 1365},
		{GroupNo: 2, OfferID: "offer-2", Tier: cs.TierConsolidated, LineNos: []int{2}, AmountMinor: 735,
			ConsolidationEligible: smEligible(), CapacityBand: cs.BandTight},
	}
}

func smLines() []cs.Line {
	return []cs.Line{{LineNo: 1, CatalogItemID: "ITEM-A", Quantity: 2}, {LineNo: 2, CatalogItemID: "ITEM-B", Quantity: 1}}
}

// mSession is the model of one session.
type mSession struct {
	id         cs.ID
	qe         time.Time
	clock      time.Time
	state      cs.State
	attempt    int
	token      string
	authSince  time.Time
	authID     string
	orderID    string
	failure    string
	decline    string
	body       []byte // nil = no stored placement
	since      time.Time
	tries      int
	nextAt     time.Time
	alertedAt  time.Time
	voidOwed   string // "" = none (an owed void always names a valid id)
	requoted   []cs.RequotedOffer
	terminalAt time.Time
	updatedAt  time.Time
	version    int64
	loaded     int64
	pending    []shared.Event
}

// sessView is every getter of the aggregate, compared as one value.
type sessView struct {
	ID              cs.ID
	State           cs.State
	CartID          string
	CartVersion     int64
	ShopperID       string
	ShipTo          string
	Lines           []cs.Line
	Groups          []cs.Group
	QuoteID         string
	Currency        string
	Total           int64
	QuoteExpiresAt  time.Time
	AuthID, OrderID string
	Requoted        []cs.RequotedOffer
	Failure         string
	Decline         string
	Attempt         int
	Token           string
	AuthSince       time.Time
	Placement       *cs.StoredPlacement
	Tries           int
	NextAt          time.Time
	AlertedAt       time.Time
	Void            *cs.VoidOwed
	TerminalAt      time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Version, Loaded int64
}

func viewOf(s *cs.CheckoutSession) sessView {
	return sessView{
		ID: s.ID(), State: s.State(), CartID: s.CartID(), CartVersion: s.CartVersion(), ShopperID: s.ShopperID(),
		ShipTo: s.ShipToAddressID(), Lines: s.Lines(), Groups: s.Groups(), QuoteID: s.PriceQuoteID(), Currency: s.Currency(),
		Total: s.TotalMinor(), QuoteExpiresAt: s.QuoteExpiresAt(), AuthID: s.AuthorizationID(), OrderID: s.OrderID(),
		Requoted: s.RequotedOffers(), Failure: s.FailureCode(), Decline: s.DeclineReason(), Attempt: s.AuthAttempt(),
		Token: s.PendingToken(), AuthSince: s.AuthorizingSince(), Placement: s.Placement(), Tries: s.PlacementAttempts(),
		NextAt: s.NextAttemptAt(), AlertedAt: s.AlertedAt(), Void: s.VoidOwed(), TerminalAt: s.TerminalAt(),
		CreatedAt: s.CreatedAt(), UpdatedAt: s.UpdatedAt(), Version: s.Version(), Loaded: s.LoadedVersion(),
	}
}

// view is what the model predicts every getter returns. The identity fields are literals from smInput.
func (m *mSession) view() sessView {
	v := sessView{
		ID: m.id, State: m.state, CartID: "cart-1", CartVersion: 7, ShopperID: "shopper-1", ShipTo: "addr-1",
		Lines: smLines(), Groups: smGroups(), QuoteID: "quote-1", Currency: "USD", Total: 2100, QuoteExpiresAt: smUTC(m.qe),
		AuthID: m.authID, OrderID: m.orderID, Failure: m.failure, Decline: m.decline, Attempt: m.attempt, Token: m.token,
		AuthSince: m.authSince, Tries: m.tries, NextAt: m.nextAt, AlertedAt: m.alertedAt, TerminalAt: m.terminalAt,
		CreatedAt: t0, UpdatedAt: m.updatedAt, Version: m.version, Loaded: m.loaded,
	}
	if len(m.requoted) > 0 {
		v.Requoted = slices.Clone(m.requoted)
	}
	if m.body != nil {
		sum := sha256.Sum256(m.body)
		v.Placement = &cs.StoredPlacement{RequestBody: slices.Clone(m.body), RequestHash: hex.EncodeToString(sum[:]), PlacingSince: m.since}
	}
	if m.voidOwed != "" {
		v.Void = &cs.VoidOwed{AuthorizationID: m.voidOwed}
	}
	return v
}

// touch is "every accepted change bumps the version and stamps the change instant".
func (m *mSession) touch(at time.Time) {
	m.version++
	m.updatedAt = at
}

func (m *mSession) closeAs(to cs.State, at time.Time) {
	m.touch(at)
	m.state = to
	m.terminalAt = at
	m.nextAt = time.Time{}
}

func (m *mSession) declineWith(reason string, at time.Time) {
	m.touch(at)
	m.state = cs.StateDeclined
	m.decline = reason
	m.token = ""
	m.authSince = time.Time{}
	m.pending = append(m.pending, cs.CheckoutDeclined{Header: shared.Header{Version: m.version, At: at}, SessionID: m.id, Reason: reason})
}

func (m *mSession) header(at time.Time) shared.Header {
	return shared.Header{Version: m.version, At: at}
}

// requireState is the documented refusal of a command in the wrong state.
func (m *mSession) requireState(want ...cs.State) (string, error) {
	if slices.Contains(want, m.state) {
		return "", nil
	}
	if smClosed[m.state] {
		return "closed", cs.ErrSessionClosed
	}
	return "illegal", shared.ErrIllegalTransition
}

// smHarness drives several sessions side by side.
type smHarness struct {
	cov    *modelCoverage
	real   []*cs.CheckoutSession
	model  []*mSession
	opened int
}

func (h *smHarness) open(t *rapid.T, slot int) {
	h.opened++
	id := cs.ID(fmt.Sprintf("sess-%d", h.opened))
	qe := t0.Add(rapid.SampledFrom([]time.Duration{3 * time.Minute, 15 * time.Minute}).Draw(t, "quoteTTL"))
	in := smInput(id, qe)
	s, err := cs.Open(in, t0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	*in.Cart.Groups[1].ConsolidationEligible = false // the caller's flag is not the session's
	in.Cart.Groups[0].LineNos[0] = 2
	m := &mSession{id: id, qe: qe, clock: t0, state: cs.StateOpen, updatedAt: t0, version: 1}
	m.pending = []shared.Event{cs.CheckoutOpened{Header: m.header(t0), SessionID: id, CartID: "cart-1", ShopperID: "shopper-1", TotalMinor: 2100}}
	if slot < len(h.real) {
		h.real[slot], h.model[slot] = s, m
	} else {
		h.real, h.model = append(h.real, s), append(h.model, m)
	}
	h.compare(t, slot, "Open")
}

func (h *smHarness) pick(t *rapid.T) (int, *cs.CheckoutSession, *mSession) {
	i := rapid.IntRange(0, len(h.real)-1).Draw(t, "session")
	return i, h.real[i], h.model[i]
}

// now is the drawn session's clock, sometimes in another zone and with sub-microsecond noise.
func (h *smHarness) now(t *rapid.T, m *mSession) time.Time {
	at := m.clock.Add(rapid.SampledFrom([]time.Duration{0, 0, 0, 999}).Draw(t, "noise"))
	if rapid.Bool().Draw(t, "zoned") {
		at = at.In(smZone)
	}
	return at
}

func (h *smHarness) compare(t *rapid.T, i int, after string) {
	if got, want := viewOf(h.real[i]), h.model[i].view(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after %s, session %d:\n got %+v\nwant %+v", after, i, got, want)
	}
}

// exec checks one command against the model's prediction and applies the model change when the
// command is accepted (or is the documented mismatch, which declines and owes the void).
func (h *smHarness) exec(t *rapid.T, i int, cmd, label string, want error, err error, apply func()) {
	switch {
	case want != nil && !errors.Is(err, want):
		t.Fatalf("%s: error = %v, want %v", cmd, err, want)
	case want == nil && err != nil:
		t.Fatalf("%s: unexpected error %v", cmd, err)
	case want == nil, errors.Is(want, cs.ErrAuthorizationMismatch):
		apply()
	}
	if want == nil {
		label = "ok"
	}
	h.cov.hit(cmd + ":" + label)
	h.compare(t, i, cmd)
}

// TestCheckoutSessionModelProp: see the file comment.
func TestCheckoutSessionModelProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { runSessionModel(t, nil) })
}

// TestCheckoutSessionModelPropCoverage is the generator check at rapid's default 100 checks: every
// action ran, every state was reached, and every accepted and refused outcome below was produced.
func TestCheckoutSessionModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	rapid.Check(t, func(t *rapid.T) { runSessionModel(t, cov) })
	t.Logf("outcomes %v", cov.outcomes)
	states := []string{"AUTHORIZING", "DECLINED", "PLACING", "REQUOTE_REQUIRED", "COMPLETED", "EXPIRED", "FAILED"}
	cov.require(t, states, smRequiredOutcomes...)
}

var smRequiredOutcomes = []string{
	"confirm:ok", "confirm:inDoubt", "confirm:closed", "confirm:illegal", "confirm:voidPending", "confirm:invalid",
	"confirm:expired", "authorize:ok", "authorize:mismatch", "authorize:invalid", "authorize:emptyRequest",
	"authorize:illegal", "authorize:closed", "decline:ok", "decline:invalid", "decline:illegal", "inDoubt:ok",
	"inDoubt:cap", "inDoubt:illegal", "placed:ok", "placed:invalid", "placed:closed", "requote:ok", "requote:invalid",
	"fail:ok", "fail:invalid", "expire:ok", "expire:early", "expire:illegal", "void:ok", "void:none", "alert:ok",
	"alert:illegal", "purge:ok", "purge:early", "purge:open", "purge:none", "query:stuck", "query:due",
	"query:alertDue", "query:giveUpDue", "query:expired", "pull:events",
}

func runSessionModel(t *rapid.T, cov *modelCoverage) {
	h := &smHarness{cov: cov}
	h.open(t, 0)
	h.open(t, 1)
	actions := map[string]func(*rapid.T){
		"open": h.reopen, "confirm": h.confirm, "authorize": h.authorize, "decline": h.declineCmd, "inDoubt": h.inDoubt,
		"placed": h.placed, "requote": h.requote, "fail": h.fail, "expire": h.expire, "void": h.void, "alert": h.alert,
		"purge": h.purge, "persist": h.persist, "pull": h.pull, "pull2": h.pull, "query": h.query, "query2": h.query, "tick": h.tick,
		"advance": h.advance, "advance2": h.advance, "advance3": h.advance,
	}
	counted := map[string]func(*rapid.T){"": h.check}
	for name, act := range actions {
		cov.declare(name)
		counted[name] = func(t *rapid.T) { cov.ran(name); act(t) }
	}
	t.Repeat(counted)
}
