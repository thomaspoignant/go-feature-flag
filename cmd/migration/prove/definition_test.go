package prove

import (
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
	}{
		{"nothing", func(*flagfile.File) {}, nil},
		{"another flag", func(f *flagfile.File) { f.Flags["other"].Disable = true }, nil},
		{"another segment", func(f *flagfile.File) { f.Segments["u"].Name = "x" }, nil},
		{"the date and the name of the import", func(f *flagfile.File) { f.Source.Environment, f.Source.Project = "x", "y" }, nil},
		{"itself", func(f *flagfile.File) { f.Flags["flag"].Disable = true }, []string{`the flag "flag"`}},
		{"far away", func(f *flagfile.File) { f.Flags["c"].Disable = true }, []string{`the flag "c"`}},
		{"a segment in a segment", func(f *flagfile.File) { f.Segments["t"].Name = "x" }, []string{`the segment "t"`}},
		{"a segment that is missing", func(f *flagfile.File) { delete(f.Segments, "t") }, []string{`the segment "t"`}},
		{"a flag that is missing", func(f *flagfile.File) { delete(f.Flags, "gate:a") }, []string{`the flag "gate:a"`}},
		{"settings", func(f *flagfile.File) { f.Extra = map[string]any{"app_id": "x"} }, []string{"the settings of the environment"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := project()
			tt.change(file)
			for _, strict := range []bool{true, false} {
				d, err := newDefinitions(nil, project(), file, strict)
				require.NoError(t, err)
				assert.ElementsMatch(t, tt.want, d.changed("flag", nil))
			}
		})
	}
}
