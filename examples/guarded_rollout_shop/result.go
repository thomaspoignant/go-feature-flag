package main

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"time"
)

const (
	policyGuard = "guard"
	policyClock = "clock"
	policyAlert = "alert"

	alertRate    = 0.05
	alertWindow  = 10 // seconds
	alertFor     = 60 // seconds above the threshold before somebody is called
	personDelay  = 5 * 60
	tail         = 15 // seconds at the end of the clock-only release that are projected
	alertHorizon = 3600
	projection   = 10 * 60
)

// Result is what a release did to the users, from the log of the gateway.
type Result struct {
	Policy   string   `json:"policy"`
	Scenario Scenario `json:"scenario"`
	Outcome  string   `json:"outcome"`
	Error    string   `json:"error,omitempty"`

	Harmed         bool       `json:"harmed"` // at least one request suffered from the fault
	FirstHarm      *time.Time `json:"firstHarm,omitempty"`
	LastHarm       *time.Time `json:"lastHarm,omitempty"`
	HarmSeconds    float64    `json:"harmSeconds"`
	StillHarming   bool       `json:"stillHarming"` // the harm goes on at the end of the observation
	HarmedRequests int        `json:"harmedRequests"`
	// Projected is the number of harmed requests 10 minutes after the start of the release. When nothing stops the harm
	// before the end of the observation, it goes on like in its last seconds.
	Projected   int     `json:"projected"`
	HarmedUsers int     `json:"harmedUsers"`
	Exposed     float64 `json:"exposed"` // share of the active users who got the new variation
	// Detection is the time between the first harmed request and the rollback in the flag file.
	Detection    float64 `json:"detection,omitempty"`
	MaxPercent   float64 `json:"maxPercentage"`
	Seconds      float64 `json:"seconds"` // duration of the release
	Requests     int     `json:"requests"`
	NotEvaluated int     `json:"notEvaluated"` // the flag could not be evaluated
	Reason       string  `json:"reason,omitempty"`

	Timeline  []snapshot             `json:"timeline,omitempty"`
	Decisions map[string]relayStatus `json:"decisions,omitempty"`
}

func readTruth(path string) ([]truth, error) {
	f, err := os.Open(path) //nolint:gosec // our file
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []truth
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var t truth
		if json.Unmarshal(lines.Bytes(), &t) == nil {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b truth) int { return int(a.At - b.At) })
	return out, lines.Err()
}

// measure fills the result with the requests made from the start of the release.
func (r *Result) measure(all []truth, from time.Time) {
	users, exposed, harmed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var first, last int64
	end := int64(0)
	for _, t := range all {
		end = max(end, t.At)
		if t.At < from.UnixMilli() {
			continue
		}
		r.Requests++
		users[t.User] = true
		if t.NoFlag {
			r.NotEvaluated++
		}
		if t.Variation == variationNew {
			exposed[t.User] = true
		}
		if t.Harm == "" {
			continue
		}
		harmed[t.User] = true
		r.HarmedRequests++
		if first == 0 {
			first = t.At
		}
		last = max(last, t.At+t.Duration)
	}
	r.HarmedUsers = len(harmed)
	r.Exposed = float64(len(exposed)) / float64(max(1, len(users)))
	if first == 0 {
		return
	}
	r.Harmed = true
	firstAt, lastAt := time.UnixMilli(first), time.UnixMilli(last)
	r.FirstHarm, r.LastHarm = &firstAt, &lastAt
	r.HarmSeconds = lastAt.Sub(firstAt).Seconds()
	r.StillHarming = end-last < 3*time.Second.Milliseconds()
	r.Projected = r.HarmedRequests
	if r.StillHarming {
		r.Projected = max(r.HarmedRequests, harmedBefore(timeline(all, from), projection))
	}
}

// measureTimeline reads the decisions in the history of the flag file.
func (r *Result) measureTimeline(all []snapshot, started time.Time) {
	r.Timeline = all
	r.Outcome = "unfinished"
	for _, s := range all {
		r.MaxPercent = max(r.MaxPercent, s.Percentage)
		if !s.final() {
			continue
		}
		r.Outcome, r.Reason, r.Seconds = s.Status, s.Reason, s.At.Sub(started).Seconds()
		if s.Status == statusRolledBack && r.FirstHarm != nil {
			r.Detection = s.At.Sub(*r.FirstHarm).Seconds()
		}
		return
	}
}

type second struct{ requests, failures, harmed float64 }

// timeline counts the requests of each second. What happens after the end of the observation is projected from its last
// seconds.
func timeline(all []truth, from time.Time) []second {
	if len(all) == 0 || all[len(all)-1].At < from.UnixMilli() {
		return nil
	}
	series := make([]second, (all[len(all)-1].At-from.UnixMilli())/1000+1)
	for _, t := range all {
		if t.At < from.UnixMilli() {
			continue
		}
		s := &series[(t.At-from.UnixMilli())/1000]
		s.requests++
		if t.Status >= statusClientGone {
			s.failures++
		}
		if t.Harm != "" {
			s.harmed++
		}
	}
	measured := max(1, len(series)-4) // the clients that are still waiting are not in the log
	series = series[:measured]
	var steady second
	for _, s := range series[max(0, measured-tail):] {
		steady.requests += s.requests / tail
		steady.failures += s.failures / tail
		steady.harmed += s.harmed / tail
	}
	for len(series) < alertHorizon {
		series = append(series, steady)
	}
	return series
}

func harmedBefore(series []second, end int) int {
	total := 0.0
	for _, s := range series[:min(end, len(series))] {
		total += s.harmed
	}
	return int(total + 0.5)
}

// withPerson computes what a fixed threshold and a person would have done with the clock-only release: an alert when more
// than 5% of the checkouts fail for a minute, and a revert five minutes later. Nobody waits for them: what happens after
// the end of the clock-only release is projected.
func withPerson(clock Result, all []truth, from time.Time) Result {
	out := clock
	out.Policy, out.Outcome, out.Timeline = policyAlert, "never alerted", nil
	series := timeline(all, from)
	alert := alertAt(series)
	if alert < 0 {
		return out
	}
	revert := alert + personDelay
	out.Outcome, out.HarmedRequests, out.StillHarming = statusRolledBack, harmedBefore(series, revert), false
	out.Projected = harmedBefore(series, min(revert, projection))
	first := slices.IndexFunc(series, func(s second) bool { return s.harmed > 0 })
	if first >= 0 {
		out.HarmSeconds = float64(revert - first)
		out.Detection = float64(alert - first)
	}
	return out
}

// alertAt returns the second of the alert, or -1.
func alertAt(series []second) int {
	above := 0
	for i := range series {
		var requests, failures float64
		for _, s := range series[max(0, i-alertWindow+1) : i+1] {
			requests += s.requests
			failures += s.failures
		}
		if requests == 0 || failures/requests < alertRate {
			above = 0
			continue
		}
		if above++; above >= alertFor {
			return i
		}
	}
	return -1
}
