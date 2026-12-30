// Package sidebyside compares this service with the current vendor inside an application that uses OpenFeature.
//
// It is a strategy for the multi-provider of OpenFeature. The application always gets the answer of its current
// provider, without waiting for this service. The comparison strategy of the multi-provider is not enough for a
// migration: when one provider fails it serves the default value of the application, and a flag that only one provider
// knows is not reported.
package sidebyside

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	of "github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/multi"
)

const (
	defaultTimeout     = 2 * time.Second
	defaultMaxInFlight = 100
)

// Result is the outcome of one comparison.
type Result string

// Results of a comparison.
const (
	Same      Result = "same"
	Different Result = "different"
	// Missing is a flag that the current provider serves and that the candidate does not have.
	Missing Result = "missing"
	// Failed is a candidate that did not answer. Nothing is proven for this evaluation.
	Failed Result = "failed"
	// Skipped is an evaluation that was not compared, because too many comparisons were already running.
	Skipped Result = "skipped"
)

// Comparison is what was compared for one evaluation. Context can hold personal data: think before logging it.
type Comparison struct {
	Result             Result
	Flag               string
	Context            of.FlattenedContext
	Current, Candidate any
	Err                error
}

// Options of the strategy.
type Options struct {
	// Current is the name of the provider that answers the application. Every other provider is a candidate.
	Current string
	// Report receives every comparison. It is called from several goroutines.
	Report func(Comparison)
	// Timeout of a candidate, 2 seconds by default.
	Timeout time.Duration
	// MaxInFlight bounds the comparisons running at the same time, 100 by default.
	MaxInFlight int
}

// Strategy returns the strategy to give to multi.WithCustomStrategy, with multi.StrategyCustom.
func Strategy(o Options) multi.StrategyConstructor {
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.MaxInFlight <= 0 {
		o.MaxInFlight = defaultMaxInFlight
	}
	slots := make(chan struct{}, o.MaxInFlight)
	return func(providers []multi.NamedProvider) multi.StrategyFn[multi.FlagTypes] {
		var current multi.NamedProvider
		var candidates []multi.NamedProvider
		for _, p := range providers {
			if p.Name() == o.Current {
				current = p
			} else {
				candidates = append(candidates, p)
			}
		}
		return func(ctx context.Context, flag string, defaultValue multi.FlagTypes, evalCtx of.FlattenedContext,
		) of.GenericResolutionDetail[multi.FlagTypes] {
			if current == nil {
				return multi.BuildDefaultResult(multi.StrategyCustom, defaultValue,
					of.NewProviderFatalResolutionError("there is no provider named "+o.Current))
			}
			answer := multi.Evaluate(ctx, current, flag, defaultValue, evalCtx)
			if o.Report == nil {
				return answer
			}
			for _, candidate := range candidates {
				c := Comparison{Flag: flag, Context: evalCtx, Current: answer.Value}
				select {
				case slots <- struct{}{}:
				default:
					c.Result = Skipped
					o.Report(c)
					continue
				}
				go func() {
					defer func() { <-slots }()
					// The request of the application can end before the comparison.
					ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.Timeout)
					defer cancel()
					other := multi.Evaluate(ctx, candidate, flag, defaultValue, evalCtx)
					c.Candidate, c.Err = other.Value, other.Error()
					c.Result = compare(answer, other)
					o.Report(c)
				}()
			}
			return answer
		}
	}
}

func compare(current, candidate of.GenericResolutionDetail[multi.FlagTypes]) Result {
	code := candidate.ResolutionDetail().ErrorCode
	switch {
	case code == of.FlagNotFoundCode && current.Error() == nil && current.Variant != "":
		return Missing
	case candidate.Error() != nil && code != of.FlagNotFoundCode && current.Error() == nil:
		return Failed
	case !sameValue(current.Value, candidate.Value):
		return Different
	}
	return Same
}

// sameValue compares in JSON, because providers use different Go types for the same number or object.
func sameValue(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}
