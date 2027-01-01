package unleash_test

import (
	"encoding/json"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

// Two flags that Simplify writes in the same way give the same answers. The edits change any field of the file.
func TestSimplify(t *testing.T) {
	const documents, edits, users = 150, 12, 60
	simple := 0
	for seed := range uint64(documents) {
		r := rand.New(rand.NewPCG(seed, 11))
		raw := reference.Reference{}.RandomEnvironment(r, 5)
		contexts, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		official, err := reference.Reference{}.New(raw)
		require.NoError(t, err)
		skipper, _ := official.(prove.Skipper)
		file, _, err := unleash.Vendor{}.Import(raw)
		require.NoError(t, err)
		before, err := engine.New(file, unleash.Vendor{}.Dialect())
		require.NoError(t, err)
		text := func(v any) string {
			data, err := json.Marshal(v)
			require.NoError(t, err)
			return string(data)
		}
		was := text(file)
		for range edits {
			edited, err := reread(t, file, "json")
			require.NoError(t, err)
			e := &editor{r: r}
			what := e.edit(edited)
			after, err := engine.New(edited, unleash.Vendor{}.Dialect())
			if err != nil || text(edited) == was {
				continue
			}
			a, b := unleash.Vendor{}.Simplify(file), unleash.Vendor{}.Simplify(edited)
			if text(a.Flags) != text(b.Flags) || text(a.Segments) != text(b.Segments) {
				continue
			}
			simple++
			for range users {
				user := contexts(r)
				for key := range file.Flags {
					if why, same := skipper.Skip(key, user); why != "" && !same {
						continue
					}
					want := reference.Reference{}.Normalize(file, key, before.Evaluate(key, user))
					got := reference.Reference{}.Normalize(edited, key, after.Evaluate(key, user))
					if !assert.Equal(t, want.Value, got.Value, "seed %d, %s, %s", seed, what, key) {
						t.Logf("was %s\nis  %s", text(file.Flags[key]), text(edited.Flags[key]))
						return
					}
				}
			}
		}
		assert.Equal(t, was, text(file), "the file changed")
		official.Close()
	}
	t.Logf("%d edits without effect", simple)
	assert.Greater(t, simple, 100)
}
