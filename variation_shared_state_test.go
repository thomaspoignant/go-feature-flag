package ffclient_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/exporter"
	"github.com/thomaspoignant/go-feature-flag/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/retriever/fileretriever"
	"github.com/thomaspoignant/go-feature-flag/testutils/mock"
)

const enrichedFlagConfig = `
enriched-flag:
  variations:
    on: true
    off: false
  targeting:
    - query: env eq "production" or region eq "eu"
      variation: on
  defaultRule:
    variation: off
`

// TestEnrichment_DoesNotModifySharedState evaluates one shared context from several goroutines
// with an enrichment configured, and checks that the enrichment is applied without writing into
// the caller's context or into the client configuration. Run with -race.
func TestEnrichment_DoesNotModifySharedState(t *testing.T) {
	tests := []struct {
		name        string
		environment string
		enrichment  map[string]any
	}{
		{name: "environment only", environment: "production"},
		{name: "enrichment only", enrichment: map[string]any{"region": "eu"}},
		{name: "environment and enrichment", environment: "production", enrichment: map[string]any{"region": "eu"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flagFile := filepath.Join(t.TempDir(), "flags.yaml")
			require.NoError(t, os.WriteFile(flagFile, []byte(enrichedFlagConfig), 0o600))
			enrichmentBefore := maps.Clone(tt.enrichment)
			goff, err := ffclient.New(ffclient.Config{
				PollingInterval:             time.Minute,
				Retriever:                   &fileretriever.Retriever{Path: flagFile},
				Environment:                 tt.environment,
				EvaluationContextEnrichment: tt.enrichment,
			})
			require.NoError(t, err)
			defer goff.Close()

			sharedCtx := ffcontext.NewEvaluationContextBuilder("tenant-1").AddCustom("plan", "pro").Build()
			ctxBefore, err := json.Marshal(sharedCtx)
			require.NoError(t, err)

			const goroutines = 8
			var wg sync.WaitGroup
			wg.Add(goroutines)
			for range goroutines {
				go func() {
					defer wg.Done()
					for range 50 {
						value, err := goff.BoolVariation("enriched-flag", sharedCtx, false)
						assert.NoError(t, err)
						assert.True(t, value)
						allFlags := goff.AllFlagsState(sharedCtx)
						assert.Equal(t, true, allFlags.GetFlags()["enriched-flag"].Value)
					}
				}()
			}
			wg.Wait()

			ctxAfter, err := json.Marshal(sharedCtx)
			require.NoError(t, err)
			assert.JSONEq(t, string(ctxBefore), string(ctxAfter), "the caller's context must not be modified")
			assert.Equal(t, enrichmentBefore, goff.GetEvaluationContextEnrichment(),
				"the configured enrichment must not be modified")
		})
	}
}

// TestEnrichment_AppliedToFeatureEvents checks that the exported evaluation event is built from the
// enriched context, so an enrichment can still mark events as anonymous or add exporter metadata.
func TestEnrichment_AppliedToFeatureEvents(t *testing.T) {
	flagFile := filepath.Join(t.TempDir(), "flags.yaml")
	require.NoError(t, os.WriteFile(flagFile, []byte(enrichedFlagConfig), 0o600))
	exp := &mock.Exporter{Bulk: true}
	goff, err := ffclient.New(ffclient.Config{
		PollingInterval: time.Minute,
		Retriever:       &fileretriever.Retriever{Path: flagFile},
		EvaluationContextEnrichment: map[string]any{
			"anonymous":     true,
			"gofeatureflag": map[string]any{"exporterMetadata": map[string]any{"region": "eu"}},
		},
		DataExporter: ffclient.DataExporter{
			FlushInterval:    time.Hour,
			MaxEventInMemory: 1000,
			Exporter:         exp,
		},
	})
	require.NoError(t, err)

	evalCtx := ffcontext.NewEvaluationContext("user-1")
	_, err = goff.BoolVariation("enriched-flag", evalCtx, false)
	require.NoError(t, err)
	goff.Close()

	assert.False(t, evalCtx.IsAnonymous(), "the caller's context must not be modified")
	events := exp.GetExportedEvents()
	require.Len(t, events, 1)
	event, ok := events[0].(exporter.FeatureEvent)
	require.True(t, ok)
	assert.Equal(t, "anonymousUser", event.ContextKind)
	assert.Equal(t, "eu", event.Metadata["region"])
}

// TestEvaluationResults_DoNotShareCachedMetadata checks that the metadata returned by an evaluation
// is a copy: a caller adding to it must not modify the flag held in the cache.
func TestEvaluationResults_DoNotShareCachedMetadata(t *testing.T) {
	tests := []struct {
		name       string
		flagConfig string
	}{
		{
			name: "disabled flag",
			flagConfig: `
my-flag:
  variations: {on: true, off: false}
  defaultRule: {variation: on}
  metadata: {description: "my flag"}
  disable: true
`,
		},
		{
			name: "type mismatch",
			flagConfig: `
my-flag:
  variations: {on: "not-a-bool"}
  defaultRule: {variation: on}
  metadata: {description: "my flag"}
`,
		},
		{
			name: "enabled flag",
			flagConfig: `
my-flag:
  variations: {on: true, off: false}
  defaultRule: {variation: on}
  metadata: {description: "my flag"}
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flagFile := filepath.Join(t.TempDir(), "flags.yaml")
			require.NoError(t, os.WriteFile(flagFile, []byte(tt.flagConfig), 0o600))
			goff, err := ffclient.New(ffclient.Config{
				PollingInterval: time.Minute,
				Retriever:       &fileretriever.Retriever{Path: flagFile},
			})
			require.NoError(t, err)
			defer goff.Close()

			ctx := ffcontext.NewEvaluationContext("user-1")
			res, _ := goff.BoolVariationDetails("my-flag", ctx, false)
			require.NotNil(t, res.Metadata)
			res.Metadata["added_by_caller"] = true
			allFlags := goff.AllFlagsState(ctx)
			state := allFlags.GetFlags()["my-flag"]
			require.NotNil(t, state.Metadata)
			state.Metadata["added_by_caller"] = true

			flags, err := goff.GetFlagDefinitions()
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"description": "my flag"}, flags["my-flag"].GetMetadata())
		})
	}
}
