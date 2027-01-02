package engine

import (
	"math"
	"slices"
	"time"
)

// sales tells lost conversions from late ones when only the numbers of visits and conversions are known. A conversion
// comes some time after its visit, and nobody knows how long: after a raise most of the conversions still come from the
// visits of before, which looks like a new variation that sells nothing. So the time is not assumed, it is a part of
// what a harmless release can be: any mixture of the lags below. The evidence of a loss is how much better it explains
// the conversions than the lags that explain them the best without a loss.
type sales struct {
	opened  time.Time // the current block
	current Counts
	lags    []lagFilter
	blocks  []saleBlock
	steps   []time.Time // when the percentage changed
	rate    float64     // visits per second at the beginning
	delay   float64     // seconds after which few conversions come, 0 when nobody knows
	tails   []float64   // for each lag, the share of the conversions that come after the delay

	harmless fit
	lost     fit
	since    time.Time // the start of the loss
	value    float64   // the evidence of a loss
	counts   Counts    // the visits that convert since then, and their conversions
	power    float64   // the evidence expected if lostConversions were lost
	batch    float64   // how many conversions come together, at least 1
}

// saleBlock is a few seconds: the conversions, and the visits that they come from for each lag.
type saleBlock struct {
	from, at    time.Time
	old, recent float64 // conversions of both variations
	visits      []Counts
}

// fit is a mixture of lags, and the share of its conversions that the new variation keeps.
type fit struct {
	weights []float64
	kept    float64
}

// lagFilter gives the visits back when they convert, after one or several stages of the same average time.
type lagFilter struct {
	mean   float64 // seconds of each stage, 0 converts at once
	stages []Counts
}

const (
	saleBlockTime = 5 * time.Second
	// mostSaleBlocks is how many blocks are kept: above it the old ones are merged two by two.
	mostSaleBlocks = 240
	// peakedStages is how many stages make a lag that is about the same for everybody.
	peakedStages = 5
	// luckyFit is the evidence that the choice of the best start and of the best lags brings by chance.
	luckyFit = 2.5
	// fitRounds is how many times a fit gets better for each block, fitMore when its evidence is about to matter.
	fitRounds, fitMore = 6, 200
	// mostLate is how many conversions can come after the delay that the plan says.
	mostLate = 0.1
	// leastBatch is how many conversions have to come together to count as one: less than that is often chance.
	leastBatch = 3
	// mostKept is how many times more the new variation can sell.
	mostKept = 10
)

var (
	// lagMeans are in seconds, for lags that are spread and for the ones that are about the same for everybody.
	lagMeans    = []float64{8, 20, 50, 120, 300, 750, 2000}
	peakedMeans = []float64{20, 40, 80, 160, 320, 640, 1280}
)

func (f *lagFilter) spread(in Counts, seconds float64) Counts {
	if f.mean == 0 {
		return in
	}
	left := math.Exp(-seconds / f.mean)
	part := (1 - left) * f.mean / seconds // what comes during the block is still there at its end
	for i, before := range f.stages {
		f.stages[i] = before.scale(left).add(in.scale(part))
		in = before.scale(1 - left).add(in.scale(1 - part))
	}
	return in
}

// tail is the share that takes longer than a time.
func (f *lagFilter) tail(seconds float64) float64 {
	if f.mean == 0 {
		return 0
	}
	term, out := math.Exp(-seconds/f.mean), 0.0
	for i := range f.stages {
		out += term
		term *= seconds / f.mean / float64(i+1)
	}
	return out
}

// limit makes the lags agree with the delay of the plan: the long ones weigh less.
func (s *sales) limit(weights []float64) {
	var short, long, shortTail, longTail float64
	for i, w := range weights {
		if s.tails[i] <= mostLate {
			short, shortTail = short+w, shortTail+w*s.tails[i]
		} else {
			long, longTail = long+w, longTail+w*s.tails[i]
		}
	}
	if s.delay == 0 || shortTail+longTail <= mostLate {
		return
	}
	average := shortTail / short
	less := (mostLate - average) / (longTail - long*average)
	more := (1 - less*long) / short
	for i := range weights {
		if s.tails[i] <= mostLate {
			weights[i] *= more
		} else {
			weights[i] *= less
		}
	}
}

// start assumes that the visits came like this for ever.
func (s *sales) start(in Counts, seconds float64) {
	s.rate = (in.ControlTotal + in.TreatmentTotal) / seconds
	s.lags = []lagFilter{{}}
	for _, mean := range lagMeans {
		s.lags = append(s.lags, lagFilter{mean, make([]Counts, 1)})
	}
	for _, mean := range peakedMeans {
		s.lags = append(s.lags, lagFilter{mean / peakedStages, make([]Counts, peakedStages)})
	}
	for _, f := range s.lags {
		for i := range f.stages {
			f.stages[i] = in.scale(f.mean / seconds)
		}
	}
	s.tails = s.tails[:0]
	for i := range s.lags {
		s.tails = append(s.tails, s.lags[i].tail(s.delay))
	}
	s.tails = append(s.tails, 1)
	for _, f := range []*fit{&s.harmless, &s.lost} {
		f.weights, f.kept = make([]float64, len(s.lags)+1), 1
		for i := range f.weights {
			f.weights[i] = 1 / float64(len(f.weights))
		}
		s.limit(f.weights)
	}
}

// observe adds a tick, and looks for a loss at the end of each block.
func (s *sales) observe(at time.Time, c Counts, tolerance, temper, enough float64) {
	if s.opened.IsZero() {
		s.opened = at
		return // nobody knows how long this one is
	}
	s.current = s.current.add(c)
	seconds := at.Sub(s.opened).Seconds()
	if seconds < saleBlockTime.Seconds() || c.ControlTotal+c.TreatmentTotal == 0 {
		return
	}
	c = s.current
	if s.lags == nil {
		s.start(c, seconds)
	}
	b := saleBlock{from: s.opened, at: at, old: c.ControlBad, recent: c.TreatmentBad}
	c.ControlBad, c.TreatmentBad = 0, 0
	for i := range s.lags {
		b.visits = append(b.visits, s.lags[i].spread(c, seconds))
	}
	// some convert hours later: their visit was before the release
	b.visits = append(b.visits, Counts{ControlTotal: s.rate * seconds})
	s.opened, s.current = at, Counts{}
	s.blocks = append(s.blocks, b)
	s.merge()
	s.judge(tolerance, temper, enough)
}

func (s *sales) merge() {
	if len(s.blocks) <= mostSaleBlocks {
		return
	}
	half := s.blocks[:mostSaleBlocks/2]
	merged := make([]saleBlock, 0, mostSaleBlocks)
	for i := 0; i+1 < len(half); i += 2 {
		a, b := half[i], half[i+1]
		a.at, a.old, a.recent = b.at, a.old+b.old, a.recent+b.recent
		for k := range a.visits {
			a.visits[k] = a.visits[k].add(b.visits[k])
		}
		merged = append(merged, a)
	}
	s.blocks = append(merged, s.blocks[len(half):]...)
}

// step announces that the percentage changed.
func (s *sales) step(at time.Time) { s.steps = append(s.steps, at) }

// expected is the visits that convert during a block.
func (f *fit) expected(b *saleBlock) (c Counts) {
	for k, w := range f.weights {
		c.ControlTotal += w * b.visits[k].ControlTotal
		c.TreatmentTotal += w * b.visits[k].TreatmentTotal
	}
	return c
}

const neverZero = 1e-9

// split is the log-likelihood of how the conversions of a block are split.
func (b *saleBlock) split(c Counts, kept float64) float64 {
	old, recent := c.ControlTotal, c.TreatmentTotal*kept
	least := neverZero + 1e-4*(old+recent)
	old, recent = max(old, least), max(recent, least)
	return b.old*math.Log(old/(old+recent)) + b.recent*math.Log(recent/(old+recent))
}

// improve makes a fit better: each round increases the likelihood. Before from, nothing is lost.
func (s *sales) improve(f *fit, from int, low, high float64, rounds int) float64 {
	n := len(f.weights)
	up, down := make([]float64, n), make([]float64, n)
	log := 0.0
	for round := range rounds + 1 {
		clear(up)
		clear(down)
		log = 0
		kept, lostUp, lostDown := f.kept, 0.0, 0.0
		for i := range s.blocks {
			b := &s.blocks[i]
			sold := b.old + b.recent
			if sold == 0 {
				continue
			}
			c := f.expected(b)
			k := 1.0
			if i >= from {
				k = kept
			}
			log += b.split(c, k)
			if round == rounds {
				continue
			}
			all := c.ControlTotal + k*c.TreatmentTotal + neverZero
			a, t, d := b.old/(c.ControlTotal+neverZero), b.recent/(c.TreatmentTotal+neverZero), sold/all
			for j, v := range b.visits {
				up[j] += a*v.ControlTotal + t*v.TreatmentTotal
				down[j] += d * (v.ControlTotal + k*v.TreatmentTotal)
			}
			if i >= from {
				lostUp += b.recent
				lostDown += d * c.TreatmentTotal
			}
		}
		if round == rounds {
			break
		}
		sum := 0.0
		for j := range f.weights {
			if down[j] > 0 {
				f.weights[j] *= up[j] / down[j]
			}
			sum += f.weights[j]
		}
		for j := range f.weights {
			f.weights[j] = max(f.weights[j]/sum, 1e-7) // it can come back
		}
		s.limit(f.weights)
		if lostDown > 0 {
			f.kept = within(lostUp/lostDown, low, high)
		}
	}
	return log
}

// starts are the blocks where a loss can begin.
func (s *sales) starts() []int {
	out := []int{0}
	after := func(at time.Time) {
		i, _ := slices.BinarySearchFunc(s.blocks, at, func(b saleBlock, at time.Time) int { return b.at.Compare(at) })
		if i < len(s.blocks) && !slices.Contains(out, i) {
			out = append(out, i)
		}
	}
	for _, at := range s.steps {
		after(at)
	}
	last := s.blocks[len(s.blocks)-1].at
	for ago := 15 * time.Second; ago < last.Sub(s.blocks[0].from); ago *= 2 {
		after(last.Add(-ago))
	}
	return out
}

// judge compares the best explanations, with and without a loss.
func (s *sales) judge(tolerance, temper, enough float64) {
	if len(s.steps) == 0 {
		return
	}
	s.batch = s.batches()
	temper *= s.batch
	harmless := func(rounds int) float64 { return s.improve(&s.harmless, 0, 1-tolerance, mostKept, rounds) }
	without := harmless(fitRounds)
	best, from := math.Inf(-1), 0
	lost := s.lost
	for _, start := range s.starts() {
		if f := s.loss(start, tolerance); f.log > best {
			best, from, lost.kept = f.log, start, f.kept
		}
	}
	lost.weights = slices.Clone(s.harmless.weights)
	with := s.improve(&lost, from, 0, 1-tolerance, fitRounds)
	// the lags that explain a loss can be others: go on from the last ones too
	again := fit{slices.Clone(s.lost.weights), min(s.lost.kept, 1-tolerance)}
	if log := s.improve(&again, from, 0, 1-tolerance, fitRounds); log > with {
		with, lost = log, again
	}
	if (with-without)/temper-luckyFit >= enough {
		without = harmless(fitMore)
	}
	s.lost, s.since = lost, s.blocks[from].from
	// The time it takes can change during the release, which no mixture explains: the whole service has to tell too.
	// With a delay it has less to tell, and not nothing: the delay can be wrong.
	least := leastMoved
	if s.delay > 0 {
		least = leastMovedKnown
	}
	s.value = within((with-without)/temper-luckyFit, 0, enough-least) + s.moved(tolerance, temper)
	s.power = 0
	tolerated := 1 / (1 - tolerance)
	for i := range s.blocks {
		b := &s.blocks[i]
		if expected, enough := s.harmless.expected(b).share(); enough || expected < 1 {
			null, lost := shifted(expected, tolerated), shifted(expected, 1/(1-lostConversions))
			s.power += (b.old + b.recent) / temper * divergence(lost, null)
		}
	}
	s.counts = Counts{}
	for i := range s.blocks[from:] {
		b := &s.blocks[from+i]
		c := s.lost.expected(b)
		c.ControlBad, c.TreatmentBad = b.old, b.recent
		s.counts = s.counts.add(c)
	}
}

type loss struct{ log, kept float64 }

// batches is how many conversions come together: a job can report the ones of several minutes at once, and then each
// run of it is one piece of evidence, however many it reports. It is how much the conversions go up and back down from
// one moment to the next, compared with conversions that come one by one. What goes down and stays there, like a loss,
// does not count, nor does what a change of the percentage can explain. Several blocks together tell about a run that
// takes long.
func (s *sales) batches() float64 {
	sold, visits := 0.0, 0.0
	for i := range s.blocks {
		sold, visits = sold+s.blocks[i].sold(), visits+s.blocks[i].visited()
	}
	// what was sold and what was expected until each block
	more, usual := make([]float64, len(s.blocks)+1), make([]float64, len(s.blocks)+1)
	for i := range s.blocks {
		expected := s.blocks[i].visited() * sold / visits
		more[i+1], usual[i+1] = more[i]+s.blocks[i].sold()-expected, usual[i]+expected
	}
	out := 1.0
	for _, n := range []int{1, 2, 4} {
		sum, all := 0.0, 0.0
		for i := 0; i+3*n < len(more); i++ {
			if s.stepped(s.blocks[i].from, s.blocks[i+3*n-1].at) {
				continue
			}
			a, b, c := more[i+n]-more[i], more[i+2*n]-more[i+n], more[i+3*n]-more[i+2*n]
			sum -= (b - a) * (c - b)
			all += usual[i+2*n] - usual[i+n]
		}
		if all > 0 {
			out = math.Max(out, sum/all)
		}
	}
	if out < leastBatch {
		return 1
	}
	return out
}

// stepped is true when the percentage changed between two times, or so soon before that it still shows.
func (s *sales) stepped(from, to time.Time) bool {
	return slices.ContainsFunc(s.steps, func(at time.Time) bool {
		return at.Before(to) && at.Add(movedSettle).After(from)
	})
}

func (b *saleBlock) sold() float64    { return b.old + b.recent }
func (b *saleBlock) visited() float64 { return b.visits[0].ControlTotal + b.visits[0].TreatmentTotal }

// loss is the best one from a start, for the lags of the harmless explanation.
func (s *sales) loss(from int, tolerance float64) loss {
	expected := make([]Counts, len(s.blocks))
	for i := range s.blocks {
		expected[i] = s.harmless.expected(&s.blocks[i])
	}
	kept := 1 - tolerance
	for range 8 {
		up, down := 0.0, 0.0
		for i := from; i < len(s.blocks); i++ {
			b, c := &s.blocks[i], expected[i]
			up += b.recent
			down += (b.old + b.recent) * c.TreatmentTotal / (c.ControlTotal + kept*c.TreatmentTotal + neverZero)
		}
		if down > 0 {
			kept = within(up/down, 0, 1-tolerance)
		}
	}
	log := 0.0
	for i := range s.blocks {
		k := 1.0
		if i >= from {
			k = kept
		}
		log += s.blocks[i].split(expected[i], k)
	}
	return loss{log, kept}
}

// The conversions of all the users together do not depend on the lag: if they are only late, nothing happens to them
// when the percentage changes. They fall at each raise and come back at each withdrawal if they are lost.
const (
	// movedBefore and movedAfter are how long they are compared, and movedSettle when they start to change.
	movedBefore, movedSettle, movedAfter = 70 * time.Second, 20 * time.Second, 110 * time.Second
	// mostMoved is the most that one change can prove: something else may have happened at the same time.
	mostMoved = 3.0
	// leastMoved is what the whole service has to prove in any case.
	leastMoved = 2.5
	// leastMovedKnown is the same when the plan says how late the conversions are.
	leastMovedKnown = 1.0
	// wanders is how much the conversions change for no reason within minutes.
	wanders = 0.06
)

// around is what happened before and after a change of the percentage: the conversions, the visits with the new
// variation and with both, and for some lags the visits that convert.
type around struct {
	sold, with, all [2]float64
	visits          [][2]float64
}

// moved is the evidence that the conversions of the whole service follow the percentage.
func (s *sales) moved(tolerance, temper float64) float64 {
	changes := make([]around, 0, len(s.steps))
	for _, at := range s.steps {
		if c, ok := s.around(at); ok {
			changes = append(changes, c)
		}
	}
	best := 0.0
	for kept := 0.0; kept < 1-tolerance-0.05; kept += 0.1 {
		sum := 0.0
		for i := len(changes) - 1; i >= 0; i-- { // the loss may have started at any of them
			sum += changes[i].support(kept, temper)
			best = max(best, sum-1)
		}
	}
	return best
}

func (s *sales) around(at time.Time) (c around, ok bool) {
	lags := []int{0, 3, 5, len(s.lags)}
	c.visits = make([][2]float64, len(lags))
	first, _ := slices.BinarySearchFunc(s.blocks, at.Add(-movedBefore),
		func(b saleBlock, at time.Time) int { return b.from.Compare(at) })
	for i := first; i < len(s.blocks) && !s.blocks[i].at.After(at.Add(movedAfter)); i++ {
		b, side := &s.blocks[i], 0
		switch {
		case !b.at.After(at.Add(saleBlockTime / 2)):
		case !b.from.Before(at.Add(movedSettle)):
			side = 1
		default:
			continue
		}
		c.sold[side] += b.old + b.recent
		c.with[side] += b.visits[0].TreatmentTotal
		c.all[side] += b.visits[0].ControlTotal + b.visits[0].TreatmentTotal
		for k, lag := range lags {
			c.visits[k][side] += b.visits[lag].ControlTotal + b.visits[lag].TreatmentTotal
		}
	}
	ok = min(c.all[0], c.all[1]) > 0 && c.sold[0]+c.sold[1] >= lagConversions
	return c, ok
}

// support is the log-likelihood ratio of what the conversions did around a change, for a loss and for none, whatever
// the lag of the visits that they come from.
func (c *around) support(kept, temper float64) float64 {
	sells := func(side int) float64 { return 1 - c.with[side]/c.all[side]*(1-kept) }
	expected := math.Log(sells(1) / sells(0))
	variance := temper*(1/(c.sold[0]+0.5)+1/(c.sold[1]+0.5)) + 2*wanders*wanders
	least := mostMoved
	for _, visits := range c.visits {
		if min(visits[0], visits[1]) == 0 {
			return 0
		}
		seen := math.Log((c.sold[1] + 0.5) / visits[1] * visits[0] / (c.sold[0] + 0.5))
		least = min(least, expected*(seen-expected/2)/variance)
	}
	return least
}

// returning is the evidence that a withdrawal brings if the new variation only keeps a share of its conversions.
func (s *sales) returning(kept float64) float64 {
	if len(s.blocks) == 0 {
		return 0
	}
	last := s.blocks[len(s.blocks)-1]
	before := last.at.Add(-movedBefore)
	sold, with, all := 0.0, 0.0, 0.0
	for i := range s.blocks {
		if b := &s.blocks[i]; !b.from.Before(before) {
			sold += b.old + b.recent
			with += b.visits[0].TreatmentTotal
			all += b.visits[0].ControlTotal + b.visits[0].TreatmentTotal
		}
	}
	if sold < lagConversions/2 || all == 0 {
		return 0
	}
	back := math.Log(1 - with/all*(1-within(kept, 0, 1)) + neverZero)
	return back * back / 2 / (conversionTemper*max(s.batch, 1)*2/sold + 2*wanders*wanders)
}

// compared is what the last check needs: the visits that convert, whatever the time they take, and their conversions.
func (s *sales) compared(from time.Time) (out []compared) {
	for i := range s.blocks {
		if b := &s.blocks[i]; !b.from.Before(from) {
			c := s.harmless.expected(b)
			c.ControlBad, c.TreatmentBad = b.old, b.recent
			out = append(out, compared{b.from, b.at, []Counts{c}})
		}
	}
	return out
}
