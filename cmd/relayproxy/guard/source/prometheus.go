package source

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
)

const (
	// DefaultTimeout is below the interval between two polls, which is a second.
	DefaultTimeout = 800 * time.Millisecond
	// DefaultLabel is the label that holds the name of the variation.
	DefaultLabel = "variation"

	bucketLabel = "le"
	// seriesMemory is how long the last value of a vanished series is kept, in case it comes back.
	seriesMemory = time.Hour
	// exposuresMemory is how long the exposures are trusted without a new scrape.
	exposuresMemory = 2 * time.Minute

	roleTotal     = "total"
	roleBad       = "bad"
	roleBucket    = "bucket"
	exposuresName = "exposures"
)

// PrometheusConfig is how to reach a server that has the HTTP API of Prometheus.
type PrometheusConfig struct {
	// URL of the server, without /api/v1. It can contain a user and a password.
	URL string
	// Headers are added to the requests, like Authorization or X-Scope-OrgID.
	Headers map[string]string
	// Timeout of a poll, it has to be below the interval between two polls. Default: DefaultTimeout
	Timeout time.Duration
	// Exposures (optional) is the selector of a counter of the evaluations of the flag, like
	// gofeatureflag_flag_variation_total{flag_name="my-flag"}. It must be restricted to the flag.
	Exposures string
	// ExposuresLabel is the label of this counter that holds the variation. Default: DefaultLabel
	ExposuresLabel string
	// OnError (optional) is told why a metric is missing from the samples. It is called by several goroutines.
	OnError func(metric string, err error)
}

type prometheus struct {
	conf      PrometheusConfig
	plan      plan.GuardedRollout
	client    *promClient
	metrics   []*promMetric
	exposures *promMetric

	mu            sync.Mutex // Poll keeps the last values
	exposuresSeen time.Time
}

// NewPrometheus reads the metrics of the plan that are PromQL selectors. The ones that read traces are ignored.
func NewPrometheus(conf PrometheusConfig, p plan.GuardedRollout) (guard.Source, error) {
	client, err := newPromClient(conf.URL, conf.Headers)
	if err != nil {
		return nil, err
	}
	if conf.Timeout <= 0 {
		conf.Timeout = DefaultTimeout
	}
	out := &prometheus{conf: conf, plan: p, client: client}
	for _, m := range p.Metrics {
		if m.Traces != nil {
			continue
		}
		metric, err := newPromMetric(m)
		if err != nil {
			return nil, err
		}
		out.metrics = append(out.metrics, metric)
	}
	if conf.Exposures != "" {
		out.exposures = &promMetric{name: exposuresName, label: labelOr(conf.ExposuresLabel),
			query: buildQuery([]selection{{roleTotal, conf.Exposures}}), series: map[string]lastValue{}}
	}
	if len(out.metrics) == 0 && out.exposures == nil {
		return nil, errors.New("no metric of the guarded rollout reads Prometheus")
	}
	return out, nil
}

func labelOr(label string) string {
	if label == "" {
		return DefaultLabel
	}
	return label
}

// Poll implements guard.Source. A metric is missing when its query failed and when no target was scraped since the
// previous poll. An error is returned only when nothing could be read.
func (s *prometheus) Poll(ctx context.Context, now time.Time) (engine.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, s.conf.Timeout)
	defer cancel()

	all := slices.Clone(s.metrics)
	if s.exposures != nil {
		all = append(all, s.exposures)
	}
	samples, errs := make([]*engine.Sample, len(all)), make([]error, len(all))
	var wg sync.WaitGroup
	for i, m := range all {
		wg.Go(func() {
			errs[i] = protect(func() (err error) {
				samples[i], err = s.read(ctx, now, m)
				return err
			})
			if errs[i] != nil && s.conf.OnError != nil {
				s.conf.OnError(m.name, errs[i])
			}
		})
	}
	wg.Wait()

	out := engine.Observation{At: now, Samples: map[string]engine.Sample{}}
	for i, m := range s.metrics {
		if samples[i] != nil {
			out.Samples[m.name] = *samples[i]
		}
	}
	if s.exposures != nil {
		out.Exposures = s.toExposures(now, samples[len(all)-1])
	}
	if !slices.Contains(errs, nil) {
		return out, errors.Join(errs...)
	}
	return out, nil
}

// toExposures returns zeros between two scrapes: nil would tell the engine that the exposures are unknown.
func (s *prometheus) toExposures(now time.Time, sample *engine.Sample) *engine.Exposures {
	if sample != nil && sample.Control.Total+sample.Treatment.Total > 0 {
		s.exposuresSeen = now
	}
	if s.exposuresSeen.IsZero() || now.Sub(s.exposuresSeen) > exposuresMemory {
		return nil
	}
	if sample == nil {
		return &engine.Exposures{}
	}
	return &engine.Exposures{Control: sample.Control.Total, Treatment: sample.Treatment.Total}
}

func (s *prometheus) read(ctx context.Context, now time.Time, m *promMetric) (*engine.Sample, error) {
	points, err := s.client.query(ctx, m.query)
	if err != nil {
		return nil, fmt.Errorf("metric %s: %w", m.name, err)
	}
	increases, err := m.advance(now, points)
	if err != nil {
		return nil, fmt.Errorf("metric %s: %w", m.name, err)
	}
	if increases == nil {
		return nil, nil
	}
	if m.histogram {
		return m.latency(s.plan, increases), nil
	}
	return m.ratio(s.plan, increases), nil
}

// Close implements guard.Source.
func (s *prometheus) Close() { s.client.http.CloseIdleConnections() }

type lastValue struct {
	at, value float64
	seen      time.Time
}

// increase is what a series counted since the previous poll.
type increase struct {
	point
	delta float64
}

// promMetric turns the cumulative series of a metric into what happened between two polls.
type promMetric struct {
	name, label, query string
	histogram          bool

	opened bool
	series map[string]lastValue
	bounds []float64
	// surplus are the bad outcomes that were seen before their total, control then treatment.
	surplus [2]float64
}

func newPromMetric(m plan.Metric) (*promMetric, error) {
	out := &promMetric{name: m.Name, label: labelOr(m.Label), series: map[string]lastValue{}}
	selections := []selection{{roleTotal, m.Total}, {roleBad, m.Bad}}
	switch m.Type {
	case engine.KindLatency:
		out.histogram = true
		selections = []selection{{roleBucket, m.Histogram}}
	case engine.KindConversion:
		selections[1].selector = m.Converted
	}
	for _, s := range selections {
		if strings.TrimSpace(s.selector) == "" {
			return nil, fmt.Errorf("metric %s: a selector is missing", m.Name)
		}
	}
	out.query = buildQuery(selections)
	return out, nil
}

// advance records the points and returns the increases, or nil when there is no new scrape.
//
// The first scrape only opens the period. Afterwards a series that appears started from 0 and a series that
// decreased has been reset.
func (m *promMetric) advance(now time.Time, points []point) ([]increase, error) {
	var out []increase
	reset, previous := map[string]bool{}, make([]lastValue, len(points))
	for i, p := range points {
		if m.histogram && p.labels[bucketLabel] == "" {
			return nil, errors.New("the histogram has no le label, select the _bucket series")
		}
		previous[i] = m.series[seriesKey(p.role, p.labels)]
		if m.histogram && p.at > previous[i].at && p.value < previous[i].value {
			reset[histogramKey(p.labels)] = true // all the buckets of a histogram are reset together
		}
	}
	for i, p := range points {
		if p.at <= previous[i].at {
			p.at, p.value = previous[i].at, previous[i].value // same scrape, or an older one of another replica
		} else {
			delta := p.value - previous[i].value
			if delta < 0 || (m.histogram && reset[histogramKey(p.labels)]) {
				delta = p.value
			}
			out = append(out, increase{point: p, delta: delta})
		}
		m.series[seriesKey(p.role, p.labels)] = lastValue{at: p.at, value: p.value, seen: now}
	}
	maps.DeleteFunc(m.series, func(_ string, v lastValue) bool { return now.Sub(v.seen) > seriesMemory })
	if !m.opened {
		m.opened = len(points) > 0
		return nil, nil
	}
	return out, nil
}

func (m *promMetric) ratio(p plan.GuardedRollout, increases []increase) *engine.Sample {
	out := &engine.Sample{}
	for _, i := range increases {
		a := arm(p, out, i.labels[m.label])
		switch {
		case a == nil:
		case i.role == roleBad:
			a.Bad += i.delta
		default:
			a.Total += i.delta
		}
	}
	m.settle(0, &out.Control)
	m.settle(1, &out.Treatment)
	return out
}

// settle never reports more bad outcomes than outcomes. A service may count the failure just before the total, so
// what exceeds waits for the next scrape. It waits only once: a permanent excess is a mistake in the selectors.
func (m *promMetric) settle(i int, a *engine.Arm) {
	bad := a.Bad + m.surplus[i]
	excess := max(0, bad-a.Total)
	m.surplus[i] = min(excess, a.Bad)
	a.Bad = min(bad, a.Total)
}

func (m *promMetric) latency(p plan.GuardedRollout, increases []increase) *engine.Sample {
	histograms := map[string][]increase{}
	for _, i := range increases {
		key := histogramKey(i.labels)
		histograms[key] = append(histograms[key], i)
		if b, err := strconv.ParseFloat(i.labels[bucketLabel], 64); err == nil && !math.IsInf(b, 0) {
			if at, found := slices.BinarySearch(m.bounds, b); !found {
				m.bounds = slices.Insert(m.bounds, at, b)
			}
		}
	}
	out := &engine.Sample{Bounds: slices.Clone(m.bounds)}
	out.Control.Buckets, out.Treatment.Buckets = make([]float64, len(m.bounds)), make([]float64, len(m.bounds))
	for _, h := range histograms {
		if a := arm(p, out, h[0].labels[m.label]); a != nil {
			m.addHistogram(a, h)
		}
	}
	return out
}

// addHistogram adds the buckets of one histogram. When it lacks a bound of the union, the count of the bound below is
// used: these outcomes are known to be faster.
func (m *promMetric) addHistogram(a *engine.Arm, buckets []increase) {
	counts, total := make(map[float64]float64, len(buckets)), 0.0
	for _, b := range buckets {
		bound, err := strconv.ParseFloat(b.labels[bucketLabel], 64)
		if err != nil {
			continue
		}
		counts[bound] = b.delta
		total = max(total, b.delta)
	}
	count := 0.0
	for i, bound := range m.bounds {
		count = max(count, counts[bound])
		a.Buckets[i] += count
	}
	a.Total += total
}

// seriesKey identifies a series of a selector.
func seriesKey(role string, labels map[string]string) string {
	return labelsKey(role, labels, "")
}

func histogramKey(labels map[string]string) string { return labelsKey("", labels, bucketLabel) }

func labelsKey(prefix string, labels map[string]string, without string) string {
	var b strings.Builder
	b.WriteString(prefix)
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		if name == without {
			continue
		}
		b.WriteByte(0xff)
		b.WriteString(name)
		b.WriteByte(0xff)
		b.WriteString(labels[name])
	}
	return b.String()
}
