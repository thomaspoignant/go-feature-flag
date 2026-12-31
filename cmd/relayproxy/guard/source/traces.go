package source

import (
	"context"
	"hash/maphash"
	"maps"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
)

const (
	// A user who failed is not counted again for failureMemory, and is timed once per timingInterval: the requests of
	// a user are not independent, and one unlucky user must not undo a release. The simulator does the same.
	failureMemory  = time.Minute
	timingInterval = 15 * time.Second

	// identityMemory is how many outcomes tell if the services say who the users are: a new version of one of them may
	// not do it anymore.
	identityMemory = 50

	bucketGrowth = 1.1
	fastest      = 0.001
	slowest      = 60
)

// durationBounds are the bounds of the latency in seconds. They never change, the engine learns from the past ones.
var durationBounds = func() []float64 {
	n := int(math.Ceil(math.Log(slowest/fastest) / math.Log(bucketGrowth)))
	out := make([]float64, n+1)
	for i := range out {
		out[i] = fastest * math.Pow(bucketGrowth, float64(i))
	}
	return out
}()

// TracesOptions tunes the receiver, the zero value uses the defaults.
type TracesOptions struct {
	// Quiet is how long a trace waits for more spans once its outcome is known. It should be longer than the export
	// interval of the SDKs (OTEL_BSP_SCHEDULE_DELAY, 5s by default, 500ms is advised). Default: 1.5s
	Quiet time.Duration
	// MaxAge is how long a trace is waited for. Afterwards it is an exposure without a report. Default: 30s
	MaxAge time.Duration
	// MaxTraces is how many traces a release keeps, each takes a few hundred bytes. Above it the traces are sampled.
	// Default: 100000
	MaxTraces int
	// MaxUsers is how many users are remembered by each metric of a release. Default: 200000
	MaxUsers int
	// MaxBody is the size limit of a request in bytes, compressed or not. Default: 8 MiB
	MaxBody int64
	// Now is the clock. Default: time.Now
	Now func() time.Time
}

func (o TracesOptions) withDefaults() TracesOptions {
	if o.Quiet <= 0 {
		o.Quiet = 1500 * time.Millisecond
	}
	if o.MaxAge <= 0 {
		o.MaxAge = 30 * time.Second
	}
	if o.MaxTraces <= 0 {
		o.MaxTraces = 100_000
	}
	if o.MaxUsers <= 0 {
		o.MaxUsers = 200_000
	}
	if o.MaxBody <= 0 {
		o.MaxBody = 8 << 20
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Traces receives the traces of the services with OTLP/HTTP and shares them between the releases.
//
// A trace belongs to the variation found on the flag evaluations of any of its spans, so an error in a service that
// knows nothing about the flag is attributed to it. A trace that has several variations of the flag is ignored.
//
// Head sampling is fine: it does not depend on the variation. Tail sampling that keeps the errors biases both
// variations in the same way: they stay comparable, but the rates are higher than the real ones.
type Traces struct {
	opts     TracesOptions
	seed     maphash.Seed
	decoding chan struct{}

	mu      sync.RWMutex
	sources map[*traceSource]struct{}
}

// NewTraces creates the receiver.
func NewTraces(opts TracesOptions) *Traces {
	return &Traces{opts: opts.withDefaults(), seed: maphash.MakeSeed(), decoding: make(chan struct{}, maxDecoding),
		sources: map[*traceSource]struct{}{}}
}

// Handler is the OTLP/HTTP endpoint, to serve at POST /v1/traces. It accepts protobuf and JSON, with or without gzip.
// It does not authenticate the clients. The traces only count for the releases of the flagset.
func (t *Traces) Handler(flagset string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.serveHTTP(flagset, w, r) })
}

// Source reads the metrics of the plan that come from the traces. It must be closed to stop following the flag.
func (t *Traces) Source(flagset, flagKey string, p plan.GuardedRollout) guard.Source {
	out := &traceSource{receiver: t, flagset: flagset, flag: flagKey, plan: p, traces: map[traceID]*trace{}}
	for _, m := range p.Metrics {
		if m.Traces != nil {
			out.metrics = append(out.metrics, &traceMetric{name: m.Name, kind: m.Type, Traces: *m.Traces,
				users: map[uint64]time.Time{}})
		}
	}
	out.reset()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sources[out] = struct{}{}
	return out
}

func (t *Traces) receivers(flagset string) []*traceSource {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var out []*traceSource
	for s := range t.sources {
		if s.flagset == flagset {
			out = append(out, s)
		}
	}
	return out
}

// traceMetric is a metric and what it counted since the previous poll.
type traceMetric struct {
	plan.Traces
	name   string
	kind   engine.Kind
	sample engine.Sample
	// identified and anonymous are how many of the last outcomes, about identityMemory, came with a user, and without.
	identified, anonymous float64
	// users are not counted before this time.
	users map[uint64]time.Time
}

// trace is what is known about a trace so far. It has a fixed size, the spans are not kept.
type trace struct {
	first, last time.Time
	variant     string
	user        uint64
	rank        int
	mixed       bool // several variations
	exposed     bool
	reported    bool
	outcomes    []outcome // one per metric
}

type outcome struct {
	seen, failed, converted, decided bool

	duration float64
}

// traceSource assembles the traces for one release.
type traceSource struct {
	receiver *Traces
	flagset  string
	flag     string
	plan     plan.GuardedRollout

	mu      sync.Mutex
	metrics []*traceMetric
	traces  map[traceID]*trace
	// halvings is how many times the share of the traces that are kept has been divided by 2.
	halvings           int
	exposures, reports engine.Exposures
	opened             bool
}

func (s *traceSource) add(now time.Time, spans []span) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range spans {
		if t := s.trace(now, spans[i].trace); t != nil {
			s.merge(t, &spans[i])
		}
	}
}

// trace returns the state of a trace, or nil when it is not in the sample.
func (s *traceSource) trace(now time.Time, id traceID) *trace {
	t, ok := s.traces[id]
	if !ok {
		for s.kept(id) && len(s.traces) >= s.receiver.opts.MaxTraces {
			// The choice depends on the id only: all the spans of a trace are kept, or none, whatever the variation.
			s.halvings++
			maps.DeleteFunc(s.traces, func(id traceID, _ *trace) bool { return !s.kept(id) })
		}
		if !s.kept(id) {
			return nil
		}
		t = &trace{first: now, rank: len(userAttributes), user: maphash.Bytes(s.receiver.seed, id[:]),
			outcomes: make([]outcome, len(s.metrics))}
		s.traces[id] = t
	}
	t.last = now
	return t
}

func (s *traceSource) kept(id traceID) bool {
	return s.halvings == 0 || maphash.Bytes(s.receiver.seed, id[:])>>(64-min(s.halvings, 64)) == 0
}

func (s *traceSource) merge(t *trace, sp *span) {
	s.identify(t, sp.user)
	for _, e := range sp.evaluations {
		if e.flag != s.flag {
			continue
		}
		t.mixed = t.mixed || (t.variant != "" && t.variant != e.variant)
		t.variant = e.variant
		s.identify(t, e.user)
	}
	for i, m := range s.metrics {
		if m.Service != "" && m.Service != sp.service {
			continue
		}
		o := &t.outcomes[i]
		if m.isOutcome(sp) {
			o.seen = true
			o.duration = max(o.duration, sp.duration)
			o.failed = o.failed || sp.failed
		} else if m.Span == "" {
			o.failed = o.failed || sp.failed
		}
		if m.Converted != "" && (sp.name == m.Converted || slices.Contains(sp.events, m.Converted)) {
			o.converted = true
		}
	}
}

func (s *traceSource) identify(t *trace, u identity) {
	if u.rank < t.rank {
		t.rank, t.user = u.rank, maphash.String(s.receiver.seed, u.id)
	}
}

func (m *traceMetric) isOutcome(sp *span) bool {
	switch {
	case m.Span != "":
		return sp.name == m.Span
	case m.Service != "":
		return sp.entry
	}
	return sp.root
}

// Poll implements guard.Source. The metrics are always present: a tick without traces has a sample without outcomes.
func (s *traceSource) Poll(_ context.Context, now time.Time) (engine.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, t := range s.traces {
		expired := now.Sub(t.first) >= s.receiver.opts.MaxAge
		if expired || now.Sub(t.last) >= s.receiver.opts.Quiet {
			s.decide(now, t, expired)
		}
		if expired {
			delete(s.traces, id)
		}
	}
	for _, m := range s.metrics {
		maps.DeleteFunc(m.users, func(_ uint64, until time.Time) bool { return !now.Before(until) })
	}
	if s.halvings > 0 && len(s.traces) < s.receiver.opts.MaxTraces/4 {
		s.halvings--
	}
	out := engine.Observation{At: now, Samples: map[string]engine.Sample{}}
	if s.opened {
		exposures, reports := s.exposures, s.reports
		out.Exposures, out.Reports = &exposures, &reports
		for _, m := range s.metrics {
			cumulate(m.sample.Control.Buckets)
			cumulate(m.sample.Treatment.Buckets)
			if m.anonymous > m.identified {
				m.sample.Users = nil // the few users who are known do not represent the others
			}
			out.Samples[m.name] = m.sample
		}
	}
	s.opened = true
	s.reset()
	return out, nil
}

// Close implements guard.Source.
func (s *traceSource) Close() {
	s.receiver.mu.Lock()
	defer s.receiver.mu.Unlock()
	delete(s.receiver.sources, s)
}

func (s *traceSource) reset() {
	s.exposures, s.reports = engine.Exposures{}, engine.Exposures{}
	for _, m := range s.metrics {
		m.sample = engine.Sample{}
		if m.kind != engine.KindErrors {
			m.sample.Users = []engine.Outcome{}
		}
		if m.kind == engine.KindLatency {
			m.sample.Bounds = slices.Clone(durationBounds)
			m.sample.Control.Buckets = make([]float64, len(durationBounds))
			m.sample.Treatment.Buckets = make([]float64, len(durationBounds))
		}
	}
}

// decide counts a trace that is quiet or expired.
//
// A failure is not counted before the others, although it is known earlier: right after a step the first outcomes of
// the new variation would only be failures.
func (s *traceSource) decide(now time.Time, t *trace, expired bool) {
	if t.mixed || (t.variant != s.plan.From && t.variant != s.plan.To) {
		return
	}
	if !t.exposed {
		t.exposed = true
		s.count(&s.exposures, t.variant)
	}
	for i, m := range s.metrics {
		o := &t.outcomes[i]
		// A trace without outcome still proves a failure when one of its spans failed.
		if o.decided || (!o.seen && (!expired || !o.failed || m.kind != engine.KindErrors)) {
			continue
		}
		o.decided = true
		if !t.reported {
			t.reported = true
			s.count(&s.reports, t.variant)
		}
		m.identify(t.rank < len(userAttributes))
		m.record(now, t, o, t.variant == s.plan.To, s.receiver.opts.MaxUsers)
	}
}

func (s *traceSource) count(e *engine.Exposures, variant string) {
	if variant == s.plan.To {
		e.Treatment++
	} else {
		e.Control++
	}
}

func (m *traceMetric) identify(known bool) {
	m.identified *= 1 - 1.0/identityMemory
	m.anonymous *= 1 - 1.0/identityMemory
	if known {
		m.identified++
	} else {
		m.anonymous++
	}
}

func (m *traceMetric) record(now time.Time, t *trace, o *outcome, treatment bool, maxUsers int) {
	user := t.user
	a := &m.sample.Control
	if treatment {
		a = &m.sample.Treatment
	}
	if m.kind != engine.KindConversion && now.Before(m.users[user]) {
		return
	}
	switch m.kind {
	case engine.KindConversion:
		converted := 0.0
		if o.converted {
			converted = 1
		}
		a.Bad += converted
		m.tell(t, engine.Outcome{User: user, Treatment: treatment, Total: 1, Bad: converted})
	case engine.KindErrors:
		if o.failed {
			a.Bad++
			m.remember(user, now.Add(failureMemory), maxUsers)
		}
	case engine.KindLatency:
		if i, _ := slices.BinarySearch(durationBounds, o.duration); i < len(a.Buckets) {
			a.Buckets[i]++
		}
		m.tell(t, engine.Outcome{User: user, Treatment: treatment, Total: 1, Seconds: o.duration})
		m.remember(user, now.Add(timingInterval), maxUsers)
	}
	a.Total++
}

// tell gives an outcome to the engine with its user. A trace is not a user: comparing traces would prove too much.
func (m *traceMetric) tell(t *trace, o engine.Outcome) {
	if t.rank < len(userAttributes) {
		m.sample.Users = append(m.sample.Users, o)
	}
}

func (m *traceMetric) remember(user uint64, until time.Time, maxUsers int) {
	if len(m.users) < maxUsers {
		m.users[user] = until
	}
}

func cumulate(buckets []float64) {
	for i := 1; i < len(buckets); i++ {
		buckets[i] += buckets[i-1]
	}
}
