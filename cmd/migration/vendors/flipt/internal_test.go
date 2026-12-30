package flipt

import (
	"context"
	"encoding/json"
	"hash/crc32"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flipt"
	official "go.flipt.io/flipt-client"
)

// TestSegmentKeys compares whole answers, with the keys of the matched segments, for the original document and ours.
func TestSegmentKeys(t *testing.T) {
	for i := range 3 {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 21)), 10)
		file, _, err := Vendor{}.Import(raw)
		require.NoError(t, err)
		rendered, err := Vendor{}.Render(file)
		require.NoError(t, err)
		en, err := engine.New(file, dialect{})
		require.NoError(t, err)
		users, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		requests := func(user map[string]any) []*official.EvaluationRequest {
			var out []*official.EvaluationRequest
			for key := range file.Flags {
				out = append(out, &official.EvaluationRequest{
					FlagKey: key, EntityID: user["entityId"].(string), Context: user["context"].(map[string]string),
				})
			}
			return out
		}
		for _, doc := range [][]byte{raw, rendered} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(doc) }))
			c, err := official.NewClient(t.Context(), official.WithURL(srv.URL), official.WithNamespace(namespaceOf(file)))
			require.NoError(t, err)
			r := rand.New(rand.NewPCG(1, uint64(i)))
			for range 500 {
				user := users(r)
				answers, err := c.EvaluateBatch(t.Context(), requests(user))
				require.NoError(t, err)
				require.Len(t, answers.Responses, len(file.Flags))
				for _, a := range answers.Responses {
					if b := a.BooleanEvaluationResponse; b != nil {
						got, tr := evaluate(en, b.FlagKey, user)
						out := toBoolean(got, tr)
						require.Equal(t, b.Enabled, out.Enabled)
						require.Equal(t, slices.Sorted(slices.Values(b.SegmentKeys)), slices.Sorted(slices.Values(out.Segments)))
						continue
					}
					v := a.VariantEvaluationResponse
					got, tr := evaluate(en, v.FlagKey, user)
					out := toVariant(file.Flags[v.FlagKey], got, tr)
					require.Equal(t, []any{v.Match, v.VariantKey, v.VariantAttachment, v.Reason},
						[]any{out.Match, out.Variant, out.Attachment, out.Reason})
					require.Equal(t, slices.Sorted(slices.Values(v.SegmentKeys)), slices.Sorted(slices.Values(out.Segments)))
				}
			}
			require.NoError(t, c.Close(context.Background()))
			srv.Close()
		}
	}
}

func TestServerLimits(t *testing.T) {
	// Checked with the server of Flipt 1.38, for users exactly on the limits.
	for share, want := range map[float32]int{0.7: 7, 1.3: 13, 1.4: 14, 33.3: 333, 33.33: 333, 0.09: 0, 99.99: 999} {
		require.Equal(t, []int{want}, serverLimits([]float32{share}), share)
	}
}

// TestClientLimits compares shares whose limits depend on the order of the operations, for users exactly on them.
func TestClientLimits(t *testing.T) {
	other := func(weights []float32) []int { // a formula that looks the same
		var total, sum float32
		for _, w := range weights {
			total += w
		}
		out := make([]int, len(weights))
		for i, w := range weights {
			sum += float32(w*100) / total
			out[i] = int(sum*10 + 0.5)
		}
		return out
	}
	r := rand.New(rand.NewPCG(8, 8))
	doc := nativeSnapshot{Namespace: &nativeNamespace{Key: "default"}}
	users := map[string]string{} // by flag
	for tries := 0; len(doc.Flags) < 100; tries++ {
		require.Less(t, tries, 1_000_000)
		key, rule := "flag-"+strconv.Itoa(len(doc.Flags)), nativeRule{
			ID: "1", Operator: flagfile.Ptr(operatorAnd), Segments: []nativeSegment{},
		}
		var weights []float32
		for v := range 2 + r.IntN(6) {
			w := float64(1+r.IntN(1000)) / 10
			weights = append(weights, float32(w))
			rule.Distributions = append(rule.Distributions, nativeDistribution{VariantKey: flagfile.Ptr(strconv.Itoa(v)), Rollout: &w})
		}
		got, wrong := clientLimits(weights), other(weights)
		i := slices.IndexFunc(got, func(n int) bool { return n < 1000 && !slices.Contains(wrong, n) })
		if i < 0 {
			continue
		}
		place := uint32(min(got[i], wrong[i])) //nolint:gosec // between 0 and 1000
		for u := 0; users[key] == ""; u++ {
			if id := strconv.Itoa(u); crc32.ChecksumIEEE([]byte(key+id))%1000 == place {
				users[key] = id
			}
		}
		doc.Flags = append(doc.Flags, &nativeFlag{
			Key: key, Name: &key, Enabled: flagfile.Ptr(true), Type: typeVariant, Rules: []nativeRule{rule},
		})
	}
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	file, _, err := Vendor{}.Import(raw)
	require.NoError(t, err)
	en, err := engine.New(file, dialect{})
	require.NoError(t, err)
	want, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	defer want.Close()
	for key, id := range users {
		user := map[string]any{contextEntity: id, contextContext: map[string]string{}, contextEngine: EngineClient}
		require.Equal(t, want.Evaluate(key, user).Variation, en.Evaluate(key, user).Variation, key)
	}
}
