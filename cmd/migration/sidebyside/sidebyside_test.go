package sidebyside_test

import (
	"context"
	"testing"
	"time"

	of "github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/multi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/sidebyside"
)

// fake answers every flag with the same value.
type fake struct {
	of.NoopProvider
	value   any
	variant string
	err     of.ResolutionError
	block   bool
}

func (f fake) ObjectEvaluation(ctx context.Context, _ string, def any, _ of.FlattenedContext) of.InterfaceResolutionDetail {
	if f.block {
		<-ctx.Done()
		return of.InterfaceResolutionDetail{Value: def, ProviderResolutionDetail: of.ProviderResolutionDetail{
			ResolutionError: of.NewGeneralResolutionError(ctx.Err().Error())}}
	}
	if f.err.Error() != (of.ResolutionError{}).Error() {
		return of.InterfaceResolutionDetail{Value: def,
			ProviderResolutionDetail: of.ProviderResolutionDetail{ResolutionError: f.err}}
	}
	return of.InterfaceResolutionDetail{Value: f.value,
		ProviderResolutionDetail: of.ProviderResolutionDetail{Variant: f.variant}}
}

func TestStrategy(t *testing.T) {
	notFound := of.NewFlagNotFoundResolutionError("no")
	def := map[string]any{"default": true}
	vendor := fake{value: map[string]any{"size": 3}, variant: "1"}
	tests := []struct {
		name               string
		current, candidate fake
		want               any
		result             sidebyside.Result
	}{
		{"same object, other number type", vendor, fake{value: map[string]any{"size": 3.0}, variant: "a"},
			vendor.value, sidebyside.Same},
		{"different", vendor, fake{value: "x"}, vendor.value, sidebyside.Different},
		{"candidate fails", vendor, fake{err: of.NewGeneralResolutionError("down")}, vendor.value, sidebyside.Failed},
		{"candidate is stuck", vendor, fake{block: true}, vendor.value, sidebyside.Failed},
		{"candidate lacks the flag", vendor, fake{err: notFound}, vendor.value, sidebyside.Missing},
		{"candidate lacks a flag whose value is the default", fake{value: def, variant: "0"}, fake{err: notFound},
			def, sidebyside.Missing},
		{"both serve the default value", fake{value: def}, fake{err: notFound}, def, sidebyside.Same},
		{"nobody has the flag", fake{err: notFound}, fake{err: notFound}, def, sidebyside.Same},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := make(chan sidebyside.Comparison, 1)
			p, err := multi.NewProvider(multi.StrategyCustom,
				multi.WithProvider("goff", tt.candidate), multi.WithProvider("vendor", tt.current),
				multi.WithCustomStrategy(sidebyside.Strategy(sidebyside.Options{
					Current: "vendor", Timeout: 50 * time.Millisecond,
					Report: func(c sidebyside.Comparison) { got <- c },
				})))
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			answer := p.ObjectEvaluation(ctx, "flag", map[string]any{"default": true}, nil)
			cancel() // the request of the application is over
			assert.Equal(t, tt.want, answer.Value)
			assert.Equal(t, tt.result, (<-got).Result)
		})
	}
}

func TestStrategyLimit(t *testing.T) {
	got := make(chan sidebyside.Comparison, 2)
	p, err := multi.NewProvider(multi.StrategyCustom,
		multi.WithProvider("vendor", fake{value: "a"}), multi.WithProvider("goff", fake{block: true}),
		multi.WithCustomStrategy(sidebyside.Strategy(sidebyside.Options{
			Current: "vendor", MaxInFlight: 1, Timeout: 200 * time.Millisecond,
			Report: func(c sidebyside.Comparison) { got <- c },
		})))
	require.NoError(t, err)
	p.ObjectEvaluation(t.Context(), "flag", map[string]any{"default": true}, nil)
	p.ObjectEvaluation(t.Context(), "flag", map[string]any{"default": true}, nil)
	assert.Equal(t, sidebyside.Skipped, (<-got).Result)
	assert.Equal(t, sidebyside.Failed, (<-got).Result)
}
