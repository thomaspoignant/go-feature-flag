package flag_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

func TestInternalFlag_ValueWithParents(t *testing.T) {
	parentEnabled := flag.InternalFlag{
		Variations: &map[string]*any{
			"enabled":  testconvert.Interface(true),
			"disabled": testconvert.Interface(false),
		},
		DefaultRule: &flag.Rule{
			VariationResult: testconvert.String("enabled"),
		},
	}
	parentDisabled := flag.InternalFlag{
		Variations: &map[string]*any{
			"enabled":  testconvert.Interface(true),
			"disabled": testconvert.Interface(false),
		},
		DefaultRule: &flag.Rule{
			VariationResult: testconvert.String("disabled"),
		},
	}
	child := flag.InternalFlag{
		Variations: &map[string]*any{
			"enabled":  testconvert.Interface(true),
			"disabled": testconvert.Interface(false),
		},
		DefaultRule: &flag.Rule{
			VariationResult: testconvert.String("enabled"),
		},
		DependsOn: &[]flag.FlagDependency{
			{Name: "parent", Variation: "enabled"},
		},
	}

	evalCtx := ffcontext.NewEvaluationContext("user-key")
	flagContext := flag.Context{DefaultSdkValue: false}

	type wrappedFlag struct{ flag.Flag }
	parentNotFound := flag.ResolutionDetails{
		Variant:   flag.VariationSDKDefault,
		Reason:    flag.ReasonDisabled,
		Cacheable: false,
		Metadata: map[string]any{
			"unmetDependsOnReason":   flag.DependencyReasonParentNotFound,
			"unmetDependsOnFlagName": "parent",
		},
	}

	tests := []struct {
		name        string
		parentFlags flag.ParentLookup
		want        any
		wantDetails flag.ResolutionDetails
	}{
		{
			name: "parent is in the expected variation",
			parentFlags: flag.Parents[*flag.InternalFlag]{
				"parent": &parentEnabled,
			},
			want: true,
			wantDetails: flag.ResolutionDetails{
				Variant:   "enabled",
				Reason:    flag.ReasonStatic,
				Cacheable: false,
			},
		},
		{
			name: "non-pointer parent is evaluated normally",
			parentFlags: flag.Parents[flag.Flag]{
				"parent": wrappedFlag{&parentEnabled},
			},
			want: true,
			wantDetails: flag.ResolutionDetails{
				Variant:   "enabled",
				Reason:    flag.ReasonStatic,
				Cacheable: false,
			},
		},
		{
			name: "parent is not in the expected variation",
			parentFlags: flag.Parents[flag.Flag]{
				"parent": &parentDisabled,
			},
			want: false,
			wantDetails: flag.ResolutionDetails{
				Variant:   flag.VariationSDKDefault,
				Reason:    flag.ReasonDisabled,
				Cacheable: false,
				Metadata: map[string]any{
					"unmetDependsOnReason":   flag.DependencyReasonVariationNotMet,
					"unmetDependsOnFlagName": "parent",
				},
			},
		},
		{
			name:        "missing parent is treated as unmet",
			parentFlags: flag.Parents[flag.Flag]{},
			want:        false,
			wantDetails: parentNotFound,
		},
		{
			name:        "missing value in a map of concrete non-pointer flags is treated as unmet",
			parentFlags: flag.Parents[wrappedFlag]{},
			want:        false,
			wantDetails: parentNotFound,
		},
		{
			name:        "nil parent map is treated as unmet",
			parentFlags: flag.Parents[*flag.InternalFlag](nil),
			want:        false,
			wantDetails: parentNotFound,
		},
		{
			name:        "nil parent lookup is treated as unmet",
			parentFlags: nil,
			want:        false,
			wantDetails: parentNotFound,
		},
		{
			name: "nil parent entry is treated as unmet",
			parentFlags: flag.Parents[flag.Flag]{
				"parent": nil,
			},
			want:        false,
			wantDetails: parentNotFound,
		},
		{
			name: "typed nil parent entry is treated as unmet",
			parentFlags: flag.Parents[flag.Flag]{
				"parent": (*flag.InternalFlag)(nil),
			},
			want:        false,
			wantDetails: parentNotFound,
		},
		{
			name: "typed nil custom parent is treated as unmet",
			parentFlags: flag.Parents[flag.Flag]{
				"parent": (*wrappedFlag)(nil),
			},
			want:        false,
			wantDetails: parentNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, details := child.ValueWithParents("child", evalCtx, flagContext, tt.parentFlags)
			assert.NotNil(t, details.EvaluationContextUsed)
			details.EvaluationContextUsed = nil
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantDetails, details)
		})
	}
}
