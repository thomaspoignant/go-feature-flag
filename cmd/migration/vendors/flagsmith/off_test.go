package flagsmith_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
)

// TestDisable checks the answers that reference/all does not see: the API, OpenFeature, and the segments that read a
// disabled flag.
func TestDisable(t *testing.T) {
	file, _, err := flagsmith.Vendor{}.Import(document(`[{"type":"ALL","rules":[],"conditions":[]}]`)) // for everybody
	require.NoError(t, err)
	file.Flags["other"] = &flagfile.Flag{
		Variations: map[string]any{
			"no": map[string]any{"enabled": false, "value": "x"}, "yes": map[string]any{"enabled": true, "value": "x"},
		},
		DefaultRule: &flagfile.Rule{Variation: flagfile.Ptr("no")},
		Targeting: []flagfile.Rule{{
			If: &flagfile.Condition{Op: "segment", Values: []any{"8"}}, Variation: flagfile.Ptr("yes"),
		}},
	}
	file.Segments["8"] = &flagfile.Segment{Name: "reads checkout", Rules: []flagfile.SegmentRule{{
		If: &flagfile.Condition{Op: "EQUAL", Attribute: "$.flags.checkout.enabled", Values: []any{"true"}},
	}}}
	enabled := func(e *engine.Engine, flag, user string) any {
		return e.Evaluate(flag, map[string]any{"identifier": user}).Value.(map[string]any)["enabled"]
	}
	for _, disable := range []bool{false, true} {
		file.Flags["checkout"].Disable = disable
		e, err := engine.New(file, flagsmith.Vendor{}.Dialect())
		require.NoError(t, err)
		payload, err := flagsmith.Vendor{}.Render(file)
		require.NoError(t, err)
		url, _ := service(t, payload)
		for _, user := range []string{"u", "boss"} { // boss has an override
			assert.Equal(t, !disable, enabled(e, "checkout", user))
			assert.Equal(t, !disable, enabled(e, "other", user), "a segment reads the disabled flag")
			code, body := call(t, "GET", url+"/api/v1/identities/?identifier="+user, clientKey, "")
			assert.Equal(t, 200, code)
			if disable {
				assert.NotContains(t, body, `"enabled":true`)
			}
		}
		if disable {
			value, _ := flagsmith.Vendor{}.ToOpenFeature(e.Evaluate("checkout", map[string]any{"identifier": "u"}))
			assert.Equal(t, false, value, "OpenFeature must not serve the value of a disabled flag")
		}
	}

	file.Flags["checkout"].OffVariation = flagfile.Ptr("missing")
	_, err = flagsmith.Vendor{}.Render(file)
	assert.ErrorContains(t, err, "offVariation")
}
