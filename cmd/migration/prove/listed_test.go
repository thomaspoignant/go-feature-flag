package prove_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// One wrong value in a long list, or a bound that moved a little, is always seen.
func TestEveryValue(t *testing.T) {
	const many = 5000
	emails := make([]string, many)
	for i := range emails {
		emails[i] = fmt.Sprintf("user-%d@example.com", i)
	}
	list, err := json.Marshal(emails)
	require.NoError(t, err)
	inList := growthBook(fmt.Sprintf(`{"condition": {"email": {"$in": %s}}, "force": 1}`, list))
	tests := []struct {
		name, raw string
		change    func(c *flagfile.Condition)
		values    int64
		same      bool
	}{
		{"the same file", inList, func(*flagfile.Condition) {}, many, true},
		{"a wrong value", inList, func(c *flagfile.Condition) { c.Values[4321] = "wrong@example.com" }, many + 1, false},
		{"a value less", inList, func(c *flagfile.Condition) { c.Values = c.Values[1:] }, many, false},
		{"another case", inList, func(c *flagfile.Condition) { c.Values[7] = "User-7@example.com" }, many + 1, false},
		{"an operator that changes for one number", growthBook(`{"condition": {"age": {"$gt": 123456}}, "force": 1}`),
			func(c *flagfile.Condition) { c.Op = strings.Replace(c.Op, "gt", "gte", 1) }, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := vendors.Get("growthbook")
			require.NoError(t, err)
			file, _, err := v.Import([]byte(tt.raw))
			require.NoError(t, err)
			condition := file.Flags["flag"].Targeting[0].If
			for condition.Op == "" {
				condition = &condition.All[0]
			}
			tt.change(condition)
			report := run(t, "growthbook", prove.Options{Raw: []byte(tt.raw), File: file, Random: 100, Seed: 5})
			assert.Equal(t, tt.same, report.Exact())
			// "alice" is in the other flag.
			assert.Equal(t, [2]int64{tt.values + 1, tt.values + 1}, [2]int64{report.Values, report.ValuesTried})
			assert.GreaterOrEqual(t, report.Beside, report.ValuesTried)
		})
	}
}

// When there are too many values, the report says how many of them were tried.
func TestTooManyValues(t *testing.T) {
	report := run(t, "flipt", prove.Options{Raw: bigFlag(t, "flipt", 1, 5000), Random: 20, Seed: 1, Aim: 0.2})
	assert.True(t, report.Exact())
	assert.Equal(t, int64(5000), report.Values)
	assert.Positive(t, report.ValuesTried)
	assert.Less(t, report.ValuesTried, report.Values)
}

// A simple condition needs a handful of tries, also when there are thousands of them.
func TestAimAtManyRules(t *testing.T) {
	const rules = 500
	for _, vendor := range vendors.Names() {
		t.Run(vendor, func(t *testing.T) {
			report := run(t, vendor, prove.Options{Raw: bigFlag(t, vendor, rules, 1), Random: 500, Seed: 1, Aim: 5})
			assert.True(t, report.Exact())
			assert.Less(t, len(theFlag(report).Unreached), rules/50)
		})
	}
}

// The groups of an experiment are outcomes of the layer that serves it.
func TestGroupsOfALayer(t *testing.T) {
	rule := func(name, group, delegate, field string, value any) object {
		r := statsigRule(name, object{"type": "user_field", "field": field, "operator": "any", "targetValue": []any{value}})
		r["returnValue"] = object{"name": name}
		if group != "" {
			r["groupName"], r["isExperimentGroup"] = group, true
		}
		if delegate != "" {
			r["configDelegate"] = delegate
		}
		return r
	}
	config := func(name, entity string, rules ...object) object {
		return object{"name": name, "type": "dynamic_config", "salt": name, "enabled": true, "defaultValue": object{},
			"idType": "userID", "entity": entity, "rules": rules}
	}
	raw, err := json.Marshal(object{"has_updates": true, "time": 1798000000000, "feature_gates": []object{},
		"dynamic_configs": []object{config("exp", "experiment",
			rule("control", "Control", "", "country", "FR"), rule("test", "Test", "", "email", "somebody@example.com"),
			rule("same", "Same", "", "country", "FR"))},
		"layer_configs": []object{config("layer", "layer", rule("served", "", "exp", "locale", "fr"))}})
	require.NoError(t, err)
	hidden := prove.Unreached{
		Part: "rule 1 → config:exp rule 3", Certain: true,
		Why: "every user who matches it also matches rule 1, which answers first",
	}
	report := run(t, "statsig", prove.Options{Raw: raw, Random: 2, Seed: 1, Aim: -1})
	assert.True(t, report.Exact())
	assert.Contains(t, report.Flags["layer:layer"].NeverServed, "rule 1 → config:exp rule 2")
	report = run(t, "statsig", prove.Options{Raw: raw, Random: 100, Seed: 1})
	assert.True(t, report.Exact())
	assert.Equal(t, []prove.Unreached{hidden}, report.Flags["layer:layer"].Unreached)
}

// spy records the users that an evaluator is asked about.
type spy struct {
	prove.Reference
	prove.Sender
	mu    sync.Mutex
	users []map[string]any
}

type watched struct {
	prove.Evaluator
	spy *spy
}

func (s *spy) New(raw []byte) (prove.Evaluator, error) {
	e, err := s.Reference.New(raw)
	return watched{e, s}, err
}

func (w watched) Evaluate(flag string, user map[string]any) prove.Outcome {
	w.spy.mu.Lock()
	w.spy.users = append(w.spy.users, user)
	w.spy.mu.Unlock()
	return w.Evaluator.Evaluate(flag, user)
}

// The search of users never invents one that the SDK of the vendor cannot send.
func TestUsersThatAnApplicationCanSend(t *testing.T) {
	scalar := func(v any) bool {
		switch v.(type) {
		case string, float64, bool, nil:
			return true
		}
		return false
	}
	text := func(v any) bool { _, ok := v.(string); return ok }
	allowed := map[string]map[string]func(v any) bool{
		"flagsmith": {"traits": scalar}, "flipt": {"context": text}, "unleash": {"properties": text},
		"statsig": {"customIDs": text, "statsigEnvironment": text},
	}
	for vendor, objects := range allowed {
		t.Run(vendor, func(t *testing.T) {
			ref, err := prove.Get(vendor)
			require.NoError(t, err)
			v, err := vendors.Get(vendor)
			require.NoError(t, err)
			sender, ok := ref.(prove.Sender)
			require.True(t, ok)
			for seed := range uint64(3) {
				s := &spy{Reference: ref, Sender: sender}
				raw := ref.RandomEnvironment(rand.New(rand.NewPCG(seed, 21)), 6)
				report, err := prove.Run(v, s, prove.Options{Raw: raw, Random: 100, Seed: seed})
				require.NoError(t, err)
				if vendor != "unleash" { // the spy hides its Skipper
					assert.Empty(t, report.Differences)
				}
				require.Greater(t, len(s.users), 100)
				for _, u := range s.users {
					for name, value := range prove.Clone(u) {
						valid := objects[name]
						if valid == nil {
							_, isObject := value.(map[string]any)
							assert.True(t, text(value) || isObject, "%s %v", name, value)
							continue
						}
						attributes, _ := value.(map[string]any)
						for k, x := range attributes {
							require.True(t, valid(x), "%s.%s is %v", name, k, x)
						}
					}
				}
			}
		})
	}
}

// Users of the operator, without "engine": the server of Flipt cuts the shares, and its SDKs round them.
func TestUsersOfFlipt(t *testing.T) {
	raw := []byte(`{"namespace": {"key": "default"}, "flags": [{"key": "flag", "name": "flag", "type": "VARIANT_FLAG_TYPE",
		"enabled": true, "rules": [{"id": "r", "rank": 1, "segmentOperator": "OR_SEGMENT_OPERATOR", "segments": [{"key": "all",
		"matchType": "ALL_SEGMENT_MATCH_TYPE", "constraints": []}], "distributions": [
		{"ruleId": "r", "variantId": "a", "variantKey": "a", "variantAttachment": "", "rollout": 33.37},
		{"ruleId": "r", "variantId": "b", "variantKey": "b", "variantAttachment": "", "rollout": 66.63}]}]}]}`)
	users := make([]map[string]any, 10_000)
	for i := range users {
		users[i] = map[string]any{"entityId": fmt.Sprintf("user-%d", i), "context": map[string]any{}}
	}
	report := run(t, "flipt", prove.Options{Raw: raw, Users: users})
	assert.True(t, report.Exact(), "%v", report.Differences)
	assert.Nil(t, users[0]["engine"], "it is a copy")
}

// A small share of a split of Flipt has users. With three users nobody gets it, but it must not be called empty.
func TestSmallSharesOfFlipt(t *testing.T) {
	tests := map[string]struct {
		shares []float64
		empty  []string // what certainly nobody gets
	}{
		"small":  {[]float64{50, 0.1, 49.9}, nil},
		"start":  {[]float64{0.5, 0.5, 0.5, 98.5}, nil},
		"tiny":   {[]float64{50, 0.01, 49.99}, nil}, // the engine of the SDKs still gives it one place
		"hidden": {[]float64{50, 0.01, 0.01, 49.98}, []string{"rule 1 → v1"}},
		"more":   {[]float64{99, 0.2, 99}, nil},
		"zero":   {[]float64{100, 0}, []string{"rule 1 → v1"}},
	}
	const flagsOfEach = 4
	flags := make([]any, 0, flagsOfEach*len(tests))
	for name, tt := range tests {
		for n := range flagsOfEach {
			distributions := make([]any, 0, len(tt.shares))
			for i, share := range tt.shares {
				variant := fmt.Sprintf("v%d", i)
				distributions = append(distributions, map[string]any{
					"ruleId": "r", "variantId": variant, "variantKey": variant, "variantAttachment": "", "rollout": share,
				})
			}
			everybody := map[string]any{"key": "all", "matchType": "ALL_SEGMENT_MATCH_TYPE", "constraints": []any{}}
			flags = append(flags, map[string]any{
				"key": fmt.Sprintf("%s-%d", name, n), "name": name, "type": "VARIANT_FLAG_TYPE", "enabled": true,
				"rules": []any{map[string]any{
					"id": "r", "rank": 1, "segmentOperator": "OR_SEGMENT_OPERATOR",
					"distributions": distributions, "segments": []any{everybody},
				}},
			})
		}
	}
	raw, err := json.Marshal(map[string]any{"namespace": map[string]any{"key": "default"}, "flags": flags})
	require.NoError(t, err)
	few := run(t, "flipt", prove.Options{Raw: raw, Random: 3, Seed: 1, Aim: -1})
	many := run(t, "flipt", prove.Options{Raw: raw, Random: 20_000, Seed: 1})
	certain := func(report *prove.Report, flag string) (parts []string) {
		for _, u := range report.Flags[flag].Unreached {
			if u.Certain && strings.HasPrefix(u.Part, "rule 1 → ") {
				parts = append(parts, u.Part)
			}
		}
		return parts
	}
	for name, tt := range tests {
		for n := range flagsOfEach {
			flag := fmt.Sprintf("%s-%d", name, n)
			assert.Equal(t, tt.empty, certain(few, flag), flag)
			assert.Equal(t, tt.empty, certain(many, flag), flag)
			for _, u := range many.Flags[flag].Unreached {
				assert.True(t, u.Certain, "%s %s: everything else has users", flag, u.Part)
			}
		}
	}
}

var fixed = time.Unix(1_798_000_000, 0) //nolint:gochecknoglobals

// drawn tells if an answer is drawn at random at each evaluation.
func drawn(again func() any, first any) bool {
	for range 12 {
		if !reflect.DeepEqual(again(), first) {
			return true
		}
	}
	return false
}

// The engine remembers the flags that others need during an evaluation, and gives the same answers.
func TestMemory(t *testing.T) {
	for _, vendor := range []string{"configcat", "growthbook", "launchdarkly", "statsig"} {
		t.Run(vendor, func(t *testing.T) {
			ref, err := prove.Get(vendor)
			require.NoError(t, err)
			v, err := vendors.Get(vendor)
			require.NoError(t, err)
			for seed := range uint64(15) {
				raw := ref.RandomEnvironment(rand.New(rand.NewPCG(seed, 31)), 10)
				file, _, err := v.Import(raw)
				require.NoError(t, err)
				with, err := engine.New(file, v.Dialect())
				require.NoError(t, err)
				without := with.WithoutMemory()
				require.False(t, without.Remembers())
				contexts, err := ref.Contexts(raw)
				require.NoError(t, err)
				for n := range uint64(60) {
					user := prove.Clone(contexts(rand.New(rand.NewPCG(seed, n))))
					now := fixed
					together := with.ForUser(user, now)
					for key := range file.Flags {
						want := without.EvaluateAt(key, user, now)
						if drawn(func() any { return without.EvaluateAt(key, user, now) }, want) {
							continue
						}
						assert.Equal(t, want, with.EvaluateAt(key, user, now), "%d %s", seed, key)
						got, _ := together(key)
						assert.Equal(t, want, got, "%d %s", seed, key)
					}
				}
			}
		})
	}
}

// The work of a project whose flags need each other does not double with each level.
func TestRequiredFlags(t *testing.T) {
	for _, vendor := range []string{"configcat", "growthbook", "launchdarkly", "statsig"} {
		t.Run(vendor, func(t *testing.T) {
			raw := required(t, vendor, 26, 2)
			for _, only := range []bool{true, false} {
				report := run(t, vendor, prove.Options{Raw: raw, Random: 30, Seed: 1, OnlyDifferences: only})
				assert.True(t, report.Exact())
				if vendor != "configcat" { // hardly any user goes through all of its conditions
					assert.Positive(t, report.NotCompared, "the evaluator of the vendor would work too long")
				}
				reasons, aim := prove.Work(report)
				assert.Less(t, reasons+aim, int64(20_000_000))
			}
		})
	}
	for _, segments := range []int{30, 200} {
		v, err := vendors.Get("launchdarkly")
		require.NoError(t, err)
		file, _, err := v.Import(nestedSegments(t, segments))
		require.NoError(t, err)
		en, err := engine.New(file, v.Dialect())
		require.NoError(t, err)
		_, evaluated := en.EvaluateCounting("flag", map[string]any{"kind": "user", "key": "a"}, fixed)
		assert.LessOrEqual(t, evaluated, segments+2, "the segments, the flag, and a part that is not remembered")
	}
}
