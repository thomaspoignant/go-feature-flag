package statsig_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

const drawn = prove.Drawn

func proveDocument(t *testing.T, document object, users int) *prove.Report {
	t.Helper()
	raw, err := json.Marshal(document)
	require.NoError(t, err)
	report, err := prove.Run(statsig.Vendor{}, reference.Reference{}, prove.Options{Raw: raw, Random: users, MaxDifferences: 1})
	require.NoError(t, err)
	require.Empty(t, report.Differences)
	return report
}

// TestDrawnGroups only leaves out the users whose group is really drawn. The SDK refuses the few users without any id:
// they always have the same answer.
func TestDrawnGroups(t *testing.T) {
	weights := object{"alpha": 1, "intercept": 0, "records": 3, "weightsNumerical": object{"age": 0.1}, "weightsCategorical": object{}}
	noWeights := object{"alpha": 1, "intercept": 0, "records": 3}
	one := []any{object{"id": "a", "name": "A", "parameterValues": object{"v": 1}}}
	two := append([]any{object{"id": "b", "name": "B", "parameterValues": object{"v": 2}}}, one...)
	tests := []struct {
		name     string
		change   object
		from, to float64 // the part of the answers that are drawn
	}{
		{"not trained", object{"config": nil, "sampleRate": 1}, 0, 0},
		{"nobody explores", object{"sampleRate": 0}, 0, 0},
		{"some explore", object{"sampleRate": 0.3}, 0.2, 0.4},
		{"everybody explores", object{"sampleRate": 1}, 0.9, 0.99},
		{"disabled", object{"sampleRate": 1, "enabled": false}, 0, 0},
		{"gate for nobody", object{"sampleRate": 1, "targetingGateName": "nobody"}, 0, 0},
		{"gate for everybody", object{"sampleRate": 1, "targetingGateName": "everybody"}, 0.9, 0.99},
		{"unknown gate", object{"sampleRate": 1, "targetingGateName": "missing"}, 0, 0},
		{"no score", object{"sampleRate": 0, "config": object{"a": noWeights}}, 0.9, 0.99},
		{"one group without score", object{"sampleRate": 0, "groups": one, "config": object{"a": noWeights}}, 0, 0},
		{"one new group", object{"sampleRate": 1, "groups": one, "config": object{}}, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			autotune := object{
				"enabled": true, "salt": "s", "idType": "userID", "defaultValue": object{"v": 0}, "groups": two,
				"config": object{"a": weights, "b": weights}, "sampleRate": 0,
			}
			for k, v := range tt.change {
				autotune[k] = v
			}
			nobody := shapeGate("nobody", object{"type": "user_field", "field": "userID", "operator": "any", "targetValue": []any{}})
			report := proveDocument(t, object{
				"has_updates": true, "time": 1, "dynamic_configs": []any{}, "layer_configs": []any{}, "cmab_configs": object{"x": autotune},
				"feature_gates": []any{nobody, shapeGate("everybody", object{"type": "public"})},
			}, 1000)
			fr := report.Flags["autotune:x"]
			part := float64(fr.NotCompared[drawn]) / float64(fr.NotCompared[drawn]+fr.Compared)
			assert.GreaterOrEqual(t, part, tt.from)
			assert.LessOrEqual(t, part, tt.to)
			assert.Equal(t, fr.NotCompared[drawn], report.NotCompared)
		})
	}
}

// TestManyGates has gates that each need the next two. The SDK evaluates them again and again, also after a condition
// that it does not know.
func TestManyGates(t *testing.T) {
	const levels = 40
	for name, last := range map[string]object{
		"unknown type":     {"type": "new_type"},
		"unknown operator": {"type": "user_field", "field": "a", "operator": "new_operator", "targetValue": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			gates := make([]object, 0, levels+1)
			gates = append(gates, shapeGate(fmt.Sprintf("g%d", levels), last))
			for i := range levels {
				needs := func(n int) object {
					return object{"type": "pass_gate", "targetValue": fmt.Sprintf("g%d", min(n, levels))}
				}
				gates = append(gates, shapeGate(fmt.Sprintf("g%d", i), needs(i+1), needs(i+2)))
			}
			started := time.Now()
			report := proveDocument(t, object{
				"has_updates": true, "time": 1, "feature_gates": gates, "dynamic_configs": []any{}, "layer_configs": []any{},
				"cmab_configs": object{"x": object{
					"enabled": true, "idType": "userID", "defaultValue": object{}, "targetingGateName": "g0",
					"groups": []any{object{"id": "a", "name": "A"}},
				}},
			}, 500)
			assert.Less(t, time.Since(started), time.Minute)
			assert.Positive(t, report.Flags["gate:g0"].NotCompared[prove.TooLong])
			assert.Positive(t, report.Flags["autotune:x"].NotCompared[prove.TooLong])
			assert.Positive(t, report.Flags["gate:g25"].Compared)
			assert.Empty(t, report.Flags["gate:g38"].NotCompared)
		})
	}
}
