package launchdarkly

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	evaluation "github.com/launchdarkly/go-server-sdk-evaluation/v3"
	"github.com/launchdarkly/go-server-sdk-evaluation/v3/ldmodel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	vendor "github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

// reads counts the flags and the segments that the Go SDK reads while it evaluates.
type reads struct {
	evaluation.DataProvider
	count int
}

func (r *reads) GetFeatureFlag(key string) *ldmodel.FeatureFlag {
	r.count++
	return r.DataProvider.GetFeatureFlag(key)
}

func (r *reads) GetSegment(key string) *ldmodel.Segment {
	r.count++
	return r.DataProvider.GetSegment(key)
}

// countReads makes an evaluator of this package count what the Go SDK reads.
func countReads(t *testing.T, e prove.Evaluator) *reads {
	t.Helper()
	own, ok := e.(*evaluator)
	require.True(t, ok)
	out := &reads{DataProvider: own}
	own.evaluator = evaluation.NewEvaluator(out)
	return out
}

type object = map[string]any

func flagWith(key string, rules, prerequisites []object) object {
	return object{"key": key, "version": 1, "on": true, "salt": "s", "variations": []bool{true, false}, "offVariation": 1,
		"fallthrough": object{"variation": 0}, "rules": rules, "prerequisites": prerequisites}
}

func segmentWith(key string, included []string, needs ...string) object {
	out := object{"key": key, "version": 1, "salt": "s", "included": included, "rules": []object{}}
	if len(needs) > 0 {
		out["rules"] = []object{{"clauses": []object{inAny(needs...)}}}
	}
	return out
}

func inAny(segments ...string) object {
	return object{"attribute": "", "op": "segmentMatch", "values": segments}
}

// manyRules writes a flag with rules that each name a different segment. needs is what each segment needs.
func manyRules(rules int, needs ...string) object {
	list, segments := make([]object, rules), object{}
	for i := range list {
		key := fmt.Sprintf("s%d", i)
		list[i] = object{"id": fmt.Sprintf("r%d", i), "variation": i % 2, "clauses": []object{inAny(key)}}
		segments[key] = segmentWith(key, []string{fmt.Sprintf("user-%d", i)}, needs...)
	}
	for _, key := range needs {
		segments[key] = segmentWith(key, []string{"nobody"})
	}
	return object{"flags": object{"f0": flagWith("f0", list, nil)}, "segments": segments}
}

// flagLevels writes flags that each require the next ones: a chain when it is one, a diamond when they are two.
func flagLevels(count, next int) object {
	flags := object{}
	for i := range count {
		var needs []object
		for j := i + 1; j < min(count, i+1+next); j++ {
			needs = append(needs, object{"key": fmt.Sprintf("f%d", j), "variation": 0})
		}
		key := fmt.Sprintf("f%d", i)
		flags[key] = flagWith(key, nil, needs)
	}
	return object{"flags": flags, "segments": object{}}
}

// segmentLevels is the same with segments, and one flag.
func segmentLevels(count, next int) object {
	segments := object{}
	for i := range count {
		var needs []string
		for j := i + 1; j < min(count, i+1+next); j++ {
			needs = append(needs, fmt.Sprintf("s%d", j))
		}
		key := fmt.Sprintf("s%d", i)
		segments[key] = segmentWith(key, []string{}, needs...)
	}
	rules := []object{{"id": "r", "variation": 1, "clauses": []object{inAny("s0")}}}
	return object{"flags": object{"f0": flagWith("f0", rules, nil)}, "segments": segments}
}

// TestReads checks that the number that limits the work of a comparison is what the Go SDK really reads.
func TestReads(t *testing.T) {
	tests := []struct {
		name     string
		document object
		want     int
	}{
		{"nothing else", flagLevels(1, 1), 0},
		{"400 rules", manyRules(400), 400},
		{"2,000 rules", manyRules(2000), 2000},
		{"a segment that all the others need", manyRules(400, "common"), 800},
		{"a chain of flags", flagLevels(60, 1), 59},
		{"a chain of segments", segmentLevels(60, 1), 60},
		{"a diamond of flags", flagLevels(20, 2), 17709},
		{"a diamond of segments", segmentLevels(20, 2), 17710},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(tt.document)
			require.NoError(t, err)
			file, _, err := vendor.Vendor{}.Import(raw)
			require.NoError(t, err)
			en, err := engine.New(file, vendor.Vendor{}.Dialect())
			require.NoError(t, err)
			user := object{"kind": "user", "key": "somebody"}
			_, nested := en.ForUser(user, time.Now())("f0")

			e, err := Reference{}.New(raw)
			require.NoError(t, err)
			sdk := countReads(t, e)
			assert.Equal(t, "FALLTHROUGH", e.Evaluate("f0", user).Reason)
			assert.Equal(t, tt.want, sdk.count)
			assert.InDelta(t, sdk.count, nested, 0)
		})
	}
}
