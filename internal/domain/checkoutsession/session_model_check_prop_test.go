package checkoutsession_test

import (
	"reflect"
	"time"

	"pgregory.net/rapid"

	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
)

// reopen replaces a drawn slot (or adds a third session) with a freshly opened one.
func (h *smHarness) reopen(t *rapid.T) {
	slot := rapid.IntRange(0, len(h.real)).Draw(t, "slot")
	if slot > 2 {
		slot = 2
	}
	h.open(t, slot)
}

func (h *smHarness) persist(t *rapid.T) {
	i, s, m := h.pick(t)
	s.MarkPersisted()
	m.loaded = m.version
	h.compare(t, i, "MarkPersisted")
}

// pull: PullEvents returns exactly the events the model expects since the last pull, in order,
// and clears them.
func (h *smHarness) pull(t *rapid.T) {
	i, s, m := h.pick(t)
	got := s.PullEvents()
	if !reflect.DeepEqual(got, m.pending) {
		t.Fatalf("session %d events:\n got %+v\nwant %+v", i, got, m.pending)
	}
	if len(got) > 0 {
		h.cov.hit("pull:events")
	}
	m.pending = nil
	if again := s.PullEvents(); again != nil {
		t.Fatalf("a second PullEvents returned %v", again)
	}
	for _, ev := range got { // an event never shares the session's own slices
		switch e := ev.(type) {
		case cs.CheckoutCompleted:
			e.Groups[0].LineNos[0], e.Groups[0].AmountMinor = 9, 0
		case cs.CheckoutRequoteRequired:
			if len(e.RequotedOffers) > 0 {
				e.RequotedOffers[0].OfferID = "scribbled"
			}
		}
	}
	h.compare(t, i, "scribbling over the pulled events")
}

// tick moves the drawn session's clock forward, by a step or to a documented boundary.
func (h *smHarness) tick(t *rapid.T) {
	_, _, m := h.pick(t)
	steps := []time.Duration{time.Microsecond, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 2 * time.Hour, 20 * time.Hour, 24 * time.Hour}
	targets := []time.Time{
		m.clock.Add(rapid.SampledFrom(steps).Draw(t, "step")), m.qe.Add(-time.Microsecond), m.qe, m.nextAt,
		m.authSince.Add(cs.StuckAuthorizationAfter), m.since.Add(20 * time.Hour), m.since.Add(22 * time.Hour),
		m.terminalAt.Add(24*time.Hour - time.Microsecond), m.terminalAt.Add(24 * time.Hour),
	}
	if to := rapid.SampledFrom(targets).Draw(t, "to"); to.After(m.clock) {
		m.clock = to
	}
}

// query checks the read predicates at a probe instant drawn around their documented boundaries.
func (h *smHarness) query(t *rapid.T) {
	i, _, m := h.pick(t)
	probes := []time.Time{
		m.clock, m.qe.Add(-time.Microsecond), m.qe, m.authSince.Add(2*time.Minute - time.Microsecond), m.authSince.Add(2 * time.Minute),
		m.nextAt.Add(-time.Microsecond), m.nextAt, m.since.Add(20*time.Hour - time.Microsecond), m.since.Add(20 * time.Hour),
		m.since.Add(22*time.Hour - time.Microsecond), m.since.Add(22 * time.Hour),
	}
	p := rapid.SampledFrom(probes).Draw(t, "probe")
	if rapid.Bool().Draw(t, "zonedProbe") {
		p = p.In(smZone)
	}
	h.queryAt(t, i, p)
}

func (h *smHarness) queryAt(t *rapid.T, i int, p time.Time) {
	s, m := h.real[i], h.model[i]
	got, want := smQueries(s, p), m.queries(smUTC(p))
	if got != want {
		t.Fatalf("session %d queries at %v: got %+v, want %+v", i, p, got, want)
	}
	h.hitQueries(want)
}

type smQueryView struct {
	Expired, Stuck, Due, AlertDue, GiveUpDue bool
	InDoubtFor                               time.Duration
}

func smQueries(s *cs.CheckoutSession, p time.Time) smQueryView {
	return smQueryView{Expired: s.QuoteExpired(p), Stuck: s.AuthorizationStuck(p), Due: s.ResolutionDue(p),
		AlertDue: s.AlertDue(p), GiveUpDue: s.GiveUpDue(p), InDoubtFor: s.InDoubtFor(p)}
}

// queries is decisions H1/H4/H6: quote expiry, a stuck authorization after 2 min, the resolver's
// due time, the 20 h alert (once) and the 22 h give-up, measured from the start of PLACING.
func (m *mSession) queries(p time.Time) smQueryView {
	v := smQueryView{
		Expired: !p.Before(m.qe),
		Stuck:   m.state == cs.StateAuthorizing && !p.Before(m.authSince.Add(2*time.Minute)),
		Due:     m.state == cs.StatePlacing && !p.Before(m.nextAt),
	}
	if m.state == cs.StatePlacing {
		v.InDoubtFor = p.Sub(m.since)
	}
	v.AlertDue = m.alertedAt.IsZero() && v.InDoubtFor >= 20*time.Hour
	v.GiveUpDue = v.InDoubtFor >= 22*time.Hour
	return v
}

func (h *smHarness) hitQueries(v smQueryView) {
	for name, on := range map[string]bool{"expired": v.Expired, "stuck": v.Stuck, "due": v.Due, "alertDue": v.AlertDue, "giveUpDue": v.GiveUpDue} {
		if on {
			h.cov.hit("query:" + name)
		}
	}
}

// advance runs the next legal happy-path command of the drawn session through the checked helpers.
func (h *smHarness) advance(t *rapid.T) {
	i, _, m := h.pick(t)
	now := h.now(t, m)
	switch m.state {
	case cs.StateOpen, cs.StateDeclined:
		h.advanceOpen(t, i, now)
	case cs.StateAuthorizing:
		h.advanceAuthorizing(t, i, now)
	case cs.StatePlacing:
		h.advancePlacing(t, i, now)
	default:
		h.advanceClosed(t, i)
	}
}

func (h *smHarness) advanceOpen(t *rapid.T, i int, now time.Time) {
	m := h.model[i]
	if m.voidOwed != "" && rapid.IntRange(0, 2).Draw(t, "payVoid") == 0 {
		h.doVoid(t, i, now)
		return
	}
	// sometimes let the quote run out first, to the microsecond before or at its expiry
	jump := rapid.SampledFrom([]time.Duration{-1, -1, -1, -1, -1, -time.Microsecond, 0}).Draw(t, "late")
	if to := m.qe.Add(jump); jump != -1 && to.After(m.clock) {
		m.clock = to
		now = to
	}
	if rapid.IntRange(0, 2).Draw(t, "openStep") < 2 {
		h.doConfirm(t, i, smArg{"tok_1", true}, now)
		return
	}
	h.doExpire(t, i, now)
}

func (h *smHarness) advanceAuthorizing(t *rapid.T, i int, now time.Time) {
	m := h.model[i]
	if rapid.IntRange(0, 2).Draw(t, "probeStuck") == 0 {
		h.queryAt(t, i, m.authSince.Add(2*time.Minute-rapid.SampledFrom([]time.Duration{0, time.Microsecond}).Draw(t, "stuckAt")))
	}
	switch rapid.IntRange(0, 5).Draw(t, "authStep") {
	case 0, 1:
		h.doAuthorize(t, i, smArg{"auth-1", true}, 2100, "USD", []byte(`{"k":1}`), now)
	case 2:
		h.doDecline(t, i, smArg{"insufficient-funds", true}, now)
	case 3:
		h.doAuthorize(t, i, smArg{"auth-2", true}, 2100, "USD", nil, now)
	case 4:
		h.doAuthorize(t, i, smDraw(t, "authId", smAuthIDs), 2100, "USD", []byte(`{"k":2}`), now)
	default:
		h.doAuthorize(t, i, smArg{"auth-2", true}, 2099, "USD", []byte(`{"k":1}`), now)
	}
}

func (h *smHarness) advancePlacing(t *rapid.T, i int, now time.Time) {
	m := h.model[i]
	switch rapid.IntRange(0, 15).Draw(t, "placeStep") {
	case 0, 1, 2, 3, 4:
		h.doInDoubt(t, i, now)
	case 5:
		h.doAlert(t, i, now)
	case 6:
		h.doPlaced(t, i, smArg{"order-1", true}, now)
	case 7, 14:
		offers, ok := smOffers(t)
		h.doRequote(t, i, offers, ok, now)
	case 15:
		h.doPlaced(t, i, smDraw(t, "orderId", smOrderIDs), now)
	case 8:
		h.doFail(t, i, smArg{"PLACEMENT_REJECTED", true}, now)
	case 9:
		h.doFail(t, i, smDraw(t, "code", smCodes), now)
	case 10, 13:
		for m.tries < len(smBackoff) { // a burst of resolver passes up to the backoff cap
			h.doInDoubt(t, i, now)
		}
	default:
		late := m.since.Add(rapid.SampledFrom([]time.Duration{20 * time.Hour, 22 * time.Hour, 22 * time.Hour}).Draw(t, "inDoubtFor"))
		if late.After(m.clock) {
			m.clock = late
		}
		h.queryAt(t, i, late)
	}
}

func (h *smHarness) advanceClosed(t *rapid.T, i int) {
	m := h.model[i]
	switch {
	case m.voidOwed != "":
		h.doVoid(t, i, m.clock)
	case m.body != nil:
		due := m.terminalAt.Add(24*time.Hour - rapid.SampledFrom([]time.Duration{0, 0, time.Microsecond}).Draw(t, "purgeAt"))
		if due.After(m.clock) {
			m.clock = due
		}
		h.doPurge(t, i, m.clock)
	default:
		if rapid.Bool().Draw(t, "purgeNothing") {
			h.doPurge(t, i, m.clock)
		}
		h.open(t, i)
	}
}

// check is the invariant: the state is legal, the version only grows, and every session survives
// Restore(Snapshot()) with every instant re-zoned, while nothing handed out aliases the session.
func (h *smHarness) check(t *rapid.T) {
	for i, m := range h.model {
		h.cov.reach(string(m.state))
		if h.real[i].Version() != m.version || m.version < m.loaded {
			t.Fatalf("session %d: version %d, model version %d (loaded %d)", i, h.real[i].Version(), m.version, m.loaded)
		}
		h.checkGetters(t, i)
		h.checkRestore(t, i)
	}
}

// checkGetters scribbles over everything a getter returns and expects the session unchanged.
func (h *smHarness) checkGetters(t *rapid.T, i int) {
	s := h.real[i]
	s.Lines()[0].Quantity = 42
	g := s.Groups()
	g[0].LineNos[0], g[0].AmountMinor, *g[1].ConsolidationEligible = 9, 0, false
	if p := s.Placement(); p != nil {
		p.RequestBody[0] = 'Z'
	}
	if v := s.VoidOwed(); v != nil {
		v.AuthorizationID = "scribbled"
	}
	if r := s.RequotedOffers(); len(r) > 0 {
		r[0].OfferID = "scribbled"
	}
	h.compare(t, i, "scribbling over the getters")
}

func smRezone(sn *cs.Snapshot) {
	for _, at := range []*time.Time{&sn.QuoteExpiresAt, &sn.AuthorizingSince, &sn.NextAttemptAt, &sn.AlertedAt, &sn.TerminalAt, &sn.CreatedAt, &sn.UpdatedAt} {
		if !at.IsZero() {
			*at = at.In(smZone)
		}
	}
	if sn.Placement != nil {
		sn.Placement.PlacingSince = sn.Placement.PlacingSince.In(smZone)
	}
}

func smScribble(sn *cs.Snapshot) {
	sn.Lines[0].Quantity = 42
	sn.Groups[0].LineNos[0] = 9
	*sn.Groups[1].ConsolidationEligible = false
	if sn.Placement != nil {
		sn.Placement.RequestBody[0] = 'Z'
	}
	if sn.VoidOwed != nil {
		sn.VoidOwed.AuthorizationID = "scribbled"
	}
	if len(sn.Requoted) > 0 {
		sn.Requoted[0].OfferID = "scribbled"
	}
}

func (h *smHarness) checkRestore(t *rapid.T, i int) {
	sn := h.real[i].Snapshot()
	smRezone(&sn)
	r, err := cs.Restore(sn)
	if err != nil {
		t.Fatalf("session %d in %s: Restore refused a state the commands accepted: %v", i, h.model[i].state, err)
	}
	smScribble(&sn)
	want := h.model[i].view()
	want.Loaded = want.Version
	if got := viewOf(r); !reflect.DeepEqual(got, want) {
		t.Fatalf("session %d: Restore(Snapshot()):\n got %+v\nwant %+v", i, got, want)
	}
	if ev := r.PullEvents(); ev != nil {
		t.Fatalf("a restored session has pending events %v", ev)
	}
	h.compare(t, i, "Snapshot")
}
