package engine

import (
	"math"
	"slices"
	"time"
)

// background is what the incidents of a service look like when nobody gets the new variation. Some services have one
// every minute: waiting for a quiet moment would hold every release for ever. An incident that is like them does not
// hold the release. One that lasts longer, hurts more or comes more often does.
type background struct {
	known []spell // the incidents that started and ended without the new variation
	// levels are how often incidents start, for each percentage that was served.
	levels []level
	// with and without are the same since the first incident of the release, which does not count: incidents that have
	// nothing to do with it can start to come back at any time.
	with, without level
	// began is when the last incident started.
	// apart is the time between two starts, without the new variation and with it.
	began   time.Time
	apart   [2]interval
	exposed bool // the new variation was served
	tried   bool // there was an incident since then

	now     *episode // the current incident
	healthy time.Duration
	gap     time.Duration // the longest time between two incidents
	// repeated is how many incidents there were, whatever was served.
	repeated int
	// worse is how many of them were worse than those of the service without the new variation.
	worse int
}

// spell is how bad an incident was. A long one that hurts a bit and a short one that hurts a lot do not make one that
// is long and hurts a lot usual.
type spell struct {
	lasted time.Duration
	peak   float64
	// during is true when it happened during the release, and not before it: the service has such incidents these days.
	during bool
}

// like is true when an incident is not worse than this one.
func (s spell) like(excess float64, lasted time.Duration) bool {
	return excess <= usually*s.peak && lasted <= time.Duration(usually*float64(s.lasted))+healthWindow
}

// level is how long the service was healthy at a percentage, and how many incidents started then.
type level struct {
	percentage float64
	healthy    time.Duration
	starts     int
}

func (l level) add(o level) level {
	l.healthy, l.starts = l.healthy+o.healthy, l.starts+o.starts
	return l
}

// interval is the time between the starts of incidents.
type interval struct {
	total time.Duration
	times int
}

func (i interval) mean() float64 { return i.total.Seconds() / math.Max(float64(i.times), 1) }

// episode is an incident, whoever causes it.
type episode struct {
	start, last time.Time // the first and the last time that it was seen
	peak        float64
	idle        bool // it started without the new variation
}

const (
	// usually is how much longer, or deeper, than a known incident the next one can be.
	usually = 1.5
	// usualAfter is how many of them make it usual, one during the release counts for two: an outage before the release
	// must not excuse what it does.
	usualAfter = 2
	// moreOften is the chance under which the incidents that start with the new variation are too many to be usual.
	// It takes oftenAfter of them to tell.
	moreOften, oftenAfter = 0.1, 4
	// sooner is how much shorter the time between them has to be. The new variation is withdrawn when an incident starts
	// and comes back later: of regular incidents, more start when it is served, but not sooner.
	sooner = 0.9
	// recurring multiplies the chance when the service has its own incidents again and again: it takes a stronger proof.
	recurring = 4
	// episodeOver is how long the service is healthy before the next incident is another one.
	episodeOver = 5 * time.Second
)

// observe follows the incidents of a metric. idle is true when nobody has had the new variation for long enough.
func (b *background) observe(at time.Time, tick time.Duration, h *health, percentage float64, idle bool) {
	if !h.measurable() {
		return
	}
	sick, served := h.symptom() != "", percentage > 0
	b.exposed = b.exposed || served
	if b.now == nil && (served || idle) {
		b.count(percentage, tick, sick)
	}
	switch e := b.now; {
	case sick && e == nil:
		b.now = &episode{start: at, last: at, peak: h.excess(), idle: idle}
		b.gap, b.healthy = max(b.gap, b.healthy), 0
		b.repeated++
		if side := min(int(math.Ceil(percentage)), 1); !b.began.IsZero() && (served || idle) {
			b.apart[side].total += at.Sub(b.began)
			b.apart[side].times++
		}
		b.began = at
	case sick:
		e.last, e.peak = at, math.Max(e.peak, h.excess())
		e.idle = e.idle && !served
	case e == nil:
		b.healthy += tick
	case at.Sub(e.last) >= episodeOver:
		b.healthy = at.Sub(e.last)
		if e.idle {
			b.known = append(b.known, spell{e.last.Sub(e.start), e.peak, b.exposed})
			b.worse = 0
		} else if len(b.known) > 0 && !b.usual() {
			b.worse++
		}
		b.now = nil
	}
}

// count adds a tick where an incident could start, or did.
func (b *background) count(percentage float64, tick time.Duration, started bool) {
	seen := level{healthy: tick}
	if started {
		seen = level{starts: 1}
	}
	i := slices.IndexFunc(b.levels, func(l level) bool { return l.percentage == percentage })
	if i < 0 {
		i, b.levels = len(b.levels), append(b.levels, level{percentage: percentage})
	}
	b.levels[i] = b.levels[i].add(seen)
	switch {
	case !b.tried:
		b.tried = started && percentage > 0
	case percentage > 0:
		b.with = b.with.add(seen)
	default:
		b.without = b.without.add(seen)
	}
}

// chance is how likely it is that so many incidents start with the new variation when it is served and withdrawn in
// turn, if it does not cause them.
func (b *background) chance() float64 {
	if b.with.starts < 2 || b.without.healthy == 0 || b.regular() {
		return 1
	}
	chance := tooMany(b.with, b.without)
	if b.apart[0].times > 0 {
		chance *= recurring
	}
	return chance
}

// regular is true when incidents do not follow each other sooner with the new variation than without it.
func (b *background) regular() bool {
	return b.apart[0].times > 0 && b.apart[1].mean() >= sooner*b.apart[0].mean()
}

// more is true when incidents start more often from a percentage on than below it: the release may add its own.
func (b *background) more() bool {
	if b.regular() {
		return false
	}
	for _, from := range b.levels {
		if from.percentage == 0 {
			continue
		}
		var with, without level
		for _, l := range b.levels {
			if l.percentage >= from.percentage {
				with = with.add(l)
			} else {
				without = without.add(l)
			}
		}
		if with.starts >= oftenAfter && tooMany(with, without) < moreOften/float64(len(b.levels)) {
			return true
		}
	}
	return false
}

// tooMany is the probability that at least so many incidents start on one side, when they start as often on both.
func tooMany(with, without level) float64 {
	all := with.healthy + without.healthy
	if all <= 0 || without.healthy <= 0 {
		return 1
	}
	p, n := with.healthy.Seconds()/all.Seconds(), with.starts+without.starts
	term, fewer := math.Pow(1-p, float64(n)), 0.0
	for i := range with.starts {
		fewer += term
		term *= float64(n-i) / float64(i+1) * p / (1 - p)
	}
	return math.Max(1-fewer, 0)
}

// usual is true when the current incident is like those that the service has without the new variation.
func (b *background) usual() bool {
	if b.now == nil {
		return false
	}
	alike := 0
	for _, s := range b.known {
		if s.like(b.now.peak, b.now.last.Sub(b.now.start)) {
			alike++
			if s.during {
				alike++
			}
		}
	}
	return alike >= usualAfter && !b.more()
}

// had is true when the service had an incident without the new variation that was not better than this one.
func (b *background) had(excess float64, lasted time.Duration) bool {
	return slices.ContainsFunc(b.known, func(s spell) bool { return s.like(excess, lasted) })
}

// followBackground records the incidents of the service, with and without the new variation.
func (r *Release) followBackground(at time.Time) {
	for i, h := range r.health {
		in := r.incident
		idle := r.state.Percentage == 0 && (r.state.Status == StatusWatching ||
			r.inState > r.plan.Settle+healthWindow+r.monitors[i].delayed() ||
			(in != nil && in.metric == i && !in.cured.IsZero()))
		r.backgrounds[i].observe(at, r.tick, h, r.state.Percentage, idle)
	}
	if served := r.state.Percentage > 0; !served || r.inState <= r.plan.Settle+healthWindow {
		r.well = false
	} else if r.usualIncident() == "" {
		r.well = true
	}
}

// symptom is empty when the service is healthy, or when its incident is a usual one.
func (r *Release) symptom(metric int) string {
	if r.backgrounds[metric].usual() {
		return ""
	}
	return r.health[metric].symptom()
}

// usualIncident describes an incident that the service also has without the new variation.
func (r *Release) usualIncident() string {
	for i, h := range r.health {
		if r.backgrounds[i].usual() {
			if s := h.symptom(); s != "" {
				return s
			}
		}
	}
	return ""
}
