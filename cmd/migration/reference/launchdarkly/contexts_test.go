package launchdarkly_test

import (
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
)

func TestMix(t *testing.T) {
	type object = map[string]any
	tests := []struct {
		name       string
		a, b, want object
	}{
		{"two kinds", object{"kind": "user", "key": "a"}, object{"kind": "org", "key": "b"},
			object{"kind": "multi", "user": object{"key": "a"}, "org": object{"key": "b"}}},
		{"the second one wins", object{"kind": "user", "key": "a", "plan": "pro"}, object{"kind": "user", "key": "b"},
			object{"kind": "multi", "user": object{"key": "b", "plan": "pro"}}},
		{"an old user", object{"key": "a", "custom": object{"plan": "pro"}},
			object{"kind": "multi", "org": object{"key": "b"}, "extra": 3.0},
			object{"kind": "multi", "user": object{"key": "a", "plan": "pro"}, "org": object{"key": "b"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, reference.Reference{}.Mix(tt.a, tt.b))
		})
	}
}

// A seed always gives the same users, even with several kinds.
func TestContextsAreReproducible(t *testing.T) {
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(1, 1)), 10)
	next, err := reference.Reference{}.Contexts(raw)
	require.NoError(t, err)
	for seed := range uint64(300) {
		want := next(rand.New(rand.NewPCG(seed, 1)))
		require.Equal(t, want, next(rand.New(rand.NewPCG(seed, 1))))
	}
}
