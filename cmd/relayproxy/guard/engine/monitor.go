package engine

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// Arm is what one variation did during a tick.
type Arm struct {
	// Total is the number of outcomes, Bad the ones that failed (errors) or converted (conversion).
	Total float64 `json:"total"`
	Bad   float64 `json:"bad"`
	// Buckets are the cumulative counts of the durations at or below each of the bounds of the sample.
	Buckets []float64 `json:"buckets,omitempty"`
}

// Sample is what a metric reports for a tick.
type Sample struct {
	Control   Arm       `json:"control"`
	Treatment Arm       `json:"treatment"`
	Bounds    []float64 `json:"bounds,omitempty"`
	// Users are the same outcomes, user by user, when the source knows them. Without them, a few users who are unlike the
	// others cannot always be told from a harmful release. It is empty but not nil when the source knows the users, and
	// none of these outcomes has one. For the errors they are all the requests, even if the arms count a user who fails
	// once in a while, and the ones without a user are there too with User 0.
	Users []Outcome `json:"-"`
}

// Evidence explains a decision with the numbers it was made from.
type Evidence struct {
	Metric string `json:"metric"`
	Kind   Kind   `json:"kind"`
	// Detail says what is compared, like "requests slower than 0.25s".
	Detail string `json:"detail"`
	// Since is the most likely start of the harm.
	Since time.Time `json:"since"`
	// Counts are the outcomes since then.
	Counts Counts `json:"counts"`
	// OneIn is the inverse of the probability to see such evidence if the release was harmless.
	OneIn float64 `json:"oneIn"`

	log       float64 // evidence, budget included
	suspicion float64
	conclude  bool
	local     bool // a few users could explain it
	detector  int
	late      bool // the conversions could only be late
	tolerable bool // the difference is certain, but too small or too local to undo a release
}

func (e Evidence) String() string {
	return fmt.Sprintf("%s: %s %.2f%% (%.0f of %.0f) with the new variation, %.2f%% (%.0f of %.0f) with the old one",
		e.Metric, e.Detail,
		100*e.Counts.TreatmentRate(), e.Counts.TreatmentBad, e.Counts.TreatmentTotal,
		100*e.Counts.ControlRate(), e.Counts.ControlBad, e.Counts.ControlTotal)
}

// phase is the position of a tick in the release.
type phase struct {
	percentage float64
	before     float64 // the percentage before this one
	sinceStep  time.Duration
	sinceStart time.Duration
}

type monitor struct {
	plan      Plan
	metric    MetricPlan
	detectors []*detector
	details   []string
	threshold float64

	// latency
	bounds  []float64
	history []float64
	cuts    []cut
	ledger  ledger
	crowd   crowd
	last    time.Time
	fresh   time.Time // the last sample with outcomes
	tick    time.Duration

	arrivals arrivals

	traffic traffic

	// conversion
	visits visits
	lag    lag
	cohort cohort
	sales  sales
	// reached is true when the percentage of the step is really served.
	reached bool
	power   float64 // the evidence expected so far if lostConversions were lost

	luck luck
	// victims is only for the errors, since the step that began at stepped
	victims victims
	stepped time.Time
	// crossovers are for the conversions, and for each measure of the latency
	crossovers []crossover
}

type cut struct{ control, treatment int }

var latencyQuantiles = []float64{0.5, 0.1, 0.01}

const (
	latencyMinHistory = 200
	// latencyOdds is tolerated when the buckets are too wide to express the tolerance in seconds.
	latencyOdds = 1.6
	// Conversions are discounted because a user can convert several times.
	conversionTemper = 1.5
	// lostConversions is the drop that a release has the time to show before it completes.
	lostConversions = 0.5
	// visitDecay forgets the visits older than about 100 ticks.
	visitDecay = 0.99
	// shortVisit is the time that a visit needs to convert when it converts at once.
	shortVisit = 5 * time.Second
	// conversionMinimum is how many recent visits of each variation are needed to know where the conversions come from.
	conversionMinimum = 5
	// latencyMemory is how long the durations of the old variation are remembered, if there are latencyEnough of them.
	latencyMemory = time.Minute
	latencyEnough = 1000
	// A cut is chosen again when the share of slower requests leaves these limits, around the median.
	cutLow, cutHigh = 0.25, 0.8
)

func newMonitor(plan Plan, m MetricPlan, tick time.Duration, nbMonitors int) *monitor {
	out := &monitor{plan: plan, metric: m, tick: tick}
	ticks := float64(plan.StepDuration) * float64(len(plan.Steps)) / float64(tick)
	add := func(alternatives []float64, temper float64) {
		out.detectors = append(out.detectors, newDetector(alternatives, ticks, temper))
		out.details = append(out.details, "")
	}
	switch m.Kind {
	case KindErrors:
		add([]float64{3, 10, 50, 400}, plan.temper())
		out.details[0] = "failures"
	case KindLatency:
		for range latencyQuantiles {
			add([]float64{3, 10, 50}, plan.temper())
		}
	case KindConversion:
		add([]float64{2, 5, 50}, conversionTemper)
		out.details[0] = "conversions"
		if !m.guessed {
			out.sales.delay = m.Delay.Seconds()
		}
	case kindTraffic:
		add([]float64{4, 15, 300}, silentTemper)
		add([]float64{2, 6, 300}, exposedTemper)
		out.details[0], out.details[1] = "exposures without outcome", "missing outcomes"
	}
	out.step()
	out.threshold = math.Log(float64(nbMonitors*len(out.detectors)) / plan.FalseRollback)
	return out
}

// step announces that the percentage changed. A difference that was tolerable with this audience has to be proven again
// with the next one: it was the noise of a few users, or it shows up again at once.
func (m *monitor) step() {
	for i, d := range m.detectors {
		if m.judge(i).tolerable {
			d.forget()
		}
		d.step()
	}
	m.luck.step()
	m.reached = false
	m.victims.step(m.balance(m.victims.tally()))
	m.stepped = m.last
	m.sales.step(m.last)
}

func (m *monitor) observe(at time.Time, s Sample, ph phase) {
	if s.Control.Total+s.Treatment.Total > 0 {
		m.follow(at)
	}
	m.last = at
	m.luck.check(at, s, m.plan.MaxStepDuration)
	m.crowd.observe(s, ph, ph.sinceStep >= m.plan.Settle && !m.plan.IgnoreTraffic)
	mixed := m.mixed(ph)
	m.arrived(s, ph)
	switch m.metric.Kind {
	case KindErrors:
		if since := m.sinceChange(ph); since > 0 {
			m.detectors[0].observe(at, counts(lately(s, since)), 1+m.metric.Tolerance)
		}
		if m.luck.known && ph.sinceStep >= m.plan.Settle && !mixed {
			m.victims.observe(s.Users, ph.percentage > 0)
			if s.Users == nil {
				m.victims.unnamed = m.victims.unnamed.add(counts(s))
			}
		}
	case KindLatency:
		m.observeLatency(at, s, ph)
	case KindConversion:
		m.observeConversion(at, s, ph)
	}
}

// follow learns how often the telemetry comes.
func (m *monitor) follow(at time.Time) {
	if !m.fresh.IsZero() {
		m.arrivals.add(at.Sub(m.fresh))
	}
	m.fresh = at
}

// mixed is true when a scrape can cover a change of the percentage: the outcomes of the two variations do not come from
// the same time then, and an incident that only one of them met looks like a difference.
func (m *monitor) mixed(ph phase) bool {
	every := m.delayed()
	return every > 0 && ph.sinceStep < m.plan.Settle+every
}

// leastSince is the smallest part of a scrape that tells something.
const leastSince = 0.2

// sinceChange is how much of the outcomes of the old variation comes from after the last change of the percentage, 0
// when it is too little.
func (m *monitor) sinceChange(ph phase) float64 {
	if !m.mixed(ph) {
		return 1
	}
	since := (ph.sinceStep - m.plan.Settle).Seconds() / m.delayed().Seconds()
	if since < leastSince || ph.percentage >= 100 || ph.percentage < ph.before {
		return 0 // after a withdrawal, the outcomes of the new variation are the ones of before
	}
	after := since * (100 - ph.percentage) // it had more of the requests before
	return after / (after + (1-since)*(100-ph.before))
}

// lately leaves the old variation with the outcomes of after the change only, and with all its bad ones: if an incident
// made them, it may have come after the change too, when the new variation met it the most.
func lately(s Sample, since float64) Sample {
	if since >= 1 {
		return s
	}
	before := s.Control.Total * (1 - since)
	s.Control.Total = math.Max(s.Control.Total-before, s.Control.Bad)
	s.Control.Buckets = slices.Clone(s.Control.Buckets)
	for i, b := range s.Control.Buckets {
		s.Control.Buckets[i] = math.Max(b-before, 0)
	}
	return s
}

// With counters, a client that always fails and got the new variation by chance looks like a release that breaks some
// of the requests. It is not a proof as long as the harm could come from one client, that sends as much as a heavy
// user does, or clientShare of the requests. clientEvidence is the log-likelihood ratio against it.
const (
	clientShare    = 0.3
	clientEvidence = 2
	// movedEvidence says that the bad outcomes were there before the harm.
	movedEvidence = 2
)

func counts(s Sample) Counts {
	return Counts{ControlTotal: s.Control.Total, ControlBad: s.Control.Bad,
		TreatmentTotal: s.Treatment.Total, TreatmentBad: s.Treatment.Bad}
}

func (m *monitor) observeConversion(at time.Time, s Sample, ph phase) {
	if s.Control.Total+s.Treatment.Total > 0 {
		m.visits.remember(at, counts(s), max(m.metric.Delay, m.lag.mean))
	}
	if ph.sinceStep < max(m.metric.Delay, m.plan.Settle) {
		return // the users who just got the new variation did not have the time to convert
	}
	m.cross(s, ph, 1, func(o Outcome, _ int) float64 { return o.Bad })
	expected, enough := m.visits.share()
	if s.Users != nil {
		expected, enough = m.cohort.visits.share()
	}
	if !enough {
		return
	}
	tolerated := 1 / (1 - math.Min(m.metric.Tolerance, 0.95))
	m.detectors[0].observeShare(at, counts(s), share{
		harmful: s.Control.Bad, harmless: s.Treatment.Bad, expected: expected}, tolerated)
	m.luck.observe(s.Users, []Counts{counts(s)}, func(o Outcome, _ int) float64 { return o.Bad }, m.quiet())
	null, lost := shifted(expected, tolerated), shifted(expected, 1/(1-lostConversions))
	m.power += (s.Control.Bad + s.Treatment.Bad) / conversionTemper * divergence(lost, null)
}

// visits are where the conversions come from. A conversion can happen at once or much later, so the visits are
// remembered with both a short and a long memory.
type visits struct {
	last        time.Time
	short, long Counts
}

func (v *visits) remember(at time.Time, c Counts, delay time.Duration) {
	elapsed := at.Sub(v.last).Seconds()
	v.last = at
	v.short = v.short.scale(math.Exp(-elapsed / shortVisit.Seconds())).add(c)
	v.long = v.long.scale(math.Exp(-elapsed / max(delay, shortVisit).Seconds())).add(c)
}

// share is the largest share of the conversions that the old variation can expect.
func (v *visits) share() (share float64, enough bool) {
	for _, c := range []Counts{v.short, v.long} {
		if c.ControlTotal+c.TreatmentTotal > 0 {
			share = math.Max(share, c.ControlTotal/(c.ControlTotal+c.TreatmentTotal))
		}
	}
	return share, share < 1 && v.long.TreatmentTotal >= conversionMinimum && v.long.ControlTotal >= conversionMinimum
}

func (c Counts) share() (share float64, enough bool) {
	return c.ControlTotal / math.Max(c.ControlTotal+c.TreatmentTotal, 1),
		c.ControlTotal >= conversionMinimum && c.TreatmentTotal >= conversionMinimum
}

// shifted multiplies the odds of a probability.
func shifted(p, odds float64) float64 { return p * odds / (1 - p + p*odds) }

// powerful is true when a large drop of the conversions would very likely have been proven by now.
func (m *monitor) powerful() bool {
	power := m.power
	if m.counted() {
		power = m.sales.power
	}
	return m.metric.Kind != KindConversion || power >= 2*m.threshold
}

// observeLatency compares how many outcomes are slower than the median, the 90th and the 99th percentile of the
// old variation. The cuts are chosen from the past ticks only, which keeps the test valid.
func (m *monitor) observeLatency(at time.Time, s Sample, ph phase) {
	if s.Control.Total+s.Treatment.Total == 0 {
		return // an empty sample may come without its bounds
	}
	if !slices.Equal(m.bounds, s.Bounds) {
		m.bounds, m.history, m.cuts = slices.Clone(s.Bounds), make([]float64, len(s.Bounds)+1), nil
		m.ledger = ledger{}
		m.luck, m.crossovers = luck{}, nil
		for _, d := range m.detectors {
			d.forget() // the counts of different bounds do not add up
		}
	}
	if len(s.Bounds) == 0 {
		return
	}
	if m.history[len(m.bounds)] >= latencyMinHistory &&
		(m.cuts == nil || ph.sinceStep < m.plan.Settle || m.drifted()) {
		m.chooseCuts()
	}
	if s.Control.Total > 0 && len(s.Control.Buckets) == len(m.bounds) {
		if m.history[len(m.bounds)] > latencyEnough {
			for i := range m.history {
				m.history[i] *= math.Exp(-m.tick.Seconds() / latencyMemory.Seconds())
			}
		}
		for i, b := range s.Control.Buckets {
			m.history[i] += b
		}
		m.history[len(m.bounds)] += s.Control.Total
	}
	if m.cuts != nil && ph.sinceStep >= m.plan.Settle && !m.mixed(ph) {
		m.cross(s, ph, 1+len(m.cuts), m.slowness)
	}
	since, arrived := m.sinceChange(ph), m.arrived(s, ph)
	s = lately(s, since)
	if m.cuts == nil || ph.sinceStart < m.plan.WarmUp || since == 0 ||
		len(s.Control.Buckets) != len(m.bounds) || len(s.Treatment.Buckets) != len(m.bounds) {
		return
	}
	all := make([]Counts, 1+len(m.cuts)) // see slowness
	for i, c := range m.cuts {
		if c.control < 0 {
			continue
		}
		tolerated := 1.1
		if c.control == c.treatment {
			tolerated = latencyOdds
		}
		all[1+i] = Counts{
			ControlTotal: s.Control.Total, ControlBad: s.Control.Total - s.Control.Buckets[c.control],
			TreatmentTotal: s.Treatment.Total, TreatmentBad: s.Treatment.Total - s.Treatment.Buckets[c.treatment],
		}
		m.detectors[i].observe(at, all[1+i], tolerated)
	}
	if arrived {
		m.luck.observe(s.Users, all, m.slowness, m.quiet())
	}
}

// arrived is true once the services serve the new percentage. They read it a few seconds after the decision, and an
// incident that starts or stops then would be compared with the seconds where the other variation was served.
func (m *monitor) arrived(s Sample, ph phase) bool {
	if m.reached || (s.Control.Total+s.Treatment.Total == 0 && ph.sinceStep < m.plan.Settle) {
		return m.reached
	}
	share, middle := s.Treatment.Total/(s.Control.Total+s.Treatment.Total), (ph.before+ph.percentage)/200
	m.reached = ph.sinceStep >= m.plan.Settle || (share <= middle && ph.percentage < ph.before) ||
		(share >= middle && share > 0 && ph.percentage >= ph.before)
	if m.reached {
		for _, d := range m.detectors {
			d.close() // the outcomes of the other percentage
		}
	}
	return m.reached
}

// slowness is how slow an outcome is: the logarithm of its duration, then 1 for each cut that it exceeds.
func (m *monitor) slowness(o Outcome, i int) float64 {
	if i == 0 {
		return o.Total * math.Log(math.Max(o.Seconds, 1e-6))
	}
	c := m.cuts[i-1]
	if o.Treatment {
		c.control = c.treatment
	}
	if c.control < 0 || o.Seconds <= m.bounds[c.control] {
		return 0
	}
	return o.Total
}

// quiet is true when nothing suggests a harm.
func (m *monitor) quiet() bool {
	return !slices.ContainsFunc(m.detectors, func(d *detector) bool { return d.suspicion().log > 0 })
}

// drifted is true when the median of the old variation left its cut, and another cut is closer.
func (m *monitor) drifted() bool {
	best := closestBound(m.history, latencyQuantiles[0])
	if best < 0 || best == m.cuts[0].control {
		return false
	}
	if m.cuts[0].control < 0 {
		return true
	}
	slower := 1 - m.history[m.cuts[0].control]/m.history[len(m.bounds)]
	return slower < cutLow || slower > cutHigh
}

func (m *monitor) chooseCuts() {
	before := m.cuts
	m.cuts = make([]cut, len(latencyQuantiles))
	used := map[int]bool{}
	for i, q := range latencyQuantiles {
		best := closestBound(m.history, q)
		if best < 0 || used[best] {
			m.cuts[i] = cut{-1, -1}
			continue
		}
		used[best] = true
		// when the buckets allow it, the new variation gets the tolerance in seconds
		treatment, wanted := best, m.bounds[best]*(1+m.metric.Tolerance)
		for b := best + 1; b < len(m.bounds) && m.bounds[b] <= wanted*1.25; b++ {
			treatment = b
			if m.bounds[b] >= wanted*0.999 {
				break
			}
		}
		if m.bounds[treatment] < wanted*0.95 {
			treatment = best
		}
		m.cuts[i] = cut{best, treatment}
		m.details[i] = fmt.Sprintf("requests slower than %.3gs", m.bounds[treatment])
	}
	for i, c := range before {
		if c != m.cuts[i] {
			m.detectors[i].forget() // the counts of two cuts do not add up
			m.luck.forget(1 + i)
			if 1+i < len(m.crossovers) {
				m.crossovers[1+i] = crossover{}
			}
		}
	}
}

// closestBound is the bucket that leaves a share of slower requests the closest to the wanted one, or -1. The last
// value of the history is the total.
func closestBound(history []float64, share float64) int {
	last := len(history) - 1
	best, distance := -1, math.Inf(1)
	for b, count := range history[:last] {
		slower := 1 - count/history[last]
		if slower <= 0 || slower >= 0.9 {
			continue
		}
		if d := math.Abs(math.Log(slower / share)); d < distance {
			best, distance = b, d
		}
	}
	return best
}

// evidence is the strongest evidence of harm of the metric.
func (m *monitor) evidence() Evidence {
	best := m.judge(0)
	for i := 1; i < len(m.detectors); i++ {
		e := m.judge(i)
		if (e.conclude && !best.conclude) || (e.conclude == best.conclude && e.suspicion > best.suspicion) {
			best = e
		}
	}
	return m.byUser(best)
}

func (m *monitor) judge(i int) Evidence {
	d := m.detectors[i]
	s := d.suspicion()
	e := Evidence{Metric: m.metric.Name, Kind: m.metric.Kind, Detail: m.details[i], Since: s.since, Counts: s.counts,
		log: d.evidence(), suspicion: s.log}
	if m.counted() {
		e.suspicion = m.sales.value
		if e.late = m.sales.value < m.threshold; !e.late {
			s = run{m.sales.value, m.sales.since, m.sales.counts}
			e.Since, e.Counts, e.log = s.since, s.counts, max(e.log, s.log)
		}
	}
	e.OneIn = oneIn(e.log) / float64(len(m.detectors))
	if e.log >= m.threshold {
		v := m.verdict(i, s)
		e.conclude, e.tolerable, e.local, e.detector = v == harmful, v != harmful, v == local, i
	}
	return e
}

// counted is true when only the numbers of conversions are known, not whose they are.
func (m *monitor) counted() bool { return m.metric.Kind == KindConversion && !m.luck.known }

func oneIn(log float64) float64 { return math.Exp(math.Min(log, 600)) }

// remember keeps the outcomes of both variations together. The ones of a service-wide incident would only blur them.
func (m *monitor) remember(at time.Time, s Sample) {
	total := s.Control.Total + s.Treatment.Total
	switch {
	case total == 0:
	case m.metric.Kind != KindLatency:
		m.ledger.add(at, total, s.Control.Bad+s.Treatment.Bad)
	case len(s.Bounds) > 0:
		slower := make([]float64, len(s.Bounds))
		for i := range slower {
			slower[i] = slowerThan(s.Control, i) + slowerThan(s.Treatment, i)
		}
		m.ledger.add(at, total, slower...)
	}
}

func slowerThan(a Arm, bound int) float64 {
	if bound >= len(a.Buckets) {
		return 0
	}
	return a.Total - a.Buckets[bound]
}

// verdict is what a certain difference between the variations means.
type verdict int

const (
	harmless verdict = iota
	// local is a difference that a few users can explain.
	local
	harmful
)

func (m *monitor) verdict(i int, r run) verdict {
	c := r.counts
	if c.ControlTotal < 1 || c.TreatmentTotal < 1 {
		return harmless // nothing to compare since the most likely start of the harm
	}
	if m.metric.Kind == kindTraffic {
		if m.traffic.missing < silentBlocks || c.TreatmentRate() <= c.ControlRate()+silentFloor {
			return harmless
		}
		return harmful
	}
	if m.metric.Kind == KindConversion {
		// the evidence comes from shares of the conversions, the rates have to tell the same story
		if c.TreatmentRate() > c.ControlRate()*(1-m.metric.Tolerance) {
			return harmless
		}
	} else if c.TreatmentRate()-c.ControlRate() < m.metric.MinChange {
		return harmless
	}
	if m.luck.known && m.metric.Kind != KindErrors {
		strangers := m.strangers(i)
		switch unlucky := m.unlucky(i); {
		case unlucky >= unluckyProof, unlucky >= unluckyMuch && m.metric.Kind == KindLatency &&
			c.TreatmentRate()-c.ControlRate() >= muchSlower:
			return harmful
		case strangers == nil && unlucky < unluckyEnough:
			return harmless
		case strangers == nil:
			return local
		}
		c = *strangers
	}
	if m.luck.known && m.metric.Kind == KindErrors {
		if _, proof := m.harmed(); proof < unluckyEnough && m.victims.few() {
			return local // a user who always fails
		}
	}
	start := r.since.Add(-time.Nanosecond)
	with, before := window{start, m.last}, window{start.Add(-ledgerPast), start}
	if m.ledger.support(claim(r.counts), with, before, m.column(i)) <= -movedEvidence || m.explained(r, c) {
		return local
	}
	return harmful
}

// The evidence against the luck of the draw is a second opinion about what a detector or a check has already found:
// unluckyEnough makes it doubtful, one chance in 20, and unluckyProof rules it out, one in 400: who got the new
// variation is also what made the detector find something. In between a trial tells.
// When most of the requests get slow it takes less: it is too much for the devices of a few users.
const (
	unluckyEnough = 3.0
	unluckyMuch   = 3.0
	unluckyProof  = 6.0
)

// lucky is true when the source knows the users, and who got the new variation can explain what the new one looks like.
func (m *monitor) lucky(i int) bool {
	return m.luck.known && m.metric.Kind != KindErrors && m.strangers(i) == nil && m.unlucky(i) < unluckyEnough
}

// strangers are the outcomes without a user when they look worse on their own, or nil.
func (m *monitor) strangers(i int) *Counts {
	measure := 1 + i
	if m.metric.Kind == KindConversion {
		measure = 0
	}
	check := lastCheck{metric: m.metric}
	for _, c := range m.luck.others(measure, m.last) {
		if check.beyondTolerance(c) && (check.chance(c) < lastCheckChance || check.score(c) > lastCheckScore) {
			return &c
		}
	}
	return nil
}

// unlucky is the evidence that who got the new variation does not explain what a detector sees.
func (m *monitor) unlucky(i int) float64 {
	if m.metric.Kind == KindConversion {
		return m.luck.evidence(0, -1)
	}
	return math.Max(m.luck.evidence(0, 1), m.luck.evidence(1+i, 1))
}

// claim is how much the bad outcomes of the new variation should change the rate of the whole service.
func claim(c Counts) float64 {
	return (c.TreatmentBad - c.TreatmentTotal*c.ControlRate()) / (c.TreatmentTotal + c.ControlTotal)
}

// column is where the ledger has the outcomes of a detector, or -1.
func (m *monitor) column(i int) int {
	switch {
	case m.metric.Kind != KindLatency:
		return 0
	case i >= len(m.cuts):
		return -1 // the bounds of the histogram just changed
	default:
		return m.cuts[i].control
	}
}

// explained is true when the choice of the users, or a single client, can explain a difference.
func (m *monitor) explained(r run, c Counts) bool {
	tick := m.tick.Seconds()
	old, seen := c.ControlRate(), c.TreatmentRate()
	switch {
	case m.metric.Kind == KindConversion:
		return old-seen < buyerSpread*old*m.crowd.noise(tick)
	case m.metric.Kind == KindLatency && seen-old < slowSpread*math.Sqrt(old*(1-old))*m.crowd.noise(tick):
		return true
	case m.plan.PerUser:
		return false
	}
	seconds := (m.last.Sub(r.since) + m.tick).Seconds()
	client := math.Min(m.crowd.client(tick)*seconds/c.TreatmentTotal, clientShare)
	most := client + (1-client)*old
	return seen <= most || c.TreatmentTotal*divergence(seen, most) < clientEvidence
}

// divergence is the evidence brought by each outcome against a rate q, when the rate is p (Kullback-Leibler).
func divergence(p, q float64) float64 {
	out := 0.0
	if p > 0 {
		out += p * math.Log(p/q)
	}
	if p < 1 {
		out += (1 - p) * math.Log((1-p)/(1-q))
	}
	return out
}
