package growthbook_test

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/growthbook"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/growthbook"
)

// TestEdgeCases compares every rule below for every user below: what random flags seldom reach.
func TestEdgeCases(t *testing.T) {
	conditions := []string{
		`{"tags.1":"b"}`, `{"tags.01":"b"}`, `{"tags.+1":"b"}`, `{"tags.-1":{"$exists":false}}`, `{"tags.length":2}`, `{"tags.9":null}`,
		`{"version":{"$vgt":"1.1000.0"}}`, `{"version":{"$vlt":"10000.0.0"}}`, `{"version":{"$veq":"v1.10000"}}`,
		`{"$savedGroup":{"id":"self"}}`, `{"$not":{"$savedGroup":{"id":"self"}}}`, `{"$savedGroup":{"id":"ping"}}`,
		`{"$not":{"$savedGroup":{"id":"pong"}}}`, `{"$savedGroup":{"id":"twice"}}`, `{"$savedGroup":{"id":"remote"}}`,
		`{"id":{"$inGroup":"self"}}`, `{"id":{"$notInGroup":"list"}}`, `{"id":{"$inGroup":"ids"}}`,
		`{"tags":{"$elemMatch":{"$not":{"$eq":"b"}}}}`, `{"tags":{"$elemMatch":{"$not":{"name":"b"}}}}`, `{"tags":{"$elemMatch":{}}}`,
		`{"objects":{"$elemMatch":{"$not":{"name":"b"}}}}`, `{"objects":{"$elemMatch":{"$or":[{"name":"b"},{"name":"c"}]}}}`,
		`{"objects":{"$elemMatch":{"$and":[{"$not":{"name":"b"}}]}}}`, `{"objects":{"$elemMatch":{"$savedGroup":{"id":"list"}}}}`,
		`{"tags":{"$size":{"$gt":1}}}`, `{"tags":{"$size":{}}}`, `{"tags":{"$all":[{"$in":["b"]}]}}`, `{"tags":{"$all":[]}}`,
		`{"n":{"$gt":"5"}}`, `{"n":{"$lt":5}}`, `{"n":{"$gte":5,"$lt":10}}`, `{"n":{"$ne":5}}`, `{"n":5}`, `{"n":{"$not":{"$gt":5}}}`, `{"n":{"$type":"number"}}`,
		`{"id":{"$ini":["U1"]}}`, `{"id":{"$regex":"("}}`, `{"id":{"$not":{"$regex":"("}}}`, `{"$nor":[]}`, `{"$or":[]}`, `{"$and":[]}`,
		`{"id":{"$exists":0}}`, `{"id":{"$exists":""}}`, `{"id":{"$exists":null}}`, `{"id":{"$exists":[]}}`,
	}
	rules := make([]string, 0, len(conditions))
	for _, c := range conditions {
		rules = append(rules, `{"force":"yes","condition":`+c+`}`)
	}
	rules = append(rules,
		`{"variations":[0,1],"hashVersion":2,"filters":[{"seed":"__a","hashVersion":1,"ranges":[[0,0.2],[0.5,1]]}]}`,
		`{"variations":[0,1],"filters":[{"seed":"__a","hashVersion":1,"attribute":"n","ranges":[[0,0.5]]}]}`,
		`{"variations":[0,1],"namespace":["a",0,0.5]}`, `{"variations":[0,1],"key":"other"}`,
		`{"variations":[0,1],"key":"other","seed":"f"}`, `{"variations":[0,1],"key":"other","seed":"other"}`,
		`{"variations":[0,1],"hashAttribute":"n"}`, `{"force":2,"coverage":0.5,"hashAttribute":"n"}`, `{"force":2,"coverage":0}`,
		`{"variations":[0,1],"weights":[0.5,0.5],"coverage":0}`, `{"force":2,"range":[0.2,0.4],"coverage":0}`,
		`{"force":2,"parentConditions":[{"id":"parent","condition":{"value.a":1}},{"id":"loop","condition":{"value":1}}]}`,
		`{"force":2,"parentConditions":[{"id":"parent","condition":{"$savedGroup":{"id":"parents"}},"gate":true}]}`,
	)
	features := map[string]any{
		"parent": map[string]any{"defaultValue": map[string]any{"a": 1}},
		"loop":   map[string]any{"rules": []any{map[string]any{"parentConditions": []any{map[string]any{"id": "loop"}}}}},
	}
	for i, r := range rules {
		features[fmt.Sprintf("f%d", i)] = map[string]any{"defaultValue": "no", "rules": []any{json.RawMessage(r)}}
	}
	raw, err := json.Marshal(map[string]any{"features": features, "savedGroups": json.RawMessage(`{
		"self":{"type":"condition","condition":{"$or":[{"$savedGroup":{"id":"self"}},{"id":"u1"}]}},
		"ping":{"type":"condition","condition":{"$savedGroup":{"id":"pong"}}},
		"pong":{"type":"condition","condition":{"$or":[{"id":"u2"},{"$savedGroup":{"id":"ping"}}]}},
		"twice":{"type":"condition","condition":{"$and":[{"$savedGroup":{"id":"list"}},{"$savedGroup":{"id":"list"}}]}},
		"parents":{"type":"condition","condition":{"value":{"$exists":true}}},
		"list":{"type":"list","attributeKey":"id","values":["u1","u3"]},"ids":["u1"],"remote":{"type":"remote","attributeKey":"id"}}`)})
	require.NoError(t, err)

	//nolint:prealloc // a test
	users := []map[string]any{
		{}, {"id": ""}, {"id": 0}, {"id": nil}, {"id": true}, {"id": 12},
		{"n": 5}, {"n": 5.5}, {"n": "10"}, {"n": 1e21}, {"n": math.NaN()}, {"n": math.Inf(1)}, {"id": math.NaN()},
		{"version": "1.200.0"}, {"version": "1.10000"}, {"version": "v1.2000.0"}, {"version": "9999.0.0"}, {"version": 2}, {"version": ""},
		{"tags": []any{"a", "b"}}, {"tags": []string{"b"}}, {"tags": []any{}}, {"tags": "ab"}, {"tags": map[string]any{"01": "b", "length": 2}},
		{"objects": []any{map[string]any{"name": "b"}, map[string]any{"id": "u1"}}}, {"objects": []any{map[string]any{"name": "b"}}},
		{"objects": []any{"b", nil, []any{}}}, {"id": "u1", "$groups": []any{"remote"}},
	}
	for i := range 60 {
		users = append(users, map[string]any{"id": fmt.Sprintf("u%d", i), "n": i})
	}
	report, err := prove.Run(growthbook.Vendor{}, reference.Reference{}, prove.Options{Raw: raw, Users: users, MaxDifferences: 5})
	require.NoError(t, err)
	for _, d := range report.Differences {
		t.Errorf("%s (%s) %s: want %+v, got %+v, user %v, rule %s", d.Flag, d.Path, d.Why, d.Expected, d.Got, d.User, features[d.Flag])
	}
	require.True(t, report.Exact())
}
