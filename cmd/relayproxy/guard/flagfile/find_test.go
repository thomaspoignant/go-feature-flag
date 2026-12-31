package flagfile_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
)

func find(t *testing.T, content []byte, format, flagKey, rule string) flagfile.Release {
	t.Helper()
	releases, err := flagfile.Find(content, format)
	require.NoError(t, err)
	for _, r := range releases {
		if r.FlagKey == flagKey && r.Rule == rule {
			return r
		}
	}
	require.Failf(t, "not found", "flag %s rule %q in %+v", flagKey, rule, releases)
	return flagfile.Release{}
}

func TestFind(t *testing.T) {
	const file = `
std: {metadata: {m: &std [{name: e, type: errors, total: t, bad: b, tolerance: 0.3}]}, variations: {a: 1}, defaultRule: {variation: a}}
bool:
  variations: {True: true, False: false}
  defaultRule:
    variation: False
    guardedRollout: {to: True, stepDuration: 5m, metrics: *std}
rules:
  disable: true
  variations: {a: 1, b: 2}
  defaultRule: {variation: a, name: ignored, guardedRollout: {from: a, to: b, metrics: *std}}
  targeting:
    - {name: r1, disable: true, variation: a, guardedRollout: {to: b, metrics: *std}}
    - {variation: a, guardedRollout: {to: b, metrics: *std}}
`
	releases, err := flagfile.Find([]byte(file), "")
	require.NoError(t, err)
	require.Len(t, releases, 4)
	want := []plan.Metric{{Name: "e", Type: engine.KindErrors, Total: "t", Bad: "b", Tolerance: 0.3}}
	assert.Equal(t, flagfile.Release{FlagKey: "bool", Plan: plan.GuardedRollout{From: "False", To: "True",
		StepDuration: plan.Duration(5 * time.Minute), Metrics: want}}, releases[0])
	assert.Equal(t, flagfile.Release{FlagKey: "rules", Disabled: true,
		Plan: plan.GuardedRollout{From: "a", To: "b", Metrics: want}}, releases[1])
	assert.Equal(t, "r1", releases[2].Rule)
	assert.True(t, releases[2].Disabled)
	assert.NoError(t, releases[2].Err)
	assert.Equal(t, "targeting[1]", releases[3].Rule)
	assert.ErrorContains(t, releases[3].Err, "needs a name")
}

func TestFind_Errors(t *testing.T) {
	const good = `"good": {"variations": {"a": 1, "b": 2}, "defaultRule": {"variation": "a", "guardedRollout":
		{"to": "b", "metrics": [{"name": "e", "type": "errors", "total": "t", "bad": "b"}]}}}`
	const m = `"metrics": [{"name": "e", "type": "errors", "total": "t", "bad": "b"}]`
	flag := func(rule, rest string) string {
		return `{"variations": {"a": 1, "b": 2}, "defaultRule": ` + rule + rest + `}`
	}
	for name, tt := range map[string]struct{ bad, want string }{
		"no metric":       {flag(`{"variation": "a", "guardedRollout": {"to": "b"}}`, ""), "at least one metric"},
		"typo":            {flag(`{"variation": "a", "guardedRollout": {"to": "b", "setle": "5s", `+m+`}}`, ""), `unknown field "setle"`},
		"type":            {flag(`{"variation": "a", "guardedRollout": {"to": "b", "settle": "5 parsecs", `+m+`}}`, ""), "5 parsecs"},
		"not an object":   {flag(`{"variation": "a", "guardedRollout": 5}`, ""), "invalid guardedRollout"},
		"no from":         {flag(`{"percentage": {"a": 100}, "guardedRollout": {"to": "b", `+m+`}}`, ""), "from is required"},
		"same variation":  {flag(`{"variation": "b", "guardedRollout": {"to": "b", `+m+`}}`, ""), "same variation"},
		"unknown":         {flag(`{"variation": "a", "guardedRollout": {"to": "c", `+m+`}}`, ""), `"c" does not exist`},
		"invalid flag":    {`{"targeting": "x", "defaultRule": {"guardedRollout": {}}}`, "invalid flag"},
		"in the schedule": {flag(`{"variation": "a"}`, `, "scheduledRollout": [{"defaultRule": {"guardedRollout": {}}}]`), "not supported in scheduledRollout"},
		"in a rule of the schedule": {flag(`{"variation": "a"}`,
			`, "scheduledRollout": [{"targeting": [{"name": "x"}, {"guardedRollout": {}}]}]`), "not supported in scheduledRollout"},
		"schedule of the default rule": {flag(`{"variation": "a", "guardedRollout": {"to": "b", `+m+`}}`,
			`, "scheduledRollout": [{"targeting": []}, {"defaultRule": {"percentage": {"b": 100}}}]`), "scheduledRollout[1]"},
		"schedule of a rule": {flag(`{"variation": "a"}`, `, "targeting": [{"name": "r", "variation": "a", "guardedRollout": {"to": "b", `+m+`}}],
			"scheduledRollout": [{"targeting": [{"name": "other", "variation": "b"}, {"name": "r", "progressiveRollout": {}}]}]`), "scheduledRollout[0]"},
		"same names": {flag(`{"variation": "a"}`, `, "targeting": [{"name": "r", "variation": "a", "guardedRollout": {"to": "b", `+m+`}},
			{"name": "r"}]`), "several targeting rules"},
	} {
		for _, format := range []string{"json", "yaml"} { // JSON without tabs is YAML
			t.Run(name+" "+format, func(t *testing.T) {
				releases, err := flagfile.Find([]byte(`{"bad": `+tt.bad+`, "null": null, "other": {"disable": 5}, `+good+`}`), format)
				require.NoError(t, err)
				require.Len(t, releases, 2)
				assert.Equal(t, "bad", releases[0].FlagKey)
				assert.ErrorContains(t, releases[0].Err, tt.want)
				assert.Equal(t, "good", releases[1].FlagKey)
				assert.NoError(t, releases[1].Err)
				assert.Equal(t, "a", releases[1].Plan.From)
			})
		}
	}
}

func TestFind_HarmlessSchedule(t *testing.T) {
	const file = `f:
  variations: {a: 1, b: 2}
  defaultRule: {variation: a, guardedRollout: {to: b, metrics: [{name: e, type: errors, total: t, bad: b}]}}
  scheduledRollout: [{date: 2020-01-01T00:00:00Z, targeting: [{name: x, variation: b}], trackEvents: false}]
`
	assert.NoError(t, find(t, []byte(file), "yaml", "f", "").Err)
}

func TestFind_InvalidFile(t *testing.T) {
	for format, content := range map[string]string{"yaml": "a: [", "json": "{", "toml": "", "TOML": "a = 1"} {
		_, err := flagfile.Find([]byte(content), format)
		assert.Error(t, err, format)
	}
	releases, err := flagfile.Find(nil, "yaml")
	require.NoError(t, err)
	assert.Empty(t, releases)
}
