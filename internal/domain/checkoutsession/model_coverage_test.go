package checkoutsession_test

import (
	"sort"
	"testing"
)

// modelCoverage counts, across one or more rapid.Check runs, which actions of a model-based
// test ran, which outcomes they produced (accepted, refused with which error) and which model
// states were reached ("test your generators", Hughes section 4). A model test that never
// reaches the interesting states passes without testing anything. A nil *modelCoverage counts
// nothing, so the plain property and its coverage twin share one harness.
type modelCoverage struct {
	declared map[string]bool
	actions  map[string]int
	outcomes map[string]int
	states   map[string]int
}

func newModelCoverage() *modelCoverage {
	return &modelCoverage{declared: map[string]bool{}, actions: map[string]int{}, outcomes: map[string]int{}, states: map[string]int{}}
}

// declare names the actions the harness offers, so require can report one that never ran.
func (c *modelCoverage) declare(names ...string) {
	if c != nil {
		for _, n := range names {
			c.declared[n] = true
		}
	}
}

// ran records that an action ran.
func (c *modelCoverage) ran(action string) {
	if c != nil {
		c.actions[action]++
	}
}

// hit records one outcome of an action (e.g. "add:ok", "add:closed").
func (c *modelCoverage) hit(outcome string) {
	if c != nil {
		c.outcomes[outcome]++
	}
}

// reach records that the model is in a state.
func (c *modelCoverage) reach(state string) {
	if c != nil {
		c.states[state]++
	}
}

// require fails unless every declared action ran, every state in states was reached and
// every outcome in outcomes was produced at least once.
func (c *modelCoverage) require(t *testing.T, states []string, outcomes ...string) {
	t.Helper()
	var missing []string
	for name := range c.declared {
		if c.actions[name] == 0 {
			missing = append(missing, "action "+name)
		}
	}
	for _, s := range states {
		if c.states[s] == 0 {
			missing = append(missing, "state "+s)
		}
	}
	for _, o := range outcomes {
		if c.outcomes[o] == 0 {
			missing = append(missing, "outcome "+o)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("generator never reached %v (actions %v, outcomes %v, states %v)", missing, c.actions, c.outcomes, c.states)
	}
}
