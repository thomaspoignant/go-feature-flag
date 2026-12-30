package growthbook_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"math/rand/v2"
	"testing"

	sdk "github.com/growthbook/growthbook-golang"
	"github.com/stretchr/testify/require"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/growthbook"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/growthbook"
)

// TestSameResults compares everything the SDK tells the application (experiment, bucket, hash, sticky buckets) with
// the original document and with ours. prove.Run compares only the value, the variation and the reason.
func TestSameResults(t *testing.T) {
	first, environments := size("MIGRATION_SEED", 0), size("MIGRATION_ENVIRONMENTS", 15)
	sticky, inExperiment := 0, 0
	for i := first; i < first+environments; i++ {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 7)), 12)
		raw = trimMeta(t, raw)
		file, _, err := growthbook.Vendor{}.Import(raw)
		require.NoError(t, err)
		ours, err := growthbook.Vendor{}.Render(file)
		require.NoError(t, err)
		users, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		original, served := stickyClient(t, raw), stickyClient(t, ours)
		r := rand.New(rand.NewPCG(uint64(i), 1))
		for range 50 {
			user, other := users(r), users(r)
			// The same person comes back with other attributes: an experiment keeps the first variation.
			back := maps.Clone(other)
			for _, id := range []string{"id", "deviceId", "company", ""} {
				delete(back, id)
				if v, ok := user[id]; ok {
					back[id] = v
				}
			}
			for _, attributes := range []map[string]any{user, back} {
				a, err := original.WithAttributes(attributes)
				require.NoError(t, err)
				b, err := served.WithAttributes(attributes)
				require.NoError(t, err)
				for flag := range file.Flags {
					want, got := a.EvalFeature(t.Context(), flag), b.EvalFeature(t.Context(), flag)
					x, y := want.Experiment, got.Experiment
					want.Experiment, got.Experiment = nil, nil
					require.Equal(t, want, got, "environment %d, flag %s, user %v", i, flag, attributes)
					if x != nil {
						require.NotNil(t, y)
						require.Equal(t, []string{x.Key, x.Name, x.Phase}, []string{y.Key, y.Name, y.Phase})
						inExperiment++
						if want.ExperimentResult.StickyBucketUsed {
							sticky++
						}
					}
				}
			}
		}
	}
	t.Logf("%d experiment results, %d of them from a sticky bucket", inExperiment, sticky)
	require.NotZero(t, sticky)
}

// trimMeta removes the names of variations that do not exist: with a sticky bucket, the SDK serves one of them, which
// has no value. The import warns about such a list.
func trimMeta(t *testing.T, raw []byte) []byte {
	t.Helper()
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	for _, feature := range doc["features"].(map[string]any) {
		f, _ := feature.(map[string]any)
		rules, _ := f["rules"].([]any)
		for _, rule := range rules {
			r, _ := rule.(map[string]any)
			variations, ok := r["contextualVariations"].([]any)
			if !ok {
				variations, _ = r["variations"].([]any)
			}
			if meta, ok := r["meta"].([]any); ok && len(meta) > len(variations) {
				r["meta"] = meta[:len(variations)]
			}
		}
	}
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	return raw
}

func stickyClient(t *testing.T, raw []byte) *sdk.Client {
	t.Helper()
	c, err := sdk.NewClient(context.Background(), sdk.WithLogger(slog.New(slog.DiscardHandler)),
		sdk.WithStickyBucketService(sdk.NewInMemoryStickyBucketService()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	var payload sdk.FeatureApiResponse
	require.NoError(t, json.Unmarshal(raw, &payload))
	require.NoError(t, c.UpdateFromApiResponse(&payload))
	return c
}
