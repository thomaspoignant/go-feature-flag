package statsig

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"

	sdk "github.com/statsig-io/go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testGate(name string, rules ...any) obj {
	return obj{
		"name": name, "type": "feature_gate", "salt": name, "enabled": true, "idType": "userID", "defaultValue": false, "rules": rules,
	}
}

func testRule(percentage float64, conditions ...any) obj {
	return obj{
		"name": "r", "id": "r", "salt": "r", "passPercentage": percentage, "returnValue": true, "idType": "userID",
		"conditions": conditions,
	}
}

func needs(kind, gate string) obj { return obj{"type": kind, "targetValue": gate} }

func testDocument(gates ...any) []byte {
	return document(obj{
		"has_updates": true, "time": 1, "feature_gates": gates, "dynamic_configs": []any{}, "layer_configs": []any{},
	})
}

//nolint:gochecknoglobals
var readsPlan = obj{"type": "user_field", "field": "plan", "operator": "any", "targetValue": []any{"pro", "free"}}

// wide has a gate with many rules that each need another gate. Nobody passes them, so the SDK reads them all.
func wide(rules int) []byte {
	gates, list := make([]any, 0, rules+1), make([]any, 0, rules)
	for i := range rules {
		name := fmt.Sprintf("g%d", i)
		gates = append(gates, testGate(name, testRule(0, readsPlan)))
		list = append(list, testRule(100, needs("pass_gate", name)))
	}
	return testDocument(append(gates, testGate("big", list...))...)
}

// diamond has gates that each need the next two.
func diamond(levels int) []byte {
	gates := make([]any, 0, levels+1)
	gates = append(gates, testGate(fmt.Sprintf("g%d", levels), testRule(50, readsPlan)))
	for i := range levels {
		need := func(n int) any { return needs("pass_gate", fmt.Sprintf("g%d", min(n, levels))) }
		gates = append(gates, testGate(fmt.Sprintf("g%d", i), testRule(100, need(i+1), need(i+2))))
	}
	return testDocument(gates...)
}

func TestMostGates(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want float64
		two  bool // a second document is used
	}{
		{"no gate", testDocument(), 0, false},
		{"few rules", wide(manyGates), manyGates, false},
		{"many rules", wide(manyGates + 1), manyGates + 1, true},
		{"400 rules", wide(400), 400, true},
		{"short diamond", diamond(4), 14, false},
		{"diamond", diamond(40), 535828590, true},
		{"a gate that is missing", testDocument(testGate("a", testRule(100, needs("fail_gate", "b")))), 1, false},
		{"a cycle", testDocument(testGate("a", testRule(100, needs("PASS_GATE", "a")))), 1, false},
		{"a target that is not a name", testDocument(testGate("a", testRule(100, obj{"type": "pass_gate", "targetValue": 3}))), 0, false},
		{"not a document", []byte(`[]`), 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.InDelta(t, tt.want, mostGates(tt.raw), 0)
			quick, err := newQuick(tt.raw)
			require.NoError(t, err)
			assert.Equal(t, tt.two, quick != nil)
			if quick != nil {
				quick.Shutdown()
			}
		})
	}
}

// gathered counts the gates that the SDK has in its list for an answer: it goes through this list after each rule.
func gathered(t *testing.T, raw []byte, gate string) int {
	t.Helper()
	count := -1
	client, err := newClient(raw, sdk.EvaluationCallbacks{
		IncludeDisabledExposures: true,
		GateEvaluationCallback: func(_ string, _ bool, event *sdk.ExposureEvent) {
			if event != nil {
				count = len(event.SecondaryExposures)
			}
		},
	})
	require.NoError(t, err)
	defer client.Shutdown()
	client.GetGateWithExposureLoggingDisabled(sdk.User{UserID: "u"}, gate)
	return count
}

// TestGathered checks that the second document really avoids the work.
func TestGathered(t *testing.T) {
	tests := []struct {
		name, gate string
		raw        []byte
		before     int
	}{
		{"110 rules", "big", wide(110), 110},
		{"400 rules", "big", wide(400), 400},
		{"diamond", "g0", diamond(12), 12},
		{"a gate that is missing", "a", testDocument(testGate("a", testRule(100, needs("pass_gate", "b")))), 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.before, gathered(t, tt.raw, tt.gate))
			other, err := withSegments(tt.raw)
			require.NoError(t, err)
			after := 0
			if tt.gate == "a" {
				after = 1 // it has no copy
			}
			assert.Equal(t, after, gathered(t, other, tt.gate))
		})
	}
}

func TestWithSegments(t *testing.T) {
	gate := func(name, needed string) string {
		return `{"name":"` + name + `","salt":1.50,"rules":[{"conditions":[{"type":"pass_gate","targetValue":"` + needed + `"}]}]}`
	}
	tests := []struct{ name, gates, want string }{
		{"a required gate", gate("a", "b") + `,{"name":"b"}`,
			gate("a", "segment:b") + `,{"name":"b"},` + gate("segment:a", "segment:b") + `,{"name":"segment:b"}`},
		{"a segment", gate("segment:a", "segment:a"), gate("segment:a", "segment:a")},
		{"a gate that is missing", gate("a", "b"), gate("a", "b") + `,` + gate("segment:a", "b")},
		{"a name that only the SDK finds", gate("a", "b") + `,{"Name":"b"}`,
			gate("a", "b") + `,{"Name":"b"},` + gate("segment:a", "b")},
		{"fields with another type", `{"name":3,"rules":null}`, `{"name":3,"rules":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := withSegments([]byte(`{"feature_gates":[` + tt.gates + `]}`))
			require.NoError(t, err)
			assert.JSONEq(t, `{"feature_gates":[`+tt.want+`]}`, string(got))
		})
	}
	_, err := withSegments([]byte(`{"feature_gates":3}`))
	require.Error(t, err)
}

// TestSameAnswersWithSegments evaluates random projects with both documents. Most of these projects are too small to
// have a second one usually.
func TestSameAnswersWithSegments(t *testing.T) {
	first, projects := Size("MIGRATION_SEED", 0), Size("MIGRATION_ENVIRONMENTS", 60)
	needed := 0
	for i := first; i < first+projects; i++ {
		raw := Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 11)), 18)
		if mostGates(raw) > 0 {
			needed++
		}
		quick, err := withSegments(raw)
		require.NoError(t, err)
		same(t, raw, quick, i)
	}
	assert.Greater(t, needed, projects/2)
}

func same(t *testing.T, raw, other []byte, seed int) {
	t.Helper()
	var evaluators [2]*evaluator
	for i, doc := range [][]byte{raw, other} {
		client, err := NewClient(doc)
		require.NoError(t, err)
		evaluators[i] = &evaluator{client: client}
		defer evaluators[i].Close()
	}
	var d struct {
		Gates   []nativeSpec `json:"feature_gates"`
		Configs []nativeSpec `json:"dynamic_configs"`
		Layers  []nativeSpec `json:"layer_configs"`
		// The ones that explore have random answers.
		Autotunes map[string]struct {
			SampleRate float64 `json:"sampleRate"`
		} `json:"cmab_configs"`
	}
	require.NoError(t, json.Unmarshal(raw, &d))
	var flags []string
	for kind, list := range map[string][]nativeSpec{"gate:": d.Gates, "config:": d.Configs, "layer:": d.Layers} {
		for _, s := range list {
			flags = append(flags, kind+s.Name)
		}
	}
	for name, a := range d.Autotunes {
		if a.SampleRate == 0 {
			flags = append(flags, "autotune:"+name)
		}
	}
	contexts, err := Reference{}.Contexts(raw)
	require.NoError(t, err)
	for n := range 100 {
		user := contexts(rand.New(rand.NewPCG(uint64(seed), uint64(n))))
		for _, flag := range flags {
			want, got := evaluators[0].Evaluate(flag, user), evaluators[1].Evaluate(flag, user)
			require.Equal(t, want, got, "project %d, %s, user %v", seed, flag, user)
		}
	}
}

// TestBothDocuments checks that some users are always evaluated with the document as it is.
func TestBothDocuments(t *testing.T) {
	e, err := Reference{}.New(wide(60))
	require.NoError(t, err)
	defer e.Close()
	both, ok := e.(*evaluator)
	require.True(t, ok)
	require.NotNil(t, both.quick)
	const users = 20_000
	asIs := 0
	for i := range users {
		user := map[string]any{"userID": fmt.Sprintf("u%d", i)}
		client := both.clientFor(user)
		assert.Same(t, client, both.clientFor(user))
		if client == both.client {
			asIs++
		}
	}
	assert.InDelta(t, users/asItIs, asIs, users/asItIs/2)
}

// counted counts the random draws of a user.
type counted struct {
	rand.Source
	draws int
}

func (c *counted) Uint64() uint64 {
	c.draws++
	return c.Source.Uint64()
}

// TestContextsWork checks that the work to build a user grows like the document, and not faster.
func TestContextsWork(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		most int // draws for a user, at most
	}{
		{"110 rules", wide(110), 20 * 110},
		{"400 rules", wide(400), 20 * 400},
		{"diamond of 40 levels", diamond(40), 20 * 128}, // it stops after 7 levels
		{"diamond of 60 levels", diamond(60), 20 * 128},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			contexts, err := Reference{}.Contexts(tt.raw)
			require.NoError(t, err)
			most := 0
			for n := range 3000 {
				source := &counted{Source: rand.NewPCG(1, uint64(n))}
				contexts(rand.New(source))
				most = max(most, source.draws)
			}
			t.Logf("%d draws", most)
			assert.LessOrEqual(t, most, tt.most)
		})
	}
}
