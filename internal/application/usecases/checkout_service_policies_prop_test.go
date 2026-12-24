package usecases_test

import (
	"errors"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/checkout/internal/application/usecases"
	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
)

// advance drives one drawn session to its next step: confirm it, let a policy find it (moving the
// clock to the policy's boundary first), or open a new one. Every step goes through the checked
// actions, so the deep outcomes (stuck, 20 h alert, 22 h give-up, purge) are reached at 100 checks.
func (h *svHarness) advance(t *rapid.T) {
	if len(h.sessions) == 0 {
		h.open(t)
		return
	}
	m := rapid.SampledFrom(h.sessions).Draw(t, "advance")
	switch {
	case m.voidOwed:
		h.retryVoids(t)
	case m.state == cs.StateOpen || m.state == cs.StateDeclined:
		h.doConfirm(t, m, "tok_1")
	case m.state == cs.StateAuthorizing:
		h.clockTo(m.authSince.Add(2 * time.Minute))
		h.payments.answer[m.id] = rapid.SampledFrom([]svAuth{svAuthOK, svAuthOK, svAuthDecline, svAuthMismatch}).Draw(t, "stuckAnswer")
		h.doStuck(t, false)
	case m.state == cs.StatePlacing:
		h.clockTo(m.since.Add(rapid.SampledFrom([]time.Duration{0, 20 * time.Hour, 22 * time.Hour}).Draw(t, "inDoubtFor")))
		h.clockTo(m.nextAt)
		h.resolveInDoubt(t)
	case m.placement:
		h.clockTo(m.terminalAt.Add(24 * time.Hour))
		h.purge(t)
	default:
		h.open(t)
	}
}

// clockTo moves the clock forward to at (never back).
func (h *svHarness) clockTo(at time.Time) {
	if at.After(h.now()) {
		h.clock.Set(at)
	}
}

func svLimit(t *rapid.T) int { return rapid.SampledFrom([]int{1, 2, 50, 50}).Draw(t, "limit") }

func svClosed(s cs.State) bool {
	return s == cs.StateCompleted || s == cs.StateExpired || s == cs.StateFailed || s == cs.StateRequoteRequired
}

func (h *svHarness) wantSwept(t *rapid.T, policy string, n int, err error, wantN int, wantErr error) {
	if n != wantN || !errors.Is(err, wantErr) {
		t.Fatalf("%s handled %d, %v; model %d, %v", policy, n, err, wantN, wantErr)
	}
	if wantN > 0 {
		h.cov.hit(policy + ":swept")
	}
}

// resolveStuck: every AUTHORIZING session at least 2 min old (oldest first) re-calls
// AuthorizePayment with the SAME key (H4). A mismatch answer is saved (DECLINED, void owed) and an
// invalid requote after it fails the session: both are settled outcomes, so the session counts as
// handled and the sweep goes on with the next one (ADR 0013; it was O2: the mismatch stopped it).
func (h *svHarness) resolveStuck(t *rapid.T) { h.doStuck(t, true) }

func (h *svHarness) doStuck(t *rapid.T, reprogram bool) {
	limit := svLimit(t)
	cutoff := h.now().Add(-2 * time.Minute)
	list := h.due(limit, func(m *svSess) bool { return m.state == cs.StateAuthorizing && !m.authSince.After(cutoff) },
		func(m *svSess) time.Time { return m.authSince })
	for _, m := range list {
		if reprogram && rapid.Bool().Draw(t, "reprogram") {
			h.programFor(t, m.id)
		}
	}
	n, err := usecases.ResolveStuckAuthorizations{Deps: h.deps}.Execute(h.ctx, limit)
	for _, m := range list {
		if _, outcome := h.authorize(m); errors.Is(outcome, cs.ErrAuthorizationMismatch) {
			h.cov.hit("stuck:mismatch")
		}
		h.cov.hit("stuck:resolved")
	}
	h.wantSwept(t, "stuck", n, err, len(list), nil)
}

// resolveInDoubt: every PLACING session that is due (oldest placement first): the 20 h alert once,
// then the stored body again; an unknown outcome at 22 h gives up, fails and voids (H6).
func (h *svHarness) resolveInDoubt(t *rapid.T) {
	limit := svLimit(t)
	now := h.now()
	list := h.due(limit, func(m *svSess) bool { return m.state == cs.StatePlacing && !m.nextAt.After(now) },
		func(m *svSess) time.Time { return m.since })
	for _, m := range list {
		if rapid.Bool().Draw(t, "reprogram") {
			h.programFor(t, m.id)
		}
	}
	n, err := usecases.ResolveInDoubtPlacements{Deps: h.deps}.Execute(h.ctx, limit)
	for _, m := range list {
		inDoubtFor := now.Sub(m.since)
		if !m.alerted && inDoubtFor >= 20*time.Hour {
			h.alertCodes = append(h.alertCodes, "placement-in-doubt-20h")
			h.touch(m)
			m.alerted = true
			h.cov.hit("inDoubt:alert")
		}
		if errors.Is(h.place(m, inDoubtFor >= 22*time.Hour), cs.ErrUpstreamInvalidAnswer) {
			h.cov.hit("inDoubt:invalidRequote") // settled: FAILED and voided, counted as handled
		}
		h.cov.hit("inDoubt:resolved")
	}
	h.wantSwept(t, "inDoubt", n, err, len(list), nil)
}

// expire: every OPEN or DECLINED session whose quote expired (H1), owed void or not.
func (h *svHarness) expire(t *rapid.T) {
	limit := svLimit(t)
	now := h.now()
	list := h.due(limit, func(m *svSess) bool {
		return (m.state == cs.StateOpen || m.state == cs.StateDeclined) && !m.qe.After(now)
	}, func(m *svSess) time.Time { return m.qe })
	n, err := usecases.ExpireOnQuoteExpiry{Deps: h.deps}.Execute(h.ctx, limit)
	for _, m := range list {
		h.closeAs(m, cs.StateExpired)
		h.event(m, "CheckoutSessionExpired")
	}
	h.wantSwept(t, "expire", n, err, len(list), nil)
}

// retryVoids: every owed void (least recently changed first) is tried again; it returns how many
// succeeded.
func (h *svHarness) retryVoids(t *rapid.T) {
	limit := svLimit(t)
	list := h.due(limit, func(m *svSess) bool { return m.voidOwed }, func(m *svSess) time.Time { return m.updatedAt })
	n, err := usecases.RetryOwedVoids{Deps: h.deps}.Execute(h.ctx, limit)
	done := 0
	for _, m := range list {
		if h.settleVoid(m) {
			done++
		}
		h.cov.hit("voids:retried")
	}
	if n != done || err != nil {
		t.Fatalf("RetryOwedVoids = %d, %v; model %d", n, err, done)
	}
}

// purge: the stored placement of a session closed at least 24 h ago is dropped, without an event (H9).
func (h *svHarness) purge(t *rapid.T) {
	limit := svLimit(t)
	cutoff := h.now().Add(-24 * time.Hour)
	list := h.due(limit, func(m *svSess) bool { return svClosed(m.state) && m.placement && !m.terminalAt.After(cutoff) },
		func(m *svSess) time.Time { return m.terminalAt })
	n, err := usecases.PurgeStoredPlacements{Deps: h.deps}.Execute(h.ctx, limit)
	for _, m := range list {
		h.touch(m)
		m.placement, m.since = false, time.Time{}
	}
	h.wantSwept(t, "purge", n, err, len(list), nil)
}
