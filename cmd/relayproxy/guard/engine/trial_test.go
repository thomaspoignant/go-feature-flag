package engine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A proof does not need the trial to agree, only an acquittal stops it.
func TestATrialAfterAProof(t *testing.T) {
	second := func(i int) time.Time { return epoch.Add(time.Duration(i) * time.Second) }
	tests := []struct {
		name    string
		kind    Kind
		without float64 // slow requests per second of the whole service without the new variation
		proven  bool
		want    Status
		reason  string
	}{
		{"it does not tell", KindLatency, 1.9, true, StatusRolledBack, "does not show that a few users"},
		{"nor without a proof", KindLatency, 1.9, false, StatusRamping, "not known well enough"},
		{"the same users are still slow", KindLatency, 2.7, true, StatusRamping, "a few users explain"},
		{"the conversions can be late", KindConversion, 1.9, true, StatusRamping, "not known well enough"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Plan{Metrics: []MetricPlan{{Name: "metric", Kind: tt.kind, Delay: time.Second}}}
			r := NewRelease(p, State{Status: StatusProbing, Since: second(100)}, time.Second)
			m := r.monitors[0]
			fill(&m.ledger, 0, 60, 0.3)
			fill(&m.ledger, 60, 41, 2.7)
			fill(&m.ledger, 101, 130, tt.without)
			r.trial = &trial{claim: 0.04, with: window{second(60), second(100)}, proven: tt.proven,
				evidence: Evidence{Counts: Counts{100, 10, 100, 5}}}
			r.inState, r.entered, r.last = r.trialTime(m), second(100), second(230)
			d := Decision{Next: r.state}
			r.judge(second(230), &d)
			assert.Equal(t, tt.want, d.Next.Status)
			assert.Contains(t, d.Next.Reason, tt.reason)
			r.Commit(d.Next)
			if r.acquitted[0] && tt.proven {
				assert.True(t, r.innocent(0, Counts{100, 10, 100, 4}), "the same difference")
				assert.False(t, r.innocent(0, Counts{100, 10, 100, 1}), "it got worse")
			}
		})
	}
}
