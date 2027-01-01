package prove

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

func TestPlainNumber(t *testing.T) {
	tests := []struct {
		a, b string
		same bool
	}{
		{"1", "1.0", true}, {"100", "1e2", true}, {"1.50", "15E-1", true}, {"-0", "0.0", true}, {"0e5", "0", true},
		{"0.001", "1e-3", true}, {"30000000000000000000", "3e19", true}, {"-1", "1", false}, {"10", "1", false},
		{"9007199254740993", "9007199254740992", false}, {"1e99999999999999999999", "1", false},
	}
	for _, tt := range tests {
		t.Run(tt.a+" "+tt.b, func(t *testing.T) {
			assert.Equal(t, tt.same, plainNumber(tt.a) == plainNumber(tt.b))
		})
	}
}

// A change is found in everything that a flag needs, in any of the two files, and nowhere else.
func TestChanged(t *testing.T) {
	project := func() *flagfile.File {
		in := func(op, attribute string, values ...any) *flagfile.Condition {
			return &flagfile.Condition{Op: op, Attribute: attribute, Values: values}
		}
		on := func(rules ...flagfile.Rule) *flagfile.Flag {
			return &flagfile.Flag{Variations: map[string]any{"on": true}, Targeting: rules}
		}
		file := &flagfile.File{FormatVersion: 1, Source: flagfile.Source{Vendor: "statsig"}, Flags: map[string]*flagfile.Flag{
			"flag": on(flagfile.Rule{If: &flagfile.Condition{All: []flagfile.Condition{
				*in("pass_gate", "", "a"), {Not: in("segment", "", "s")},
			}}}),
			"gate:a": on(flagfile.Rule{Flag: "b"}), "b": on(), "c": on(), "other": on(),
		}, Segments: map[string]*flagfile.Segment{
			"s": {Rules: []flagfile.SegmentRule{{If: in("segment", "", "t")}}}, "t": {}, "u": {},
		}}
		file.Flags["b"].Requires = []flagfile.Requirement{{Flag: "c"}, {Flag: "flag"}}
		return file
	}
	tests := []struct {
		name   string
		change func(f *flagfile.File)
		want   []string
		other  string // what the flag does not need
	}{
		{"nothing", func(*flagfile.File) {}, nil, ""},
		{"another flag", func(f *flagfile.File) { f.Flags["other"].Disable = true }, nil, `the flag "other"`},
		{"another segment", func(f *flagfile.File) { f.Segments["u"].Name = "x" }, nil, `the segment "u"`},
		{"the date and the name of the import", func(f *flagfile.File) { f.Source.Environment, f.Source.Project = "x", "y" }, nil, ""},
		{"itself", func(f *flagfile.File) { f.Flags["flag"].Disable = true }, []string{`the flag "flag"`}, ""},
		{"far away", func(f *flagfile.File) { f.Flags["c"].Disable = true }, []string{`the flag "c"`}, ""},
		{"a segment in a segment", func(f *flagfile.File) { f.Segments["t"].Name = "x" }, []string{`the segment "t"`}, ""},
		{"a segment that is missing", func(f *flagfile.File) { delete(f.Segments, "t") }, []string{`the segment "t"`}, ""},
		{"a flag that is missing", func(f *flagfile.File) { delete(f.Flags, "gate:a") }, []string{`the flag "gate:a"`}, ""},
		{"settings", func(f *flagfile.File) { f.Extra = map[string]any{"app_id": "x"} }, []string{"the settings of the environment"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := project()
			tt.change(file)
			for _, strict := range []bool{true, false} {
				d, err := newDefinitions(nil, project(), file, strict)
				require.NoError(t, err)
				parts := func(changes []Change) (out []string) {
					for _, c := range changes {
						assert.NotEmpty(t, c.What)
						out = append(out, c.Part)
					}
					return out
				}
				needed := parts(d.changed("flag", func(string) bool { return false }))
				assert.ElementsMatch(t, tt.want, needed)
				if tt.other != "" {
					needed = append(needed, tt.other)
				}
				assert.ElementsMatch(t, needed, parts(d.all()))
			}
		})
	}
}

// The report says what changed in a few words, also in a long list.
func TestDifferences(t *testing.T) {
	long := make([]any, 60_000)
	for i := range long {
		long[i] = fmt.Sprintf("user-%d", i)
	}
	edited := func(edit func(list []any) []any) map[string]any {
		return map[string]any{"if": map[string]any{"values": edit(slices.Clone(long))}}
	}
	same := func(list []any) []any { return list }
	tests := []struct {
		name string
		a, b any
		want []string
	}{
		{"nothing", edited(same), edited(same), nil},
		{"removed", edited(same), edited(func(l []any) []any { return slices.Delete(l, 7, 8) }),
			[]string{`if.values: "user-7" removed`}},
		{"added", edited(same), edited(func(l []any) []any { return append(l, "x") }), []string{`if.values: "x" added`}},
		{"replaced", edited(same), edited(func(l []any) []any { l[9] = "x"; return l }),
			[]string{`if.values: "user-9" removed`, `if.values: "x" added`}},
		{"twice", []any{"a"}, []any{"a", "a"}, []string{`"a" added`}},
		{"order", []any{"a", "b"}, []any{"b", "a"}, []string{"the same values in another order"}},
		{"many", []any{"a", "b", "c", "d"}, []any{}, []string{`4 values removed, like "a", "b", "c"`}},
		{"number", map[string]any{"weight": 500.0}, map[string]any{"weight": 0.25}, []string{"weight: 0.25 instead of 500"}},
		{"field", map[string]any{"a": 1}, map[string]any{"b": true}, []string{"a: removed, it was 1", "b: added, true"}},
		{"missing", map[string]any{}, nil, []string{"it is missing"}},
		{"new", nil, map[string]any{}, []string{"it is not in the original"}},
		{"elements", []any{map[string]any{}}, []any{}, []string{"0 elements instead of 1"}},
		{"in an element", []any{map[string]any{"a": 1}}, []any{map[string]any{"a": 2}}, []string{"[1].a: 2 instead of 1"}},
		{"more", map[string]any{}, map[string]any{"a": 1, "b": 1, "c": 1, "d": 1, "e": 1, "f": 1, "g": 1},
			[]string{"a: added, 1", "b: added, 1", "c: added, 1", "d: added, 1", "e: added, 1", "and 2 more"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := written(tt.a)
			require.NoError(t, err)
			b, err := written(tt.b)
			require.NoError(t, err)
			assert.Equal(t, tt.want, differences(a, b))
		})
	}
}
