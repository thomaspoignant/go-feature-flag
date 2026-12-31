// Package source reads the telemetry of the guarded rollouts, from Prometheus and from OpenTelemetry traces.
package source

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
)

type combined []guard.Source

// Combine polls several sources at the same time and merges what they observe, for the plans that mix them.
//
// The error of a source is only returned when no source could be read: otherwise its metrics are just missing.
func Combine(sources ...guard.Source) guard.Source {
	if len(sources) == 1 {
		return sources[0]
	}
	return combined(sources)
}

// Poll implements guard.Source.
func (c combined) Poll(ctx context.Context, now time.Time) (engine.Observation, error) {
	observations, errs := make([]engine.Observation, len(c)), make([]error, len(c))
	var wg sync.WaitGroup
	for i, s := range c {
		wg.Go(func() {
			errs[i] = protect(func() (err error) {
				observations[i], err = s.Poll(ctx, now)
				return err
			})
		})
	}
	wg.Wait()
	out, failed := engine.Observation{At: now, Samples: map[string]engine.Sample{}}, 0
	for i, o := range observations {
		if errs[i] != nil {
			failed++
			continue
		}
		for name, sample := range o.Samples {
			out.Samples[name] = sample
		}
		// The exposures are compared with the reports, so a source that has both wins.
		if out.Exposures == nil || (out.Reports == nil && o.Reports != nil) {
			out.Exposures, out.Reports = o.Exposures, o.Reports
		}
	}
	if failed > 0 && failed == len(c) {
		return out, errors.Join(errs...)
	}
	return out, nil
}

// Close implements guard.Source.
func (c combined) Close() {
	for _, s := range c {
		s.Close()
	}
}

// arm returns the arm of a variation, or nil when it is not part of the release.
func arm(p plan.GuardedRollout, s *engine.Sample, variation string) *engine.Arm {
	switch variation {
	case p.From:
		return &s.Control
	case p.To:
		return &s.Treatment
	}
	return nil
}

// protect turns a panic into an error: a bug here must not stop a relay proxy that serves flags.
func protect(f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("unexpected error in a source: %v", p)
		}
	}()
	return f()
}
