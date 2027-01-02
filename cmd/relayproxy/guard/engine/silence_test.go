package engine

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The whole service is compared with its past: what was served, and what was reported.
func TestMissingOutcomes(t *testing.T) {
	steady := func(int) (float64, float64) { return 100, 100 }
	tests := []struct {
		name    string
		before  func(second int) (served, reported float64)
		after   func(second int) (served, reported float64)
		missing bool
	}{
		{"nothing changes", steady, steady, false},
		{"half of them", steady, func(int) (float64, float64) { return 100, 50 }, true},
		{"nearly all", steady, func(int) (float64, float64) { return 100, 3 }, true},
		{"less traffic", steady, func(int) (float64, float64) { return 20, 20 }, false},
		{"a few", steady, func(int) (float64, float64) { return 100, 95 }, false},
		{"the clients ask again", func(int) (float64, float64) { return 20, 100 },
			func(int) (float64, float64) { return 100, 100 }, false},
		{"cached, half of them", func(int) (float64, float64) { return 20, 100 },
			func(int) (float64, float64) { return 20, 50 }, true},
		{"cached, less traffic", func(int) (float64, float64) { return 20, 100 },
			func(int) (float64, float64) { return 4, 20 }, false},
		{"scraped at different times", func(s int) (float64, float64) {
			if s%15 == 0 {
				return 1500, 0
			} else if s%15 == 7 {
				return 0, 1500
			}
			return 0, 0
		}, func(s int) (float64, float64) {
			if s%15 == 0 {
				return 1500, 0
			} else if s%15 == 7 {
				return 0, 1500
			}
			return 0, 0
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, missing := newHealth(Plan{}, MetricPlan{Kind: kindTraffic}), false
			for second := range 120 {
				served, reported := tt.before(second)
				if second >= 60 {
					served, reported = tt.after(second)
				}
				h.observeReports(epoch.Add(time.Duration(second)*time.Second), served, reported)
				if s := h.symptom(); s != "" {
					assert.Contains(t, s, "missing outcomes")
					assert.GreaterOrEqual(t, second, 60)
					missing = true
				}
			}
			assert.Equal(t, tt.missing, missing)
		})
	}
}

// An effect of the release takes about the same time to show up each time. When it does not, twice is not enough.
func TestTwoIncidentsThatAreNotAlike(t *testing.T) {
	tests := []struct {
		name          string
		first, second float64
		want          bool
	}{
		{"the same", 12, 12, true},
		{"about the same", 10, 12, true},
		{"the second is later", 8, 14, false},
		{"the first is later", 14, 8, false},
		{"both at once", 3, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := suspect{cycles: 2, ended: math.Log(0.6), calm: 10 * time.Minute, starts: []start{
				{served: tt.first, quiet: 900, every: math.Inf(1), at: epoch},
				{served: tt.second, quiet: 60, every: 300, at: epoch.Add(2 * time.Minute)},
			}}
			assert.Equal(t, tt.want, s.proven(time.Minute, 1), "chance %f", s.chance())
		})
	}
}
