package main

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// maxLatencies bounds the memory of each step: the percentiles are those of the last requests.
const maxLatencies = 2000

type stepStats struct {
	count, failed int
	statuses      map[int]int
	latencies     []time.Duration
}

type outcome struct{ paid, failed int }

type stats struct {
	mu      sync.Mutex
	since   time.Time
	steps   map[string]*stepStats
	users   map[string]*outcome
	skipped int
}

func newStats() *stats {
	s := &stats{}
	s.reset()
	return s
}

func (s *stats) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.since, s.steps, s.users, s.skipped = time.Now(), map[string]*stepStats{}, map[string]*outcome{}, 0
}

func (s *stats) record(step string, status int, ok bool, latency time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.steps[step]
	if st == nil {
		st = &stepStats{statuses: map[int]int{}}
		s.steps[step] = st
	}
	if len(st.latencies) < maxLatencies {
		st.latencies = append(st.latencies, latency)
	} else {
		st.latencies[st.count%maxLatencies] = latency
	}
	st.count++
	st.statuses[status]++
	if !ok {
		st.failed++
	}
}

func (s *stats) checkout(user string, paid bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.users[user]
	if o == nil {
		o = &outcome{}
		s.users[user] = o
	}
	if paid {
		o.paid++
	} else {
		o.failed++
	}
}

func (s *stats) skip() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.skipped++
}

type stepSummary struct {
	Count    int         `json:"count"`
	Failed   int         `json:"failed"`
	P50ms    int64       `json:"p50Ms"`
	P95ms    int64       `json:"p95Ms"`
	Statuses map[int]int `json:"statuses"`
}

// buyers tells whether a user always has the same experience: with a flag at a percentage, nobody should be in Both.
type buyers struct {
	OnlyPaid   int `json:"onlyPaid"`
	OnlyFailed int `json:"onlyFailed"`
	Both       int `json:"both"`
	CameBack   int `json:"cameBack"`
}

type summary struct {
	Seconds int                    `json:"seconds"`
	Skipped int                    `json:"skippedJourneys"`
	Steps   map[string]stepSummary `json:"steps"`
	Buyers  buyers                 `json:"buyers"`
}

func (s *stats) summary() summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := summary{Seconds: int(time.Since(s.since).Seconds()), Skipped: s.skipped, Steps: map[string]stepSummary{}}
	for name, st := range s.steps {
		sorted := slices.Sorted(slices.Values(st.latencies))
		statuses := make(map[int]int, len(st.statuses))
		for status, n := range st.statuses {
			statuses[status] = n
		}
		out.Steps[name] = stepSummary{
			Count: st.count, Failed: st.failed, Statuses: statuses,
			P50ms: sorted[len(sorted)/2].Milliseconds(), P95ms: sorted[len(sorted)*95/100].Milliseconds(),
		}
	}
	for _, o := range s.users {
		switch {
		case o.failed == 0:
			out.Buyers.OnlyPaid++
		case o.paid == 0:
			out.Buyers.OnlyFailed++
		default:
			out.Buyers.Both++
		}
		if o.paid+o.failed > 1 {
			out.Buyers.CameBack++
		}
	}
	return out
}

func (s *stats) line() string {
	sum := s.summary()
	requests, failed := 0, 0
	for _, st := range sum.Steps {
		requests += st.Count
		failed += st.Failed
	}
	c := sum.Steps["checkout"]
	return fmt.Sprintf("%4ds requests=%d failed=%d | checkouts=%d failed=%d p95=%dms | buyers: paid=%d failed=%d both=%d",
		sum.Seconds, requests, failed, c.Count, c.Failed, c.P95ms,
		sum.Buyers.OnlyPaid, sum.Buyers.OnlyFailed, sum.Buyers.Both)
}
