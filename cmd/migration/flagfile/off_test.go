package flagfile_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

func TestResolveOff(t *testing.T) {
	marked := map[string]any{flagfile.ExtraOffIsDefault: true}
	tests := []struct {
		name string
		flag flagfile.Flag
		off  string
		want any
		err  bool
	}{
		{
			"offVariation wins",
			flagfile.Flag{Variations: map[string]any{"a": true, "b": false}, OffVariation: flagfile.Ptr("a"), Extra: marked},
			"a", true, false,
		},
		{"boolean", flagfile.Flag{Variations: map[string]any{"a": true, "b": false}}, "b", false, false},
		{"boolean without false", flagfile.Flag{Variations: map[string]any{"a": true}}, "false", false, false},
		{"the name is used", flagfile.Flag{Variations: map[string]any{"false": true}}, "false (2)", false, false},
		{"text", flagfile.Flag{Variations: map[string]any{"a": "x"}}, "", nil, true},
		{"false among texts", flagfile.Flag{Variations: map[string]any{"a": "x", "b": false}}, "", nil, true},
		{"no variation", flagfile.Flag{}, "", nil, true},
		{"exported without off", flagfile.Flag{Variations: map[string]any{"a": "x"}, Extra: marked}, "", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.flag.Disable = true
			tt.flag.VariationOrder = []string{"a"}
			on := &flagfile.Flag{Variations: map[string]any{"a": "x"}}
			file := &flagfile.File{Flags: map[string]*flagfile.Flag{"f": &tt.flag, "on": on}}
			before, err := file.Marshal("yaml")
			require.NoError(t, err)
			got, err := file.ResolveOff((*flagfile.Flag).SetOff)
			after, marshalErr := file.Marshal("yaml")
			require.NoError(t, marshalErr)
			assert.Equal(t, string(before), string(after), "the file must not change")
			if tt.err {
				require.ErrorIs(t, err, flagfile.ErrNoOff)
				assert.ErrorContains(t, err, `flag "f"`)
				return
			}
			require.NoError(t, err)
			assert.Same(t, on, got.Flags["on"])
			if tt.off == "" {
				assert.Nil(t, got.Flags["f"].OffVariation)
				return
			}
			require.NotNil(t, got.Flags["f"].OffVariation)
			assert.Equal(t, tt.off, *got.Flags["f"].OffVariation)
			assert.Equal(t, tt.want, got.Flags["f"].Variations[tt.off])
		})
	}
	file := &flagfile.File{Flags: map[string]*flagfile.Flag{"f": {}, "empty": nil}}
	got, err := file.ResolveOff((*flagfile.Flag).SetOff)
	require.NoError(t, err)
	assert.Same(t, file, got, "nothing is disabled")
}
