package flagfile_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
)

// A field added to the state must be written in the flag file, else it is lost at the next restart.
func TestApply_WritesEveryFieldOfTheState(t *testing.T) {
	want := ramping(10)
	for i := range reflect.TypeOf(want).NumField() {
		field := reflect.TypeOf(want).Field(i).Name
		require.False(t, reflect.ValueOf(want).Field(i).IsZero(), "give a value to %s in this test", field)
	}
	content, err := flagfile.Apply([]byte(`checkout:
  variations: {old: false, new: true}
  defaultRule: {variation: old, guardedRollout: {to: new, metrics: `+metrics+`}}
`), "yaml", "checkout", "", want)
	require.NoError(t, err)
	found, err := flagfile.Find(content, "yaml")
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.NoError(t, found[0].Err)
	assert.Equal(t, want, *found[0].Plan.State)
}
