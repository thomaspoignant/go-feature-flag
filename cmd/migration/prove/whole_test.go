package prove_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// importedFile gives the file of the import, as it is read again from the disk.
func importedFile(t *testing.T, vendor string, raw []byte) *flagfile.File {
	t.Helper()
	v, err := vendors.Get(vendor)
	require.NoError(t, err)
	file, _, err := v.Import(raw)
	require.NoError(t, err)
	data, err := file.Marshal("json")
	require.NoError(t, err)
	file, err = flagfile.Parse(data)
	require.NoError(t, err)
	return file
}

// longest finds the condition with the longest list of a file.
func longest(file *flagfile.File) (found *flagfile.Condition) {
	size := func(c *flagfile.Condition) (n int) {
		for _, v := range c.Values {
			n += len(fmt.Sprint(v))
		}
		return n
	}
	var walk func(c *flagfile.Condition)
	walk = func(c *flagfile.Condition) {
		if c == nil {
			return
		}
		if found == nil || size(c) > size(found) {
			found = c
		}
		walk(c.Not)
		for _, list := range [][]flagfile.Condition{c.All, c.Any} {
			for i := range list {
				walk(&list[i])
			}
		}
	}
	for _, def := range file.Flags {
		for i := range def.Targeting {
			walk(def.Targeting[i].If)
		}
	}
	for _, s := range file.Segments {
		for i := range s.Rules {
			walk(s.Rules[i].If)
		}
	}
	return found
}

// One value of a long list is never missed, also when no user has it.
func TestLongLists(t *testing.T) {
	const many = 60_000
	values := make([]string, many)
	for i := range values {
		values[i] = fmt.Sprintf("user-0-%d", i)
	}
	list, err := json.Marshal(values)
	require.NoError(t, err)
	in := strings.Replace(string(bigFlag(t, "flagsmith", 1, 1)), `"EQUAL"`, `"IN"`, 1)
	in = strings.Replace(in, `"user-0-0"`, `"`+strings.Join(values, ",")+`"`, 1)
	group := func(members string) []byte {
		return []byte(fmt.Sprintf(`{"features": {"flag": {"defaultValue": 0, "rules": [
			{"condition": {"id": {"$inGroup": "g"}}, "force": 1}]}}, "savedGroups": {"g": %s}}`, members))
	}
	some := func(n int) string {
		data, err := json.Marshal(values[:n])
		require.NoError(t, err)
		return string(data)
	}
	tests := []struct {
		name, vendor string
		raw          []byte
	}{
		{"unleash constraint", "unleash", bigFlag(t, "unleash", 1, many)},
		{"unleash segment", "unleash", []byte(`{"version": 2, "features": [{"name": "flag", "enabled": true, "strategies": [
			{"name": "default", "segments": [1]}]}], "segments": [{"id": 1, "name": "s", "constraints": [
			{"contextName": "userId", "operator": "IN", "values": ` + string(list) + `}]}]}`)},
		{"statsig", "statsig", bigFlag(t, "statsig", 1, many)},
		{"flagsmith", "flagsmith", []byte(in)},
		{"flipt", "flipt", bigFlag(t, "flipt", 1, many)},
		{"growthbook", "growthbook", bigFlag(t, "growthbook", 1, many)},
		{"launchdarkly", "launchdarkly", bigFlag(t, "launchdarkly", 1, many)},
		{"configcat", "configcat", bigFlag(t, "configcat", 1, many)},
		{"growthbook, group of 40", "growthbook", group(some(40))},
		{"growthbook, group of 3,000", "growthbook", group(some(3000))},
	}
	edits := []struct {
		name string
		edit func(list []any) []any // nil for the file of the import
		want string
	}{
		{"unedited", nil, ""},
		{"removed", func(list []any) []any { return slices.Delete(list, 33, 34) }, `"user-0-33" removed`},
		{"added", func(list []any) []any { return append(list, "somebody") }, `"somebody" added`},
		{"replaced", func(list []any) []any {
			list[33] = "somebody"
			return list
		}, `"user-0-33" removed`},
	}
	for _, tt := range tests {
		for _, e := range edits {
			t.Run(tt.name+", "+e.name, func(t *testing.T) {
				file := importedFile(t, tt.vendor, tt.raw)
				if e.edit != nil {
					edit(t, longest(file), e.edit)
				}
				report := run(t, tt.vendor, prove.Options{Raw: tt.raw, File: file, Random: 100, Seed: 1, Aim: -1})
				assert.Empty(t, report.Incomplete)
				if e.edit == nil {
					assert.True(t, report.Exact())
					assert.Empty(t, report.Changed)
					return
				}
				require.NotEmpty(t, report.Changed)
				assert.Contains(t, strings.Join(report.Changed[0].What, "\n"), e.want)
			})
		}
	}
}

// edit changes the list of a condition, which Flipt and Flagsmith write in a text.
func edit(t *testing.T, c *flagfile.Condition, change func(list []any) []any) {
	t.Helper()
	text, ok := c.Values[0].(string)
	if len(c.Values) > 1 || !ok {
		c.Values = change(c.Values)
		return
	}
	if list := []any{}; json.Unmarshal([]byte(text), &list) == nil {
		data, err := json.Marshal(change(list))
		require.NoError(t, err)
		c.Values = []any{string(data)}
		return
	}
	var list []any
	for part := range strings.SplitSeq(text, ",") {
		list = append(list, part)
	}
	parts := []string{}
	for _, v := range change(list) {
		parts = append(parts, fmt.Sprint(v))
	}
	c.Values = []any{strings.Join(parts, ",")}
}

// The members of a group of GrowthBook are tried one by one, like the values of a condition.
func TestMembersOfGroups(t *testing.T) {
	const many = 3000
	members := make([]string, many)
	for i := range members {
		members[i] = fmt.Sprintf("user-%d", i)
	}
	list, err := json.Marshal(members)
	require.NoError(t, err)
	typed := `{"type": "list", "attributeKey": "id", "values": ` + string(list) + `}`
	tests := []struct {
		name, operator, group string
		edit                  bool
		values                int64
	}{
		{"in", "$inGroup", string(list), false, many},
		{"not in", "$notInGroup", string(list), false, many},
		{"with a type", "$inGroup", typed, false, many},
		{"a member removed", "$inGroup", string(list), true, many},
		{"a member removed, not in", "$notInGroup", typed, true, many},
		{"not a list", "$inGroup", `{"type": "condition", "condition": {"id": "a"}}`, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := []byte(fmt.Sprintf(`{"features": {"flag": {"defaultValue": 0, "rules": [
				{"condition": {"id": {%q: "g"}}, "force": 1}]}}, "savedGroups": {"g": %s}}`, tt.operator, tt.group))
			file := importedFile(t, "growthbook", raw)
			if tt.edit {
				c := file.Segments["g"].Rules[0].If
				c.Values = slices.Delete(c.Values, 1234, 1235)
			}
			report := run(t, "growthbook", prove.Options{Raw: raw, File: file, Random: 100, Seed: 1})
			assert.Equal(t, [2]int64{tt.values, tt.values}, [2]int64{report.Values, report.ValuesTried})
			assert.Equal(t, !tt.edit, report.Exact())
		})
	}
}
