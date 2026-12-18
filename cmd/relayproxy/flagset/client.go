// Package flagset defines what the relay proxy needs from the client that serves a flagset.
package flagset

import (
	"context"
	"time"

	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/exporter"
	"github.com/thomaspoignant/go-feature-flag/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/flagstate"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/model"
)

// Client serves the flags of one flagset: the relay proxy handlers evaluate flags, read the flag cache and
// collect events through it. *ffclient.GoFeatureFlag implements it. A program that embeds the relay proxy
// handlers can serve a flagset through another implementation, for example one that loads its flags itself.
type Client interface {
	// RawVariation evaluates a flag without checking the type of its value.
	RawVariation(flagKey string, ctx ffcontext.Context, sdkDefaultValue any) (model.RawVarResult, error)
	// GetFlagStates evaluates the flags in flagsToEvaluate, or every flag when it is empty.
	GetFlagStates(evaluationCtx ffcontext.Context, flagsToEvaluate []string) flagstate.AllFlags
	// AllFlagsState evaluates every flag.
	AllFlagsState(evaluationCtx ffcontext.Context) flagstate.AllFlags
	// CollectEventData records an evaluation event sent by a client of the relay proxy.
	CollectEventData(event exporter.FeatureEvent)
	// CollectTrackingEventData records a tracking event sent by a client of the relay proxy.
	CollectTrackingEventData(event exporter.TrackingEvent)
	// GetFlagsFromCache returns every flag currently loaded.
	GetFlagsFromCache() (map[string]flag.Flag, error)
	// GetFlagsFromCacheWithContext returns every flag currently loaded.
	GetFlagsFromCacheWithContext(ctx context.Context) (map[string]flag.Flag, error)
	// GetCacheRefreshDate returns when the flags were last loaded, the zero time before the first load.
	GetCacheRefreshDate() time.Time
	// GetEvaluationContextEnrichment returns the attributes added to every evaluation context.
	GetEvaluationContextEnrichment() map[string]any
	// ForceRefresh retrieves the flags again now, and returns false if that failed.
	ForceRefresh() bool
}

var _ Client = (*ffclient.GoFeatureFlag)(nil)
