package sim

import (
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

// Relays is the guarded policy run by several relay proxies at the same time. They only share the flag file, which each
// of them reads every two seconds.
type Relays struct {
	setup   Setup
	file    engine.State
	engines []*engine.Release
	ticks   int
	probed  time.Time
	metric  string
}

// readEvery is the number of ticks between two reads of the flag file.
const readEvery = 2

// NewRelays returns the policy for Setup.Relays controllers.
func NewRelays(setup Setup) *Relays {
	r := &Relays{setup: setup.WithDefaults()}
	r.file.Status = engine.StatusWatching
	for range max(setup.Relays, 1) {
		r.engines = append(r.engines, engine.NewRelease(r.setup.Plan(), r.file, r.setup.Tick))
	}
	return r
}

// Percentage implements Policy.
func (r *Relays) Percentage() float64 { return r.file.Percentage }

// Tick implements Policy.
func (r *Relays) Tick(at time.Time, t Tick, ok bool) (done, rolledBack bool, reason, metric string) {
	r.ticks++
	if r.setup.Restart > 0 && !r.probed.IsZero() && at.Sub(r.probed) >= r.setup.Restart {
		r.engines[0] = engine.NewRelease(r.setup.Plan(), r.file, r.setup.Tick)
		r.setup.Restart = 0
	}
	if every := r.setup.RestartEvery; every > 0 && at.After(Epoch) && at.Sub(Epoch)%every == 0 {
		r.engines[0] = engine.NewRelease(r.setup.Plan(), r.file, r.setup.Tick)
	}
	for i, e := range r.engines {
		if i == 0 && r.setup.Dies > 0 && !r.probed.IsZero() && at.Sub(r.probed) >= r.setup.Dies {
			continue
		}
		if (r.ticks+i)%readEvery == 0 && !same(e.State(), r.file) {
			e.Commit(r.file)
		}
		d := e.Tick(observation(at.Add(r.setup.Skew*time.Duration(len(r.engines)-1-i)), t, ok))
		if !d.Change {
			continue
		}
		// like the controller: the file wins, except against a rollback
		if same(e.State(), r.file) || (d.Next.Status == engine.StatusRolledBack && !r.file.Status.Final()) {
			r.file = d.Next
			if d.Cause != nil {
				r.metric = d.Cause.Metric
			}
			if d.Next.Status == engine.StatusProbing && r.probed.IsZero() {
				r.probed = at
			}
		}
		e.Commit(r.file)
	}
	return r.file.Status.Final(), r.file.Status == engine.StatusRolledBack, r.file.Reason, r.metric
}

func same(a, b engine.State) bool {
	return a.Status == b.Status && a.Step == b.Step && a.Percentage == b.Percentage && a.Since.Equal(b.Since)
}
