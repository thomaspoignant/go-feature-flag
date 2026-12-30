package mock

import (
	"context"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/flagset"
	"github.com/thomaspoignant/go-feature-flag/exporter"
	"github.com/thomaspoignant/go-feature-flag/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/flagstate"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/model"
)

// FlagsetClient is a flagset.Client that is not a *ffclient.GoFeatureFlag: it returns fixed evaluation results.
type FlagsetClient struct {
	Variation  model.RawVarResult
	FlagStates flagstate.AllFlags
}

var _ flagset.Client = (*FlagsetClient)(nil)

func (c *FlagsetClient) RawVariation(_ string, _ ffcontext.Context, _ any) (model.RawVarResult, error) {
	return c.Variation, nil
}

func (c *FlagsetClient) GetFlagStates(_ ffcontext.Context, _ []string) flagstate.AllFlags {
	return c.FlagStates
}

func (c *FlagsetClient) AllFlagsState(_ ffcontext.Context) flagstate.AllFlags {
	return c.FlagStates
}

func (c *FlagsetClient) CollectEventData(_ exporter.FeatureEvent) {
	// nothing to do
}

func (c *FlagsetClient) CollectTrackingEventData(_ exporter.TrackingEvent) {
	// nothing to do
}

func (c *FlagsetClient) GetFlagsFromCache() (map[string]flag.Flag, error) {
	return nil, nil
}

func (c *FlagsetClient) GetFlagsFromCacheWithContext(_ context.Context) (map[string]flag.Flag, error) {
	return nil, nil
}

func (c *FlagsetClient) GetCacheRefreshDate() time.Time {
	return time.Time{}
}

func (c *FlagsetClient) GetEvaluationContextEnrichment() map[string]any {
	return nil
}

func (c *FlagsetClient) ForceRefresh() bool {
	return true
}
