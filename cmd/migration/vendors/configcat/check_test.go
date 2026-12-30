package configcat

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

func TestCheck(t *testing.T) {
	flag := func(extra map[string]any, rules ...flagfile.Rule) *flagfile.File {
		if extra == nil {
			extra = map[string]any{}
		}
		if extra[extraType] == nil {
			extra[extraType] = typeInt
		}
		return &flagfile.File{Flags: map[string]*flagfile.Flag{"f": {
			Variations: map[string]any{"1": 1.0}, DefaultRule: &flagfile.Rule{Variation: flagfile.Ptr("1")},
			Extra: extra, Targeting: rules,
		}}}
	}
	when := func(c flagfile.Condition) flagfile.Rule { return flagfile.Rule{If: &c, Variation: flagfile.Ptr("1")} }
	leaf := flagfile.Condition{Op: "equals", Attribute: "Email", Values: []any{"a"}}
	itself := func(extra map[string]any) flagfile.Rule {
		return when(flagfile.Condition{Op: opFlagEquals, Attribute: "f", Values: []any{1.0}, Extra: extra})
	}
	tests := []struct {
		name string
		file *flagfile.File
		want string // empty when the file is valid
	}{
		{"valid", flag(map[string]any{extraValueTypes: map[string]any{"1": typeInt}}, when(leaf)), ""},
		{"unknown type of number", flag(map[string]any{extraValueTypes: map[string]any{"1": "whole"}}), "unknown type"},
		{"types that are not an object", flag(map[string]any{extraValueTypes: "int"}), "an object"},
		{"identifiers that are not texts", flag(map[string]any{extraVariationIDs: map[string]any{"1": 1.0}}), "texts"},
		{"condition of unknown type", flag(nil, itself(map[string]any{extraType: "text"})), "unknown type"},
		{"text instead of a boolean", flag(nil, itself(map[string]any{extraNoValue: "true"})), "true or false"},
		{"two forms", flag(nil, when(flagfile.Condition{Op: "equals", All: []flagfile.Condition{leaf}})), "not both"},
		{"no operator", flag(nil, when(flagfile.Condition{Attribute: "Email"})), `needs "op"`},
		{"context kind", flag(nil, when(flagfile.Condition{All: []flagfile.Condition{{Op: "equals", Kind: "user"}}})),
			"contextKind"},
		{"cycle after a rule for everybody", flag(nil, when(flagfile.Condition{}), itself(nil)), "circular"},
		{"cycle after another rule", flag(nil, when(leaf), itself(nil)), ""},
		{"salt that is not a text", &flagfile.File{Extra: map[string]any{extraSalt: 5.0}}, "a text"},
		{"envelope", &flagfile.File{Extra: map[string]any{extraEnvelope: []any{1.0}}}, "list of names"},
		{"other fields", &flagfile.File{Extra: map[string]any{extraOthers: "x"}}, "an object"},
		{"null flag", &flagfile.File{Flags: map[string]*flagfile.Flag{"f": nil}}, "empty"},
		{"null segment", &flagfile.File{Segments: map[string]*flagfile.Segment{"s": nil}}, "empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := engine.New(tt.file, dialect{})
			_, renderErr := Vendor{}.Render(tt.file)
			if tt.want == "" {
				require.NoError(t, err)
				require.NoError(t, renderErr)
				return
			}
			require.ErrorContains(t, err, tt.want)
			require.ErrorContains(t, renderErr, tt.want)
		})
	}
}
