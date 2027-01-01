package statsig

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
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
		{"a real segment", "a", testDocument(
			testGate("a", testRule(100, needs("pass_gate", "segment:b"))), testGate("segment:b", testRule(100, readsPlan)),
		), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.before, gathered(t, tt.raw, tt.gate))
			other, _, err := withSegments(tt.raw)
			require.NoError(t, err)
			assert.Zero(t, gathered(t, other, tt.gate))
		})
	}
}

func TestWithSegments(t *testing.T) {
	gate := func(name, needed string) string {
		return `{"name":"` + name + `","salt":1.50,"rules":[{"conditions":[{"type":"pass_gate","targetValue":"` + needed + `"}]}]}`
	}
	const first, second = "segment:copy-0:", "segment:copy-1:"
	tests := []struct{ name, gates, prefix, want string }{
		{
			"a required gate", gate("a", "b") + `,{"name":"b"}`, first,
			gate("a", first+"b") + `,{"name":"b"},` + gate(first+"a", first+"b") + `,{"name":"` + first + `b"}`,
		},
		{
			"a segment", gate("segment:a", "segment:a"), first,
			gate("segment:a", first+"segment:a") + `,` + gate(first+"segment:a", first+"segment:a"),
		},
		{
			"a name that is used", gate(first+"a", "a"), second,
			gate(first+"a", second+"a") + `,` + gate(second+first+"a", second+"a"),
		},
		{
			"a name that is only read", gate("a", first+"a"), second,
			gate("a", second+first+"a") + `,` + gate(second+"a", second+first+"a"),
		},
		{
			"a name written in another way", gate("a", `\u0073egment:copy-0:a`), second,
			gate("a", second+first+"a") + `,` + gate(second+"a", second+first+"a"),
		},
		{"capital letters", `{"Name":"a"}`, first, `{"name":"a"},{"name":"` + first + `a"}`},
		{"no name", `{},null`, first, `{},null,{"name":"` + first + `"},{"name":"` + first + `"}`},
		{
			"fields without value", `{"name":null,"rules":null}`, first,
			`{"name":null,"rules":null},{"name":"` + first + `","rules":null}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, prefix, err := withSegments([]byte(`{"feature_gates":[` + tt.gates + `]}`))
			require.NoError(t, err)
			assert.Equal(t, tt.prefix, prefix)
			assert.JSONEq(t, `{"feature_gates":[`+tt.want+`]}`, string(got))
		})
	}
	got, _, err := withSegments([]byte(`{"time":1}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"time":1,"feature_gates":null}`, string(got))
	for _, refused := range []string{
		`3`, `{"feature_gates":3}`, `{"feature_gates":[3]}`, `{"feature_gates":[{"name":3}]}`,
		`{"feature_gates":[{"name":"a","Name":"b"}]}`, `{"feature_gates":[{"name":"a","name":"b"}]}`,
		`{"feature_gates":[{"salt":"a","SALT":"b"}]}`, `{"feature_gates":[],"Feature_gates":[]}`,
		`{"feature_gates":[{"rules":[{"conditions":[{"type":"public","Type":"pass_gate"}]}]}]}`,
	} {
		_, _, err := withSegments([]byte(refused))
		require.Error(t, err, refused)
	}
}

// TestNames has documents where the name of a copy could be taken for another one.
func TestNames(t *testing.T) {
	yes, no := testRule(100, obj{"type": "public"}), testRule(0, obj{"type": "public"})
	reads := func(name, needed string) obj { return testGate(name, testRule(100, needs("pass_gate", needed))) }
	tests := []struct {
		name  string
		gates []any
		want  map[string]bool
	}{
		{
			"a gate and a segment", []any{reads("a", "x"), reads("b", "segment:x"), testGate("x", yes), testGate("segment:x", no)},
			map[string]bool{"a": true, "b": false, "x": true, "segment:x": false},
		},
		{
			"a segment before the gate", []any{testGate("segment:x", yes), testGate("x", no), reads("a", "x"), reads("b", "segment:x")},
			map[string]bool{"a": false, "b": true, "x": false, "segment:x": true},
		},
		{
			"a segment that is missing", []any{reads("a", "x"), reads("b", "segment:x"), testGate("x", yes)},
			map[string]bool{"a": true, "b": false, "segment:x": false},
		},
		{
			"a gate that is missing", []any{reads("a", "x"), reads("b", "segment:x"), testGate("segment:x", yes)},
			map[string]bool{"a": false, "b": true, "x": false},
		},
		{
			"names of copies", []any{
				reads("a", "x"), reads("b", "segment:copy-0:x"), reads("c", "segment:copy-1:x"), testGate("x", yes),
				testGate("segment:copy-0:x", no),
			},
			map[string]bool{"a": true, "b": false, "c": false, "segment:copy-0:x": false, "segment:copy-1:x": false},
		},
		{
			"a flag with the name of a copy", []any{testGate("x", yes)},
			map[string]bool{"x": true, "segment:copy-0:x": false},
		},
		{
			"another case", []any{reads("a", "X"), reads("b", "x"), testGate("x", yes)},
			map[string]bool{"a": false, "b": true, "X": false},
		},
		{
			"the same name twice", []any{reads("a", "x"), testGate("x", no), testGate("x", yes)},
			map[string]bool{"a": true, "x": true},
		},
		{
			"the same name twice, the other order", []any{reads("a", "x"), testGate("x", yes), testGate("x", no)},
			map[string]bool{"a": false, "x": false},
		},
		{
			"the same name with other capital letters in the field",
			[]any{reads("a", "x"), testGate("x", no), obj{"Name": "x", "enabled": true, "RULES": []any{yes}}},
			map[string]bool{"a": true, "x": true},
		},
		{
			"no name", []any{reads("a", ""), testGate("", no), obj{"enabled": true, "rules": []any{yes}}},
			map[string]bool{"a": true, "": true},
		},
		{"a cycle", []any{reads("a", "x"), reads("x", "a")}, map[string]bool{"a": false, "x": false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A big gate makes the second document useful.
			big := make([]any, 0, manyGates+1)
			for i := range cap(big) {
				big = append(big, testRule(0, needs("pass_gate", fmt.Sprintf("missing %d", i))))
			}
			e, err := Reference{}.New(testDocument(append(tt.gates, testGate("big", big...))...))
			require.NoError(t, err)
			defer e.Close()
			both, ok := e.(*evaluator)
			require.True(t, ok)
			require.NotNil(t, both.quick)
			original := &evaluator{client: both.client}
			for i := range 20 {
				user := map[string]any{"userID": fmt.Sprintf("u%d", i)}
				for name, want := range tt.want {
					got := e.Evaluate("gate:"+name, user)
					assert.Equal(t, original.Evaluate("gate:"+name, user), got, name)
					assert.Equal(t, want, got.Value, name)
				}
			}
		})
	}
}

// TestChains has chains of gates around the number of levels that the SDK accepts: a name must not add one.
func TestChains(t *testing.T) {
	errors := 0
	for length := 85; length <= 115; length++ {
		gates := []any{}
		for i := range length {
			gates = append(gates, testGate(fmt.Sprintf("g%d", i), testRule(100, needs("pass_gate", fmt.Sprintf("g%d", i+1)))))
		}
		raw := testDocument(append(gates, testGate(fmt.Sprintf("g%d", length), testRule(100, obj{"type": "public"})))...)
		e, err := Reference{}.New(raw)
		require.NoError(t, err)
		both, ok := e.(*evaluator)
		require.True(t, ok)
		require.NotNil(t, both.quick)
		original, user := &evaluator{client: both.client}, map[string]any{"userID": "u"}
		want := original.Evaluate("gate:g0", user)
		assert.Equal(t, want, e.Evaluate("gate:g0", user), length)
		if want.Value != true {
			errors++
		}
		e.Close()
	}
	assert.Positive(t, errors)
	assert.Less(t, errors, 31)
}

// renamed gives some gates of a project the name of a segment, of another gate, or of nothing, in their own name or
// where they are read.
func renamed(t *testing.T, raw []byte, r *rand.Rand) []byte {
	t.Helper()
	var d map[string]any
	require.NoError(t, json.Unmarshal(raw, &d))
	other := func(name string) string {
		switch r.IntN(8) {
		case 0, 1:
			return "segment:" + name
		case 2:
			return "segment:copy-0:" + name
		case 3:
			return strings.ToUpper(name)
		case 4:
			return "missing"
		}
		return name
	}
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		specs, _ := d[group].([]any)
		for _, s := range specs {
			spec, _ := s.(obj)
			rules, _ := spec["rules"].([]any)
			for _, one := range rules {
				rule, _ := one.(obj)
				conditions, _ := rule["conditions"].([]any)
				for _, c := range conditions {
					condition, _ := c.(obj)
					kind, _ := condition["type"].(string)
					if gate, ok := requiredGate(kind, condition["targetValue"]); ok {
						condition["targetValue"] = other(gate)
					}
				}
			}
		}
	}
	// Each gate is there under its name, and some under another one too, with other rules.
	gates, _ := d["feature_gates"].([]any)
	for i := range gates {
		gate, _ := gates[i].(obj)
		from, _ := gates[r.IntN(len(gates))].(obj)
		name, _ := gate["name"].(string)
		if again := other(name); again != name {
			more := clone(from)
			more["name"] = again
			gates = append(gates, more)
		}
	}
	r.Shuffle(len(gates), func(i, j int) { gates[i], gates[j] = gates[j], gates[i] })
	d["feature_gates"] = gates
	return document(d)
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
		for _, doc := range [][]byte{raw, renamed(t, raw, rand.New(rand.NewPCG(uint64(i), 12)))} {
			quick, _, err := withSegments(doc)
			require.NoError(t, err)
			same(t, doc, quick, i)
		}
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
		client := both.clientFor("gate:big", user)
		assert.Same(t, client, both.clientFor("gate:big", user))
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
