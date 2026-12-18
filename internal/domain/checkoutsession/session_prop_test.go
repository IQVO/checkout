package checkoutsession_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
)

// allowedNext is the documented transition graph: from a state, the states one command may reach
// (staying put is always allowed: a no-op or an in-state update).
var allowedNext = map[cs.State][]cs.State{
	cs.StateOpen:            {cs.StateAuthorizing, cs.StateExpired},
	cs.StateDeclined:        {cs.StateAuthorizing, cs.StateExpired},
	cs.StateAuthorizing:     {cs.StatePlacing, cs.StateDeclined},
	cs.StatePlacing:         {cs.StateCompleted, cs.StateRequoteRequired, cs.StateFailed},
	cs.StateCompleted:       nil,
	cs.StateExpired:         nil,
	cs.StateFailed:          nil,
	cs.StateRequoteRequired: nil,
}

// sessionHarness fires random commands, with plausible and implausible arguments, at a session and
// checks what must hold whatever the order: a refused command changes nothing, a successful one
// follows the transition graph, closed sessions never move, and the money never changes.
type sessionHarness struct {
	s     *cs.CheckoutSession
	total int64
	cur   string
	last  int64
}

func (h *sessionHarness) now(t *rapid.T) time.Time {
	return t0.Add(time.Duration(rapid.IntRange(0, 40).Draw(t, "minute")) * time.Minute)
}

// fire runs one command and checks the before/after relation.
func (h *sessionHarness) fire(t *rapid.T, name string, cmd func() error) {
	before, from := h.s.Snapshot(), h.s.State()
	err := cmd()
	if errors.Is(err, cs.ErrAuthorizationMismatch) {
		// documented exception: the mismatch declines the session and owes the void; the caller saves it
		if h.s.State() != cs.StateDeclined || h.s.VoidOwed() == nil {
			t.Fatalf("authorization mismatch left the session %s with void owed %v", h.s.State(), h.s.VoidOwed())
		}
		return
	}
	if err != nil {
		if after := h.s.Snapshot(); !reflect.DeepEqual(before, after) {
			t.Fatalf("%s refused (%v) but changed the session in state %s", name, err, from)
		}
		return
	}
	to := h.s.State()
	if to == from {
		return
	}
	for _, ok := range allowedNext[from] {
		if ok == to {
			return
		}
	}
	t.Fatalf("%s moved the session %s -> %s, which is not an allowed transition", name, from, to)
}

func (h *sessionHarness) confirm(t *rapid.T) {
	token := rapid.SampledFrom([]string{"tok_1", "", "   "}).Draw(t, "token")
	now := h.now(t)
	h.fire(t, "Confirm", func() error { return h.s.Confirm(token, now) })
}

func (h *sessionHarness) authorize(t *rapid.T) {
	amount := rapid.SampledFrom([]int64{h.total, h.total - 1, h.total + 1}).Draw(t, "amount")
	cur := rapid.SampledFrom([]string{h.cur, "USD"}).Draw(t, "currency")
	now := h.now(t)
	h.fire(t, "RecordAuthorization", func() error {
		return h.s.RecordAuthorization("auth-1", amount, cur, []byte(`{}`), now)
	})
}

func (h *sessionHarness) decline(t *rapid.T) {
	reason := rapid.SampledFrom([]string{"insufficient_funds", ""}).Draw(t, "reason")
	now := h.now(t)
	h.fire(t, "RecordDecline", func() error { return h.s.RecordDecline(reason, now) })
}

func (h *sessionHarness) inDoubt(t *rapid.T) {
	now := h.now(t)
	h.fire(t, "RecordPlacementInDoubt", func() error { return h.s.RecordPlacementInDoubt(now) })
}

func (h *sessionHarness) placed(t *rapid.T) {
	now := h.now(t)
	h.fire(t, "RecordPlaced", func() error { return h.s.RecordPlaced("order-1", now) })
}

func (h *sessionHarness) requote(t *rapid.T) {
	now := h.now(t)
	h.fire(t, "RecordRequoteRequired", func() error { return h.s.RecordRequoteRequired(nil, now) })
}

func (h *sessionHarness) fail(t *rapid.T) {
	now := h.now(t)
	h.fire(t, "RecordFailure", func() error { return h.s.RecordFailure("PLACEMENT_REJECTED", now) })
}

func (h *sessionHarness) expire(t *rapid.T) {
	now := h.now(t)
	h.fire(t, "ExpireSession", func() error { return h.s.ExpireSession(now) })
}

// check holds after every step: the money is the quoted money, the version never goes down, and a
// closed session stays in its state.
func (h *sessionHarness) check(t *rapid.T) {
	if h.s.TotalMinor() != h.total || h.s.Currency() != h.cur {
		t.Fatalf("money changed: %d %s, quoted %d %s", h.s.TotalMinor(), h.s.Currency(), h.total, h.cur)
	}
	if h.s.Version() < h.last {
		t.Fatalf("version went down: %d -> %d", h.last, h.s.Version())
	}
	h.last = h.s.Version()
	if !h.s.State().Valid() {
		t.Fatalf("invalid state %q", h.s.State())
	}
}

// TestCheckoutSessionTransitionsProp: random commands against a freshly opened session never break the
// transition graph, never mutate on refusal, and never touch the quoted total.
func TestCheckoutSessionTransitionsProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := opened(t)
		h := &sessionHarness{s: s, total: s.TotalMinor(), cur: s.Currency(), last: s.Version()}
		rt.Repeat(map[string]func(*rapid.T){
			"confirm": h.confirm, "authorize": h.authorize, "decline": h.decline, "inDoubt": h.inDoubt,
			"placed": h.placed, "requote": h.requote, "fail": h.fail, "expire": h.expire, "": h.check,
		})
	})
}
