package usecases

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/IQVO/checkout/internal/domain/checkoutsession"
)

// ResolveInDoubtPlacements is the policy ResolveInDoubtPlacements: re-send the
// stored body with the same Idempotency-Key (customer-ordering replays its
// first response), with backoff, until a definitive answer. Timeline (decision
// H6): alert at 20 h, one last try and then give up and void at 22 h, both
// before customer-payments' 24 h backstop. The void is idempotent, so a race
// with that backstop is harmless.
type ResolveInDoubtPlacements struct{ Deps }

// Execute handles up to limit PLACING sessions that are due and returns how
// many it looked at.
func (u ResolveInDoubtPlacements) Execute(ctx context.Context, limit int) (int, error) {
	list, err := u.Sessions.ListPlacingDue(ctx, u.now(), limit)
	if err != nil {
		return 0, err
	}
	return u.sweep(ctx, "resolve-in-doubt-placements", list, func(s *checkoutsession.CheckoutSession) error {
		return u.resolve(ctx, s)
	})
}

func (u ResolveInDoubtPlacements) resolve(ctx context.Context, s *checkoutsession.CheckoutSession) error {
	if s.AlertDue(u.now()) {
		u.alert(ctx, "placement-in-doubt-20h", string(s.ID()), fmt.Sprintf("in doubt for %s", s.InDoubtFor(u.now()).Round(time.Minute)))
		marked, err := u.mutate(ctx, s.ID(), func(s *checkoutsession.CheckoutSession) error { return s.MarkInDoubtAlerted(u.now()) })
		if err != nil {
			return err
		}
		s = marked
	}
	out, placeErr := u.Placer.Place(ctx, string(s.ID()), s.Placement().RequestBody)
	if placeErr != nil && s.GiveUpDue(u.now()) {
		return u.giveUp(ctx, s.ID())
	}
	_, err := u.settlePlacement(ctx, s.ID(), out, placeErr)
	switch {
	case err == nil, errors.Is(err, checkoutsession.ErrUpstreamInvalidAnswer):
		return nil // settled (an invalid requote is FAILED and voided, ADR 0013)
	case superseded(err), isNotFound(err):
		return err
	}
	return u.unrecorded(ctx, s, err)
}

// unrecorded handles a definitive answer this side could not record (ADR
// 0013): the outcome stays unknown, so the session keeps the semantic lock
// with the in-doubt backoff and, at 22 h, is given up and voided like any
// other unresolved placement. The cause is returned so the sweep logs and
// counts it; a give-up that succeeded settles the session (nil).
func (u ResolveInDoubtPlacements) unrecorded(ctx context.Context, s *checkoutsession.CheckoutSession, cause error) error {
	if s.GiveUpDue(u.now()) {
		if err := u.giveUp(ctx, s.ID()); err != nil {
			return errors.Join(cause, err)
		}
		return nil
	}
	if _, err := u.mutate(ctx, s.ID(), func(s *checkoutsession.CheckoutSession) error { return s.RecordPlacementInDoubt(u.now()) }); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// giveUp ends a placement that stayed unresolved for 22 h: FAILED with the
// void owed, then the void.
func (u ResolveInDoubtPlacements) giveUp(ctx context.Context, id checkoutsession.ID) error {
	_, err := u.mutate(ctx, id, func(s *checkoutsession.CheckoutSession) error { return s.RecordFailure(failureUnresolved, u.now()) })
	if err != nil {
		return err
	}
	u.alert(ctx, "placement-given-up-22h", string(id), "no definitive answer from customer-ordering; the authorization is being voided")
	u.settleVoid(ctx, id)
	return nil
}
