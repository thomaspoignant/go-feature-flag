package flagfile_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
)

// A field added to the state must be written in the flag file, else it is lost at the next restart.
func TestApply_WritesEveryFieldOfTheState(t *testing.T) {
	probing := state(engine.StatusProbing)
	probing.Resume = 12.5
	wrong := probing
	wrong.Resume = math.NaN()
	tests := []struct {
		name  string
		state engine.State
		unset string // the field that this status does not have
	}{
		{"ramping", ramping(10), "Resume"},
		{"probing", probing, "Percentage"},
	}
	apply := func(t *testing.T, s engine.State) engine.State {
		content, err := flagfile.Apply([]byte(`checkout:
  variations: {old: false, new: true}
  defaultRule: {variation: old, guardedRollout: {to: new, metrics: `+metrics+`}}
`), "yaml", "checkout", "", s)
		require.NoError(t, err)
		found, err := flagfile.Find(content, "yaml")
		require.NoError(t, err)
		require.Len(t, found, 1)
		require.NoError(t, found[0].Err)
		return *found[0].Plan.State
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i := range reflect.TypeOf(tt.state).NumField() {
				field := reflect.TypeOf(tt.state).Field(i).Name
				require.Equal(t, field == tt.unset, reflect.ValueOf(tt.state).Field(i).IsZero(), "the value of %s in this test", field)
			}
			assert.Equal(t, tt.state, apply(t, tt.state))
		})
	}
	assert.Zero(t, apply(t, wrong).Resume)
}
