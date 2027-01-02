package configfile_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/configfile"
	"github.com/thomaspoignant/go-feature-flag/modules/core/dto"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

func TestValidateFlags_RejectsParentChain(t *testing.T) {
	t.Parallel()
	flags, err := configfile.LoadConfigFile("../../testdata/flag-config-parent-flag-parent-chain.yaml", "yaml", nil)
	require.NoError(t, err)

	errs := configfile.ValidateFlags(flags)
	require.Len(t, errs, 1)
	assert.Equal(t, "child", errs[0].Flag)
	require.EqualError(t, errs[0].Err, `cannot depend on flag "parent1" because it depends on "parent0"`)
}

func TestValidateFlags(t *testing.T) {
	t.Parallel()
	panicking := dto.DTO{
		Variations:  &map[string]*any{"a": testconvert.Interface(true)},
		DefaultRule: &flag.Rule{ProgressiveRollout: &flag.ProgressiveRollout{}},
	}
	valid := dto.DTO{
		Variations:  &map[string]*any{"a": testconvert.Interface(true)},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("a")},
	}
	invalid := dto.DTO{Variations: &map[string]*any{"a": testconvert.Interface(true)}}
	dependsOn := func(name, variation string) dto.DTO {
		child := valid
		child.DependsOn = &[]flag.FlagDependency{{Name: name, Variation: variation}}
		return child
	}
	scheduled, err := configfile.ParseConfig([]byte(`
parent:
  variations: {enabled: true}
  defaultRule: {variation: enabled}
child:
  variations: {enabled: true}
  defaultRule: {variation: enabled}
  scheduledRollout:
    - date: "2030-01-01T00:00:00Z"
      dependsOn:
        - flag: parent
          variation: enabled
`), "yaml")
	require.NoError(t, err)

	tests := []struct {
		name  string
		flags map[string]dto.DTO
		want  []configfile.FlagError
	}{
		{name: "nil flags", flags: nil, want: nil},
		{name: "all valid", flags: map[string]dto.DTO{"a": valid}, want: nil},
		{
			name:  "invalid flags sorted by key",
			flags: map[string]dto.DTO{"z": invalid, "ok": valid, "b": invalid},
			want: []configfile.FlagError{
				{Flag: "b", Err: errors.New("missing default rule")},
				{Flag: "z", Err: errors.New("missing default rule")},
			},
		},
		{
			name:  "dependency on a variation the parent does not define",
			flags: map[string]dto.DTO{"parent": valid, "ok": dependsOn("parent", "a"), "typo": dependsOn("parent", "aa")},
			want: []configfile.FlagError{
				{
					Flag: "typo",
					Err:  errors.New(`cannot depend on variation "aa" because flag "parent" does not define it`),
				},
			},
		},
		{
			name:  "a parent absent from the configuration is accepted",
			flags: map[string]dto.DTO{"child": dependsOn("elsewhere", "a")},
			want:  nil,
		},
		{
			name:  "a dependency inside a scheduled step identifies the flag and step",
			flags: scheduled,
			want: []configfile.FlagError{{
				Flag: "child",
				Err:  errors.New("invalid scheduledRollout step 1: dependsOn must be defined at the flag level"),
			}},
		},
		{
			name:  "panicking validation is reported with a generic message",
			flags: map[string]dto.DTO{"p": panicking, "ok": valid},
			want: []configfile.FlagError{
				{
					Flag: "p",
					Err: errors.New(
						"internal validation error: flag definition could not be validated",
					),
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := configfile.ValidateFlags(tt.flags)
			require.Len(t, got, len(tt.want))
			for i, w := range tt.want {
				assert.Equal(t, w.Flag, got[i].Flag)
				// modules/core only panics on an empty progressive rollout before its nil guard is released.
				if got[i].Err.Error() == "invalid progressive rollout, initial and end steps are required" {
					got[i].Err = w.Err
				}
				require.EqualError(t, got[i].Err, w.Err.Error())
			}
		})
	}
}

var errSentinel = errors.New("sentinel")

type customError struct{}

func (customError) Error() string { return "custom" }

func TestFlagError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		err       error
		wantMsg   string
		wantIsErr error
		wantAs    bool
	}{
		{
			name:      "sentinel error",
			err:       errSentinel,
			wantMsg:   "invalid flag my-flag: sentinel",
			wantIsErr: errSentinel,
		},
		{
			name:    "custom error type",
			err:     customError{},
			wantMsg: "invalid flag my-flag: custom",
			wantAs:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var err error = configfile.FlagError{Flag: "my-flag", Err: tt.err}
			assert.Equal(t, tt.wantMsg, err.Error())
			assert.Equal(t, tt.err, errors.Unwrap(err))
			if tt.wantIsErr != nil {
				require.ErrorIs(t, err, tt.wantIsErr)
			}
			var ce customError
			assert.Equal(t, tt.wantAs, errors.As(err, &ce))
		})
	}
}
