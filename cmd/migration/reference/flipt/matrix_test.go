package flipt

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flipt"
)

// TestEveryPair compares each operator, with each value, for each attribute.
func TestEveryPair(t *testing.T) {
	var raw []byte
	flags := array{}
	add := func(kind, operator, value string) {
		flags = append(flags, obj{
			"key": fmt.Sprintf("%03d-%s-%s", len(flags), kind, operator), "enabled": true, "name": "n",
			"type": "BOOLEAN_FLAG_TYPE", "rollouts": array{obj{"type": "SEGMENT_ROLLOUT_TYPE", "segment": obj{
				"value": false, "segmentOperator": "AND_SEGMENT_OPERATOR", "segments": array{obj{
					"key": "s", "name": "s", "matchType": "ALL_SEGMENT_MATCH_TYPE", "constraints": array{obj{
						"id": "1", "type": kind + "_CONSTRAINT_COMPARISON_TYPE", "property": "x", "operator": operator,
						"value": value,
					}},
				}},
			}}},
		})
	}
	values := map[string][]string{
		"STRING": words, "ENTITY_ID": words[:4], "BOOLEAN": {"", "true"},
		"NUMBER":   append(slices.Clone(numbers), "٣", "1 ", "--1", "+-1", "00", "1,000", "4294967297", "+", "-"),
		"DATETIME": append(slices.Clone(dates), "2024-13-01T00:00:00Z", "2024-01-01T24:00:00Z", "2024-01-01T00:60:00Z"),
	}
	lists := map[string][]string{
		"NUMBER": append(slices.Clone(numberLists), `[1]x`, `[+1]`, `[01]`, `[null]`, `[1,]`, ` [1] `, `{"a":1}`, `1`,
			`[true]`),
	}
	lists["STRING"] = append(slices.Clone(textLists), `["fr"]x`, `["fr",]`, `['fr']`, `[null]`, `"fr"`, `{"a":"fr"}`,
		`["\ud800"]`, `["\ud83d\ude00"]`, `["a\/b"]`, "[\"a\tb\"]", `[["fr"]]`)
	lists["ENTITY_ID"] = lists["STRING"][:5]
	for _, kind := range []string{"STRING", "ENTITY_ID", "NUMBER", "BOOLEAN", "DATETIME", "OTHER"} {
		for _, operator := range append(slices.Clone(append(texted, compared...)), "true", "false", "", "EQ") {
			list := values[kind]
			if (operator == "isoneof" || operator == "isnotoneof") && lists[kind] != nil {
				list = lists[kind]
			}
			if kind == "OTHER" {
				list = []string{"1"}
			}
			for _, v := range list {
				add(kind, operator, v)
			}
		}
	}
	raw, err := json.Marshal(obj{"namespace": obj{"key": "default"}, "flags": flags})
	require.NoError(t, err)
	attributes := slices.Concat(odd, values["NUMBER"], values["DATETIME"], []string{
		"2024-01-01T00:00:00+00", "2024-01-01T00:00:00+0000", "2024-01-01T00:00:00+24:00", "2024-01-01T00:00:00−00:00",
		"2024-01-01T00:00:00.123456789012Z", "2024-01-01T00:00:00.Z", "2024-01-01T00:00:00,5Z", "2016-12-31T23:59:61Z",
		"-2024-01-01T00:00:00Z", "+2024-01-01T00:00:00Z", "0000-01-01T00:00:00Z", "9999-12-31T23:59:59-23:59",
		"2024-1-1T00:00:00Z", "2024-01-01T0:00:00Z", "2024-01-00T00:00:00Z", "2023-12-31T23:59:59Z", "2024-01-01T00:00:01Z",
		"2024-01-01T00:00:00Z ", " 2024-01-01T00:00:00Z", "2024-01-01T00:00:00 Z", "a/b", "a\tb", "😀", "\uFFFD", "xfrx",
		"2024-01-01T00:00:00+23:59", "2024-01-01T00:00:00+00:60", "2024-01-01T00:00Z", "２０24-01-01T00:00:00Z", "\u00a0",
	})
	users := []map[string]any{{"entityId": "u", "context": map[string]string{}, "engine": "client"}} //nolint:prealloc // a test
	for _, v := range attributes {
		users = append(users, map[string]any{"entityId": v, "context": map[string]string{"x": v}, "engine": "client"})
	}
	report, err := prove.Run(flipt.Vendor{}, Reference{}, prove.Options{Raw: raw, Users: users, Workers: 2,
		MaxDifferences: 15})
	require.NoError(t, err)
	for _, d := range report.Differences {
		i, _ := strconv.Atoi(d.Flag[:3])
		t.Logf("%s %s %q: want %v got %v", d.Path, d.Flag, d.User["entityId"], d.Expected.Value, d.Got.Value)
		if i < len(flags) {
			f, _ := json.Marshal(flags[i])
			t.Logf("%s", f)
		}
	}
	require.Zero(t, report.Answers-report.Identical)
	t.Logf("%d answers", report.Answers)
}
