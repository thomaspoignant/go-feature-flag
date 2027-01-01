package flagfile_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
)

var (
	started = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	since   = started.Add(time.Hour)
)

func ramping(percentage float64) engine.State {
	return engine.State{Status: engine.StatusRamping, Step: 1, Percentage: percentage, Started: started, Since: since,
		Reason: "no harm in 100 outcomes at 1%"}
}

func state(status engine.Status) engine.State {
	s := engine.State{Status: status, Step: 1, Started: started, Since: since, Reason: `errors: "5xx" is #1`}
	if status == engine.StatusCompleted {
		s.Percentage = 100
	}
	return s
}

const metrics = `[{name: errors, type: errors, total: 'http_total{app="x"}', bad: 'http_total{app="x",code=~"5.."}'}]`

const yamlFile = `# Flags of the shop.
first:   # do not touch
  variations: {on: true, off: false}
  defaultRule: {variation: "off"}


checkout:
  variations:
    old: 'a'   # the current one
    new: "b"
  targeting:
    # internal users
    - name: beta
      query: beta eq "false"
      variation: old
  defaultRule:
    variation: old   # served today

    # Released by the guard.
    guardedRollout:
      from: old
      to: new
      metrics: ` + metrics + `

  # who owns it
  metadata:
    team: shop

# last comment
last:
  variations:
    A: 1
    B: 2
  defaultRule:
    percentage:
      A: 20
      B: 80
`

func TestApply_YAMLText(t *testing.T) {
	out := []byte(yamlFile)
	block := "\n    # Released by the guard.\n"
	plan := "    guardedRollout:\n      from: old\n      to: new\n      metrics: " + metrics + "\n"
	stateText := func(status, percentage, reason string) string {
		return "      state:\n        status: " + status + "\n        step: 1\n        percentage: " + percentage +
			"\n        started: 2026-01-02T03:04:05Z\n        since: 2026-01-02T04:04:05Z\n        reason: " + reason + "\n"
	}
	progressive := func(p string) string {
		return "    progressiveRollout:\n" +
			"      initial:\n        variation: old\n        percentage: " + p + "\n        date: 2026-01-02T04:04:05Z\n" +
			"      end:\n        variation: new\n        percentage: " + p + "\n        date: 2026-01-02T04:04:06Z\n"
	}
	original := "    variation: old   # served today\n" + block + plan
	require.Contains(t, yamlFile, original)
	const harmless = "no harm in 100 outcomes at 1%"
	for _, tt := range []struct {
		next engine.State
		want string
	}{
		{ramping(12.5), "    variation: old   # served today\n" + progressive("12.5") + block + plan +
			stateText("ramping", "12.5", harmless)},
		{ramping(50), "    variation: old   # served today\n" + progressive("50") + block + plan +
			stateText("ramping", "50", harmless)},
		{state(engine.StatusProbing), "    variation: old   # served today\n" + block + plan +
			stateText("probing", "0", `'errors: "5xx" is #1'`)},
		{state(engine.StatusCompleted), "    variation: new   # served today\n" + block + plan +
			stateText("completed", "100", `'errors: "5xx" is #1'`)},
	} {
		t.Run(string(tt.next.Status), func(t *testing.T) {
			var err error
			out, err = flagfile.Apply(out, "yaml", "checkout", "", tt.next)
			require.NoError(t, err)
			assert.Equal(t, strings.Replace(yamlFile, original, tt.want, 1), string(out))
		})
	}
}

const jsonFile = `{
    "first": {"variations": {"on": true, "off": false}, "defaultRule": {"variation": "off"}},
    "checkout": {
        "variations": {"old": "a", "new": "b \ud83d\ude00"},
        "targeting": [
            {"name": "other", "query": "a eq \"}\"", "variation": "old"},
            {
                "name": "beta",
                "percentage": {"old": 100, "new": 0},
                "guardedRollout": {
                    "from": "old",
                    "to": "new",
                    "metrics": [{"name": "e", "type": "errors", "total": "t{a=\"[\"}", "bad": "b"}]
                },
                "query": "beta eq \"true\""
            }
        ],
        "defaultRule": {"variation": "old"}
    }
}`

func TestApply_JSONText(t *testing.T) {
	out, err := flagfile.Apply([]byte(jsonFile), "json", "checkout", "beta", ramping(5))
	require.NoError(t, err)
	want := strings.Replace(jsonFile, `                "percentage": {"old": 100, "new": 0},
`, `                "variation": "old",
                "progressiveRollout": {
                    "initial": {
                        "variation": "old",
                        "percentage": 5,
                        "date": "2026-01-02T04:04:05Z"
                    },
                    "end": {
                        "variation": "new",
                        "percentage": 5,
                        "date": "2026-01-02T04:04:06Z"
                    }
                },
`, 1)
	want = strings.Replace(want, `"bad": "b"}]
`, `"bad": "b"}],
                    "state": {
                        "status": "ramping",
                        "step": 1,
                        "percentage": 5,
                        "started": "2026-01-02T03:04:05Z",
                        "since": "2026-01-02T04:04:05Z",
                        "reason": "no harm in 100 outcomes at 1%"
                    }
`, 1)
	assert.Equal(t, want, string(out))
}

func TestApply_ImpossibleStates(t *testing.T) {
	noDate := ramping(5)
	noDate.Since = time.Time{}
	half := state(engine.StatusCompleted)
	half.Percentage = 95
	for name, tt := range map[string]struct {
		next engine.State
		want string
	}{
		"0%":            {ramping(0), "ramping at 0%"},
		"too small":     {ramping(0.0001), "ramping at 0.0001%"},
		"negative":      {ramping(-1), "ramping at -1%"},
		"more than all": {ramping(101), "ramping at 101%"},
		"NaN":           {ramping(math.NaN()), "ramping at NaN%"},
		"no date":       {noDate, "without a date"},
		"completed":     {half, "completed at 95%"},
		"unknown":       {state("paused"), `unknown status "paused"`},
		"empty":         {engine.State{}, `unknown status ""`},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := flagfile.Apply([]byte(yamlFile), "yaml", "checkout", "", tt.next)
			require.ErrorContains(t, err, tt.want)
			assert.Nil(t, out)
		})
	}
}

// Every layout must be editable, or refused: never broken. The rule under test is the default rule, or r1.
var layouts = map[string]struct {
	format, rule, content string
}{
	"only a guardedRollout and a name first": {"yaml", "", `f:
  variations: {old: 1, new: 2}
  defaultRule:
    guardedRollout: {from: old, to: new, metrics: ` + metrics + `}
    name: x`},
	"dash with the percentage": {"yaml", "r1", `f:
  targeting:
  - percentage: # split
      old: 100
      new: 0
      # inside
    # about the name
    name: r1
    query: beta eq "true"
    guardedRollout:
        from: old
        to: new
        metrics:
        - {name: e, type: errors, total: t, bad: b}
        # end of the list
  # about the next one
  -
    query: a eq "b"
    variation: old
  variations: {old: 1, new: 2}
  defaultRule: {variation: old}
`},
	"dash alone": {"yaml", "r1", `f:
  variations: {old: 1, new: 2}
  defaultRule: {variation: old}
  targeting:
  -
    name: r1
    query: beta eq "true"
    variation: 'old' # why
    guardedRollout: {to: new, metrics: ` + metrics + `}
  -
    query: a eq "b"
    variation: old
`},
	"flow in YAML": {"yaml", "r1", `f: {variations: {old: 1, new: 2}, defaultRule: {variation: old},
  targeting: [{name: x, query: 'beta eq "false"', variation: old}, {name: r1, query: 'beta eq "true"', guardedRollout: {to: new, # it's new
     metrics: ` + metrics + `}, percentage: {old: 100}, variation: old,}]}
`},
	"multi-line flow in YAML": {"yaml", "", `f:
  variations: {old: 1, new: 2}
  defaultRule: {
    progressiveRollout: {
      initial: {variation: old, percentage: 0, date: 2020-01-01T00:00:00Z},
      end: {variation: old, percentage: 100, date: 2030-01-01T00:00:00Z}
    },
    variation: old, # today
    guardedRollout: {
      to: new,
      metrics: ` + metrics + `
    }
  }
`},
	"JSON in YAML": {"yaml", "", `{"f":{"variations":{"old":1,"new":2},"defaultRule":{"guardedRollout":{"from":"old","to":"new",` +
		`"metrics":[{"name":"e","type":"errors","total":"t","bad":"b"}]}}}}`},
	"minified JSON": {"json", "", `{"f":{"variations":{"old":1,"new":2},"defaultRule":{"guardedRollout":{"from":"old","to":"new",` +
		`"metrics":[{"name":"e","type":"errors","total":"t","bad":"b"}]},"percentage":{"old":1}}}}`},
	"JSON with tabs": {"json", "", "{\n\t\"f\": {\n\t\t\"variations\": {\"old\": 1, \"new\": 2},\n\t\t\"defaultRule\": {\n" +
		"\t\t\t\"percentage\": {\"old\": 1},\n\t\t\t\"guardedRollout\": {\"from\": \"old\", \"to\": \"new\", \"metrics\": [\n" +
		"\t\t\t\t{\"name\":\"e\",\"type\":\"errors\",\"total\":\"t\",\"bad\":\"b\"}]}\n\t\t}\n\t}\n}\n"},
	"empty JSON values": {"json", "", `{"f": {"variations": {"old": 1, "new": 2}, "defaultRule": {"variation": "old",
  "percentage": null, "progressiveRollout": null, "guardedRollout": {"from": "", "to": "new",
  "metrics": [{"name":"e","type":"errors","total":"t","bad":"b"}], "state": null}}}}`},
	"empty YAML values": {"yaml", "", `f:
  variations: {old: 1, new: 2}
  defaultRule:
    variation:
    percentage:
    progressiveRollout:
    guardedRollout:
      from: old
      state:
      to: new
      metrics: ` + metrics + `
`},
	"Windows line breaks": {"yaml", "", strings.ReplaceAll(`f:
  variations: {old: 1, new: 2}
  defaultRule:
    percentage: {old: 100}
    guardedRollout:
      from: old
      to: new
      metrics: `+metrics+`
g:
  variations: {old: 1}
  defaultRule: {variation: old}
`, "\n", "\r\n")},
	"anchors in the plan": {"yaml", "", `f:
  variations: {old: 1, new: 2}
  defaultRule:
    variation: >-
      old
    guardedRollout: &guard
      from: old
      to: &to new
      metrics: &std
        - name: e
          type: latency
          histogram: |
            h{code="200"}
      state: {status: ramping, step: 0, percentage: 1, started: 2020-01-01T00:00:00Z, since: 2020-01-01T00:00:00Z, reason: x}
g:
  variations: {old: 1, new: 2}
  metadata: {metrics: *std}
  defaultRule: {variation: old}
`},
	"several documents and wide characters": {"yaml", "", `é: {variations: {a: 1}, defaultRule: {variation: a}}
f:
  variations: {"old": "déjà", new: "vu"}
  defaultRule: !!map
    "variation": "old" # déjà
    guardedRollout:
      from: old
      to: new
      metrics: ` + metrics + `
---
other: document
`},
	"plan first in the item": {"yaml", "r1", `f:
  variations: {old: 1, new: 2}
  defaultRule: {variation: old}
  targeting:
    - guardedRollout:
        from: old
        to: new
        metrics: ` + metrics + `
      # the name
      name: r1
      query: beta eq "true"
    - name: r2
      query: beta eq "true"
      variation: old`},
}

func TestApply_Layouts(t *testing.T) {
	for name, tt := range layouts {
		t.Run(name, func(t *testing.T) {
			checkRelease(t, []byte(tt.content), tt.format, "f", tt.rule, "old", "new")
		})
	}
	t.Run("YAML file", func(t *testing.T) {
		checkRelease(t, []byte(yamlFile), "yaml", "checkout", "", "old", "new")
	})
	t.Run("JSON file", func(t *testing.T) {
		checkRelease(t, []byte(jsonFile), "json", "checkout", "beta", "old", "new")
	})
}

func TestApply_KeepsComments(t *testing.T) {
	out := layouts["dash with the percentage"].content
	for _, next := range []engine.State{ramping(5), state(engine.StatusRolledBack)} {
		b, err := flagfile.Apply([]byte(out), "yaml", "f", "r1", next)
		require.NoError(t, err)
		out = string(b)
		for _, comment := range []string{" # about the name\n    name: r1", "# end of the list", "\n  # about the next one\n  -\n"} {
			assert.Contains(t, out, comment)
		}
	}
	assert.Contains(t, out, "\n        state:\n            status: rolledBack\n", "not the indentation of the file")
	b, err := flagfile.Apply([]byte(layouts["dash alone"].content), "yaml", "f", "r1", state(engine.StatusCompleted))
	require.NoError(t, err)
	assert.Contains(t, string(b), "variation: 'new' # why\n")
}

func TestApply_Reason(t *testing.T) {
	for _, format := range []string{"yaml", "json"} {
		content := map[string]string{"yaml": yamlFile, "json": jsonFile}[format]
		rule := map[string]string{"yaml": "", "json": "beta"}[format]
		for in, want := range map[string]string{
			"line 1\nline 2\x00\x7f\u2028":   "line 1 line 2",
			"bad \xff utf-8 😀 <b> & \\":      "bad ? utf-8 😀 <b> & \\",
			"true":                           "true",
			"held: [in doubt: sales: eu]":    "held: [in doubt: sales: eu]",
			"- 'a': \"b\" # c":               "- 'a': \"b\" # c",
			strings.Repeat("long text ", 90): strings.TrimSpace(strings.Repeat("long text ", 90)),
		} {
			next := state(engine.StatusRolledBack)
			next.Reason = in
			out, err := flagfile.Apply([]byte(content), format, "checkout", rule, next)
			require.NoError(t, err, "%q", in)
			assert.Equal(t, want, find(t, out, format, "checkout", rule).Plan.State.Reason)
		}
	}
}

func TestApply_Refused(t *testing.T) {
	const flagG = "g:\n  variations: {old: 1, new: 2}\n  defaultRule:\n"
	const guard = "guardedRollout: {from: old, to: new, metrics: " + metrics + "}"
	for name, tt := range map[string]struct {
		format, rule, content, want string
	}{
		"toml":         {"toml", "", "", "not supported in TOML"},
		"syntax":       {"yaml", "", "a: [", "could not parse"},
		"json syntax":  {"json", "", "{", "could not parse"},
		"no flag":      {"yaml", "", "a: {}", "not found"},
		"null flag":    {"yaml", "", "g:", "not found"},
		"no guard":     {"yaml", "", flagG + "    variation: old", "not found"},
		"no rule":      {"yaml", "r1", flagG + "    variation: old\n    " + guard, "not found"},
		"invalid flag": {"yaml", "", "g: {targeting: 1, " + guard + "}", "cannot unmarshal"},
		"unknown to":   {"yaml", "", flagG + "    " + strings.Replace(guard, "to: new", "to: next", 1), `"next" does not exist`},
		"unknown from": {"yaml", "", flagG + "    " + strings.Replace(guard, "from: old", "from: next", 1), `"next" does not exist`},
		"alias": {"yaml", "", "x: {variations: {old: 1}, defaultRule: &r {variation: old, " + guard + "}}\n" +
			"g: {variations: {old: 1, new: 2}, defaultRule: *r}", "YAML anchor"},
		"merge": {"yaml", "", "x: &x {variations: {old: 1, new: 2}, defaultRule: {variation: old, " + guard + "}}\n" +
			"g:\n  <<: *x", "YAML anchor"},
		"the rule is used elsewhere": {"yaml", "", flagG + "    &r\n    variation: old\n    " + guard +
			"\nx: {variations: {old: 1, new: 2}, defaultRule: *r}", "another part"},
		"the removed field is used elsewhere": {"yaml", "", flagG + "    percentage: &p {old: 100}\n    " + guard +
			"\nx: {variations: {old: 1, new: 2}, defaultRule: {percentage: *p}}", "anchor"},
		"the percentage is merged": {"yaml", "", "x: {variations: {old: 1}, defaultRule: &r {percentage: {old: 100}}}\n" +
			flagG + "    <<: *r\n    " + guard, "still has a percentage"},
		"valid but odd syntax": {"yaml", "", flagG + "    " + strings.Replace(guard, "metrics: ", "x:: [a], metrics: ", 1),
			"could not locate"},
		"same names": {"yaml", "r1", "g: {variations: {old: 1, new: 2}, defaultRule: {variation: old}, targeting: [{name: r1, " +
			guard + "}, {name: r1, variation: old}]}", "several"},
		"schedule": {"yaml", "", flagG + "    " + guard +
			"\n  scheduledRollout: [{date: 2030-01-01T00:00:00Z, defaultRule: {variation: new}}]", "scheduledRollout[0]"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := flagfile.Apply([]byte(tt.content), tt.format, "g", tt.rule, ramping(5))
			require.ErrorContains(t, err, tt.want)
		})
	}
	_, err := flagfile.Apply([]byte("a: {}"), "yaml", "g", "", ramping(5))
	assert.ErrorIs(t, err, flagfile.ErrNotFound)
}

// A harmful release must be stopped even if somebody broke its plan in the meantime.
func TestApply_RollbackOfABrokenPlan(t *testing.T) {
	const content = `f:
  variations: {old: 1}
  defaultRule:
    progressiveRollout:
      initial: {variation: old, percentage: 5, date: 2020-01-01T00:00:00Z}
      end: {variation: old, percentage: 5, date: 2020-01-02T00:00:00Z}
    guardedRollout: {from: old, to: gone, typo: 1, metrics: []}
  scheduledRollout: [{date: 2090-01-01T00:00:00Z, defaultRule: {variation: old}}]
`
	require.Error(t, find(t, []byte(content), "yaml", "f", "").Err)
	out, err := flagfile.Apply([]byte(content), "yaml", "f", "", state(engine.StatusRolledBack))
	require.NoError(t, err)
	assert.NotContains(t, string(out), "progressiveRollout")
	assert.Contains(t, string(out), "variation: old\n")
}
