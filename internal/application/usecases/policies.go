package usecases

import (
	"context"
	"errors"

	"github.com/IQVO/checkout/internal/application/errdesc"

	"github.com/IQVO/checkout/internal/domain/checkoutsession"
)

// sweep runs step for every session of a scan and returns how many it
// handled. A session that another actor moved on or deleted since the scan is
// skipped (a second sweep is harmless). Any other per-session failure never
// stops the sweep (ADR 0013): it is logged, counted on the policy-failure
// metric and the sweep goes on with the next session, so one session the
// policy cannot settle never holds the ones behind it. Only a cancelled
// context stops it.
func (d Deps) sweep(ctx context.Context, policy string, sessions []*checkoutsession.CheckoutSession, step func(s *checkoutsession.CheckoutSession) error) (int, error) {
	handled := 0
	for _, s := range sessions {
		if err := ctx.Err(); err != nil {
			return handled, err
		}
		err := step(s)
		switch {
		case err == nil:
			handled++
		case superseded(err), isNotFound(err):
		default:
			d.warn(ctx, "a policy could not settle a session; the sweep goes on", "policy", policy, "sessionId", string(s.ID()), "error", errdesc.Safe(err))
			d.metrics().PolicyStepFailed(ctx, policy)
		}
	}
	return handled, nil
}

// ExpireOnQuoteExpiry is the policy ExpireOnQuoteExpiry (decision H1): an OPEN
// or DECLINED session expires with its price quote.
type ExpireOnQuoteExpiry struct{ Deps }

// Execute expires up to limit sessions and returns how many.
func (u ExpireOnQuoteExpiry) Execute(ctx context.Context, limit int) (int, error) {
	list, err := u.Sessions.ListExpirable(ctx, u.now(), limit)
	if err != nil {
		return 0, err
	}
	return u.sweep(ctx, "expire-on-quote-expiry", list, func(s *checkoutsession.CheckoutSession) error {
		_, err := u.mutate(ctx, s.ID(), func(s *checkoutsession.CheckoutSession) error { return s.ExpireSession(u.now()) })
		return err
	})
}

// ResolveStuckAuthorizations is the policy ResolveStuckAuthorizations
// (decision H4): an AUTHORIZING session older than 2 minutes re-calls
// AuthorizePayment with the SAME key, which yields the true outcome, and the
// saga carries on from there. A mismatching authorization is an outcome, not a
// failure: the session is saved DECLINED with the void owed and the void is
// tried, so the session counts as handled and the sweep goes on (ADR 0013).
// So does an invalid requote of the place-order step that follows (FAILED,
// voided).
type ResolveStuckAuthorizations struct{ Deps }

// Execute resolves up to limit sessions and returns how many it handled.
func (u ResolveStuckAuthorizations) Execute(ctx context.Context, limit int) (int, error) {
	list, err := u.Sessions.ListStuckAuthorizing(ctx, u.now().Add(-checkoutsession.StuckAuthorizationAfter), limit)
	if err != nil {
		return 0, err
	}
	return u.sweep(ctx, "resolve-stuck-authorizations", list, func(s *checkoutsession.CheckoutSession) error {
		_, err := u.authorize(ctx, s)
		if errors.Is(err, checkoutsession.ErrAuthorizationMismatch) || errors.Is(err, checkoutsession.ErrUpstreamInvalidAnswer) {
			return nil
		}
		return err
	})
}

// RetryOwedVoids is the policy RetryOwedVoids (decision H5): every minute until
// the void of each owed authorization succeeds.
type RetryOwedVoids struct{ Deps }

// Execute retries up to limit owed voids and returns how many succeeded.
func (u RetryOwedVoids) Execute(ctx context.Context, limit int) (int, error) {
	list, err := u.Sessions.ListVoidOwed(ctx, limit)
	if err != nil {
		return 0, err
	}
	done := 0
	for _, s := range list {
		if after := u.settleVoid(ctx, s.ID()); after != nil && after.VoidOwed() == nil {
			done++
		}
	}
	return done, nil
}

// PurgeStoredPlacements is the purge of decision H9: the stored placement
// request is dropped 24 h after a closed state. It raises no event.
type PurgeStoredPlacements struct{ Deps }

// Execute purges up to limit sessions and returns how many.
func (u PurgeStoredPlacements) Execute(ctx context.Context, limit int) (int, error) {
	list, err := u.Sessions.ListPurgeable(ctx, u.now().Add(-checkoutsession.PurgePlacementAfter), limit)
	if err != nil {
		return 0, err
	}
	return u.sweep(ctx, "purge-stored-placements", list, func(s *checkoutsession.CheckoutSession) error {
		_, err := u.mutate(ctx, s.ID(), func(s *checkoutsession.CheckoutSession) error { return s.PurgePlacement(u.now()) })
		return err
	})
}
