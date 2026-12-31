package engine

import (
	"math"
	"sort"
	"time"
)

// ledger remembers the outcomes of both variations together. A few users who fail, are slow or buy a lot move from one
// variation to the other when the percentage changes: the variations differ, but the service as a whole does not.
// A harmful release changes the whole service by what it breaks.
type ledger struct{ rows []row }

type row struct {
	at    time.Time
	total float64   // cumulative
	bad   []float64 // cumulative, one per latency bound or a single one
}

const (
	ledgerMemory = 15 * time.Minute
	// ledgerPast is how far before the harm the service is looked at.
	ledgerPast = 5 * time.Minute
	// ledgerBlock is the grain used to measure how much the outcomes vary by themselves.
	ledgerBlock = 20 * time.Second
	// steadyPrior is how many blocks without any variation are assumed.
	steadyPrior = 3
)

func (l *ledger) add(at time.Time, total float64, bad ...float64) {
	next := row{at: at, total: total, bad: bad}
	if n := len(l.rows); n > 0 && len(l.rows[n-1].bad) == len(bad) {
		next.total += l.rows[n-1].total
		for i, b := range l.rows[n-1].bad {
			next.bad[i] += b
		}
	} else {
		l.rows = l.rows[:0]
	}
	l.rows = append(l.rows, next)
	if n := len(l.rows); n > 64 && at.Sub(l.rows[n/2].at) > ledgerMemory {
		l.rows = append([]row(nil), l.rows[n/2:]...)
	}
}

// sum returns the outcomes after from, up to to.
func (l *ledger) sum(from, to time.Time, column int) (total, bad float64) {
	index := func(t time.Time) int {
		return sort.Search(len(l.rows), func(i int) bool { return l.rows[i].at.After(t) }) - 1
	}
	a, b := index(from), index(to)
	if b < 0 || b <= a || column < 0 || column >= len(l.rows[b].bad) {
		return 0, 0
	}
	total, bad = l.rows[b].total, l.rows[b].bad[column]
	if a < 0 {
		a = 0 // the first row is lost: what it adds is unknown
	}
	return total - l.rows[a].total, bad - l.rows[a].bad[column]
}

// window is a period, its start is excluded.
type window struct{ from, to time.Time }

// support tells if the whole service was different with and without the new variation, as much as a run of evidence
// claims, or not at all. It is a log-likelihood ratio: positive when the claim is right, negative when users only moved
// from one variation to the other.
func (l *ledger) support(claim float64, with, without window, column int) float64 {
	n0, x0 := l.sum(without.from, without.to, column)
	n1, x1 := l.sum(with.from, with.to, column)
	if n0 <= 0 || n1 <= 0 {
		return 0
	}
	first, last := without, with
	if first.from.After(last.from) {
		first, last = with, without
	}
	return likelier(claim, n0, x0, n1, x1) / math.Max(l.steadiness(first, column), l.dispersion(last, column))
}

// power is the support expected if the claim is right, after watching n0 outcomes without the new variation.
func (l *ledger) power(claim float64, with window, n0 float64, column int) float64 {
	n1, x1 := l.sum(with.from, with.to, column)
	if n1 <= 0 {
		return 0
	}
	x0 := math.Max(x1/n1-claim, 0) * n0
	return likelier(claim, n0, x0, n1, x1) / l.steadiness(with, column)
}

// steadiness is the dispersion of a window and of what precedes it. They are measured apart: a harm that starts with
// the window is not noise.
func (l *ledger) steadiness(w window, column int) float64 {
	return math.Max(l.dispersion(window{w.from.Add(-ledgerPast), w.from}, column), l.dispersion(w, column))
}

// likelier compares a rate that is higher by claim in n1 than in n0 with a common rate, given x0+x1.
func likelier(claim, n0, x0, n1, x1 float64) float64 {
	base := math.Max(x0+x1-claim*n1, 0.5) / (n0 + n1)
	ratio := math.Max(1+claim/base, 0.01)
	return x1*math.Log(ratio) - (x0+x1)*math.Log((n0+n1*ratio)/(n0+n1))
}

// dispersion is how much more the outcomes vary from block to block than independent ones, at least 1.
func (l *ledger) dispersion(w window, column int) float64 {
	total, bad := l.sum(w.from, w.to, column)
	rate := (bad + 0.5) / (total + 1)
	chi2, blocks := 0.0, 0.0
	for from := w.from; from.Before(w.to); from = from.Add(ledgerBlock) {
		to := from.Add(ledgerBlock)
		if to.After(w.to) {
			to = w.to
		}
		n, x := l.sum(from, to, column)
		if n*rate < 1 {
			continue
		}
		chi2 += (x - n*rate) * (x - n*rate) / (n * rate)
		blocks++
	}
	return math.Max(1, (chi2+steadyPrior)/(math.Max(blocks-1, 0)+steadyPrior))
}
