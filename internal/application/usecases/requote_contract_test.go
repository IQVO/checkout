package usecases_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/IQVO/checkout/internal/adapters/outbound/memory"
	"github.com/IQVO/checkout/internal/application/exchange"
	"github.com/IQVO/checkout/internal/application/ports"
	"github.com/IQVO/checkout/internal/application/usecases"
	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
)

// ADR 0013: a definitive requote whose offer breaks customer-ordering's contract is a terminal
// placement failure, and a policy sweep never stops on one session.

// malformedRequotes are definitive 409 requotes the checkout cannot record (they were PBT.md O1).
func malformedRequotes() map[string]exchange.PlaceOutcome {
	out := map[string]exchange.PlaceOutcome{}
	for name, edit := range map[string]func(*cs.RequotedOffer){
		"missing expiresAt": func(o *cs.RequotedOffer) { o.ExpiresAt = time.Time{} },
		"unknown tier":      func(o *cs.RequotedOffer) { o.Tier = "OVERNIGHT_DRONE" },
		"missing offer id":  func(o *cs.RequotedOffer) { o.OfferID = "" },
	} {
		r := requoteOutcome()
		edit(&r.Offers[0])
		out[name] = r
	}
	return out
}

func TestConfirmWithAMalformedRequoteFailsVoidsAndAnswersUpstreamInvalid(t *testing.T) {
	for name, answer := range malformedRequotes() {
		t.Run(name, func(t *testing.T) { checkMalformedRequoteConfirm(t, answer) })
	}
}

func checkMalformedRequoteConfirm(t *testing.T, answer exchange.PlaceOutcome) {
	t.Helper()
	e := newEnv()
	m := e.metered()
	e.open(t)
	e.placer.Script = []memory.PlaceStep{{Outcome: answer}}
	v, err := e.confirm("sess-1", "tok_1")
	if !errors.Is(err, cs.ErrUpstreamInvalidAnswer) {
		t.Fatalf("confirm error = %v, want ErrUpstreamInvalidAnswer (not a validation error of the shopper)", err)
	}
	if v.State != cs.StateFailed || v.FailureCode != "upstream-invalid-requote" || len(v.RequotedOffers) != 0 {
		t.Fatalf("view %+v: want FAILED upstream-invalid-requote without requoted offers", v)
	}
	if !equalStrings(e.payments.VoidKeys, []string{"sess-1:void"}) || !equalStrings(e.payments.Voided, []string{"auth-sess-1:auth:0"}) {
		t.Fatalf("void keys %v voided %v: the authorization is voided at once", e.payments.VoidKeys, e.payments.Voided)
	}
	if !equalStrings(e.eventNames(), []string{"CheckoutOpened", "CheckoutFailed"}) {
		t.Fatalf("events %v", e.eventNames())
	}
	if ev := e.store.Outbox().Events()[1].(cs.CheckoutFailed); ev.Code != "upstream-invalid-requote" || ev.SessionID != "sess-1" {
		t.Fatalf("CheckoutFailed %+v", ev)
	}
	if !equalStrings(e.alerts.Codes(), []string{"upstream-invalid-requote"}) {
		t.Fatalf("alerts %v", e.alerts.Codes())
	}
	stored, _ := e.deps.Sessions.Get(bg, "sess-1")
	if stored.State() != cs.StateFailed || stored.VoidOwed() != nil || v.Version != stored.Version() {
		t.Fatalf("stored %s owed %v version %d, answered version %d", stored.State(), stored.VoidOwed(), stored.Version(), v.Version)
	}
	wantCalls(t, m, "failed/upstream-invalid-requote")
}

func TestMalformedRequoteWithAFailingVoidKeepsTheVoidOwed(t *testing.T) {
	e := newEnv()
	e.open(t)
	e.payments.VoidErr = ports.ErrPaymentsUnavailable
	e.placer.Script = []memory.PlaceStep{{Outcome: malformedRequotes()["missing expiresAt"]}}
	v, err := e.confirm("sess-1", "tok_1")
	if !errors.Is(err, cs.ErrUpstreamInvalidAnswer) || v.State != cs.StateFailed {
		t.Fatalf("view %+v err %v", v, err)
	}
	owed, _ := e.deps.Sessions.ListVoidOwed(bg, 10)
	if len(owed) != 1 || owed[0].VoidOwed().AuthorizationID != "auth-sess-1:auth:0" {
		t.Fatalf("owed %v: a failed void stays owed for RetryOwedVoids", owed)
	}
	e.payments.VoidErr = nil
	if n, err := (usecases.RetryOwedVoids{Deps: e.deps}).Execute(bg, 10); err != nil || n != 1 {
		t.Fatalf("RetryOwedVoids = %d, %v", n, err)
	}
}

// A session left PLACING by a malformed requote before ADR 0013 (or one whose first answer was
// unknown) is failed and voided by the resolver's next pass, which counts it as handled.
func TestResolverFailsAndVoidsAPlacementAnsweredWithAMalformedRequote(t *testing.T) {
	e := newEnv()
	inDoubt(t, e)
	e.clock.Advance(time.Minute)
	e.placer.Script = []memory.PlaceStep{{Outcome: malformedRequotes()["unknown tier"]}}
	n, err := usecases.ResolveInDoubtPlacements{Deps: e.deps}.Execute(bg, 10)
	if err != nil || n != 1 {
		t.Fatalf("resolver = %d, %v; want 1 handled", n, err)
	}
	if v := e.get(t, "sess-1"); v.State != cs.StateFailed || v.FailureCode != "upstream-invalid-requote" {
		t.Fatalf("view %+v", v)
	}
	if !equalStrings(e.payments.Voided, []string{"auth-sess-1:auth:0"}) || !equalStrings(e.alerts.Codes(), []string{"upstream-invalid-requote"}) {
		t.Fatalf("voided %v alerts %v", e.payments.Voided, e.alerts.Codes())
	}
	if n, _ := (usecases.ResolveInDoubtPlacements{Deps: e.deps}).Execute(bg, 10); n != 0 || len(e.placer.Calls) != 2 {
		t.Fatalf("a FAILED session is not resolved again: handled %d, %d place calls", n, len(e.placer.Calls))
	}
}

// twoPlacing opens and confirms two sessions whose placement stays unknown (sess-1 then sess-2).
func twoPlacing(t *testing.T, e *env) {
	t.Helper()
	e.placer.Fail = ports.ErrOrderingUnavailable
	for i, key := range []string{"key-1", "key-2"} {
		if _, err := (usecases.OpenSession{Deps: e.deps}).Execute(bg, usecases.OpenCommand{
			RequestKey: key, CartID: "cart-1", ShopperID: "shopper-1", ShipToAddressID: "addr-1",
		}); err != nil {
			t.Fatal(err)
		}
		if v, err := e.confirm(svID(i+1), "tok_1"); err != nil || v.State != cs.StatePlacing {
			t.Fatalf("setup %s: %+v %v", svID(i+1), v, err)
		}
	}
	e.placer.Fail = nil
}

// unrecordable is a definitive answer the domain refuses (a placed order without a valid id).
var unrecordable = memory.PlaceStep{Outcome: exchange.PlaceOutcome{Kind: exchange.OutcomePlaced, OrderID: "not an id"}}

func TestResolverSweepGoesOnPastASessionItCannotSettle(t *testing.T) {
	e := newEnv()
	m := e.metered()
	twoPlacing(t, e)
	e.clock.Advance(time.Minute)
	e.placer.Script = []memory.PlaceStep{unrecordable, {}}
	e.placer.Script[1] = memory.PlaceStep{Outcome: exchange.PlaceOutcome{Kind: exchange.OutcomePlaced, OrderID: "order-sess-2"}}
	n, err := usecases.ResolveInDoubtPlacements{Deps: e.deps}.Execute(bg, 10)
	if err != nil || n != 1 {
		t.Fatalf("resolver = %d, %v; want sess-2 handled and no error", n, err)
	}
	if v := e.get(t, "sess-2"); v.State != cs.StateCompleted {
		t.Fatalf("sess-2 %s: the session behind a failing one is resolved in the same pass", v.State)
	}
	s1, _ := e.deps.Sessions.Get(bg, "sess-1")
	if s1.State() != cs.StatePlacing || !s1.NextAttemptAt().After(e.clock.Now()) || s1.PlacementAttempts() != 2 {
		t.Fatalf("sess-1 %s next %v attempts %d: an unrecordable answer keeps the lock with the backoff",
			s1.State(), s1.NextAttemptAt(), s1.PlacementAttempts())
	}
	wantCalls(t, m, "in-doubt/placement-in-doubt", "in-doubt/placement-in-doubt", "policy-failed/resolve-in-doubt-placements")
	if n, _ := (usecases.ResolveInDoubtPlacements{Deps: e.deps}).Execute(bg, 10); n != 0 {
		t.Fatalf("sess-1 is backed off, yet handled %d", n)
	}
}

func TestResolverGivesUpAt22HoursOnASessionItCannotSettle(t *testing.T) {
	e := newEnv()
	inDoubt(t, e)
	e.clock.Advance(22*time.Hour + time.Minute)
	e.placer.Script = []memory.PlaceStep{unrecordable}
	n, err := usecases.ResolveInDoubtPlacements{Deps: e.deps}.Execute(bg, 10)
	if err != nil || n != 1 {
		t.Fatalf("resolver = %d, %v; a give-up settles the session", n, err)
	}
	if v := e.get(t, "sess-1"); v.State != cs.StateFailed || v.FailureCode != "placement-unresolved" {
		t.Fatalf("view %+v", v)
	}
	if !equalStrings(e.payments.Voided, []string{"auth-sess-1:auth:0"}) {
		t.Fatalf("voided %v", e.payments.Voided)
	}
}

func TestResolveStuckAuthorizationsGoesOnPastAMismatch(t *testing.T) {
	e := newEnv()
	m := e.metered()
	e.payments.AuthErr = ports.ErrPaymentsUnavailable
	for i, key := range []string{"key-1", "key-2"} {
		if _, err := (usecases.OpenSession{Deps: e.deps}).Execute(bg, usecases.OpenCommand{
			RequestKey: key, CartID: "cart-1", ShopperID: "shopper-1", ShipToAddressID: "addr-1",
		}); err != nil {
			t.Fatal(err)
		}
		if v, _ := e.confirm(svID(i+1), "tok_1"); v.State != cs.StateAuthorizing {
			t.Fatalf("setup %+v", v)
		}
	}
	e.payments.AuthErr = nil
	e.payments.Script = []memory.AuthStep{{Mutate: func(a *exchange.Authorization) { a.TotalMinor++ }}}
	e.clock.Advance(2 * time.Minute)
	n, err := usecases.ResolveStuckAuthorizations{Deps: e.deps}.Execute(bg, 10)
	if err != nil || n != 2 {
		t.Fatalf("stuck resolver = %d, %v; a mismatch is a settled outcome, the sweep goes on (O2)", n, err)
	}
	if v := e.get(t, "sess-1"); v.State != cs.StateDeclined {
		t.Fatalf("sess-1 %s", v.State)
	}
	if v := e.get(t, "sess-2"); v.State != cs.StateCompleted {
		t.Fatalf("sess-2 %s: the session behind the mismatch is resolved in the same pass", v.State)
	}
	if !equalStrings(e.payments.Voided, []string{"auth-sess-1:auth:0"}) {
		t.Fatalf("voided %v", e.payments.Voided)
	}
	wantCalls(t, m, "in-doubt/authorization-unknown", "in-doubt/authorization-unknown")
}

func TestResolveStuckAuthorizationsCountsAnInvalidRequoteAsHandled(t *testing.T) {
	e := newEnv()
	e.open(t)
	e.payments.Script = []memory.AuthStep{{Err: ports.ErrPaymentsUnavailable}}
	if v, _ := e.confirm("sess-1", "tok_1"); v.State != cs.StateAuthorizing {
		t.Fatalf("setup %+v", v)
	}
	e.placer.Script = []memory.PlaceStep{{Outcome: malformedRequotes()["missing expiresAt"]}}
	e.clock.Advance(2 * time.Minute)
	n, err := usecases.ResolveStuckAuthorizations{Deps: e.deps}.Execute(bg, 10)
	if err != nil || n != 1 {
		t.Fatalf("stuck resolver = %d, %v", n, err)
	}
	if v := e.get(t, "sess-1"); v.State != cs.StateFailed || v.FailureCode != "upstream-invalid-requote" {
		t.Fatalf("view %+v", v)
	}
}

func TestASweepStopsOnlyOnACancelledContext(t *testing.T) {
	e := newEnv()
	e.open(t)
	e.clock.Advance(16 * time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n, err := usecases.ExpireOnQuoteExpiry{Deps: e.deps}.Execute(ctx, 10)
	if !errors.Is(err, context.Canceled) || n != 0 {
		t.Fatalf("expire on a cancelled context = %d, %v", n, err)
	}
	if v := e.get(t, "sess-1"); v.State != cs.StateOpen {
		t.Fatalf("state %s: nothing runs after the cancel", v.State)
	}
	if n, err := (usecases.ExpireOnQuoteExpiry{Deps: e.deps}).Execute(bg, 10); err != nil || n != 1 {
		t.Fatalf("expire = %d, %v", n, err)
	}
}
