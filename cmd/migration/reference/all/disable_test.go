package all_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// TestDisable checks that "disable: true" is a kill switch, the same for every vendor: the flag serves offVariation
// when it is set, otherwise false for a boolean flag, otherwise the file is refused. Our engine and the evaluator of the
// vendor reading our document must agree, for this flag and for the ones that depend on it.
func TestDisable(t *testing.T) {
	for _, name := range vendors.Names() {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "examples", name, "production.original.json"))
			require.NoError(t, err)
			vendor, err := vendors.Get(name)
			require.NoError(t, err)
			file, _, err := vendor.Import(raw)
			require.NoError(t, err)
			for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
				t.Run(key, func(t *testing.T) {
					s := &disabled{vendor: vendor, raw: raw, key: key}
					s.check(t, "as imported", func(*flagfile.Flag) {})
					s.check(t, "without offVariation", func(f *flagfile.Flag) {
						f.OffVariation = nil
						delete(f.Extra, flagfile.ExtraOffIsDefault)
					})
					for _, v := range slices.Sorted(maps.Keys(file.Flags[key].Variations)) {
						s.check(t, "offVariation "+v, func(f *flagfile.Flag) { f.OffVariation = &v })
					}
				})
			}
		})
	}
}

type disabled struct {
	vendor vendors.Vendor
	raw    []byte
	key    string
}

func (s *disabled) check(t *testing.T, name string, edit func(f *flagfile.Flag)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		file, _, err := s.vendor.Import(s.raw)
		require.NoError(t, err)
		file.Flags[s.key].Disable = true
		edit(file.Flags[s.key])
		data, err := file.Marshal("yaml")
		require.NoError(t, err)
		file, err = flagfile.Parse(data)
		require.NoError(t, err)

		want, served := off(s.vendor.Name(), file.Flags[s.key])
		en, err := vendors.NewEngine(file)
		payload, renderErr := s.vendor.Render(file)
		if !served {
			require.ErrorIs(t, err, flagfile.ErrNoOff)
			require.ErrorIs(t, renderErr, flagfile.ErrNoOff)
			return
		}
		require.NoError(t, err)
		require.NoError(t, renderErr)
		again, err := file.Marshal("yaml")
		require.NoError(t, err)
		require.Equal(t, string(data), string(again), "the file has changed")

		ref, err := prove.Get(s.vendor.Name())
		require.NoError(t, err)
		sdk, err := ref.New(payload)
		require.NoError(t, err)
		defer sdk.Close()
		next, err := ref.Contexts(s.raw)
		require.NoError(t, err)
		r := rand.New(rand.NewPCG(1, 2))
		skipper, _ := sdk.(prove.Skipper)
		checked := 0
		for range 300 {
			user := next(r)
			for key := range file.Flags {
				if skipper != nil {
					if why, _ := skipper.Skip(key, user); why != "" {
						continue // what the vendor draws at random
					}
				}
				answer := en.Evaluate(key, user)
				ours := ref.Normalize(file, key, answer)
				require.Equal(t, sdk.Evaluate(key, user), ours, "%s for %v", key, user)
				// LaunchDarkly evaluates nothing for a user without a key: the application gives its default value.
				if key == s.key && !strings.HasPrefix(answer.Error, "USER_NOT_SPECIFIED") {
					assertOff(t, want, ours.Value)
					checked++
				}
			}
		}
		require.Greater(t, checked, 200)
	})
}

// TestDisableRandom disables flags of random environments, and checks that our engine and the evaluator of the vendor
// reading our document agree on all the flags. MIGRATION_SEED and MIGRATION_ENVIRONMENTS choose other environments.
func TestDisableRandom(t *testing.T) {
	size := func(name string, byDefault int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return byDefault
	}
	first, count := size("MIGRATION_SEED", 0), size("MIGRATION_ENVIRONMENTS", 15)
	for _, name := range vendors.Names() {
		t.Run(name, func(t *testing.T) {
			vendor, err := vendors.Get(name)
			require.NoError(t, err)
			ref, err := prove.Get(name)
			require.NoError(t, err)
			answers := 0
			for seed := first; seed < first+count; seed++ {
				r := rand.New(rand.NewPCG(uint64(seed), 31))
				raw := ref.RandomEnvironment(r, 8)
				file, _, err := vendor.Import(raw)
				require.NoError(t, err)
				for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
					if f := file.Flags[key]; r.IntN(2) == 0 {
						disableAnyhow(r, name, f)
					}
				}
				en, err := vendors.NewEngine(file)
				require.NoError(t, err, "seed %d", seed)
				payload, err := vendor.Render(file)
				require.NoError(t, err, "seed %d", seed)
				sdk, err := ref.New(payload)
				require.NoError(t, err)
				next, err := ref.Contexts(raw)
				require.NoError(t, err)
				skipper, _ := sdk.(prove.Skipper)
				for range 60 {
					user := next(r)
					for key := range file.Flags {
						if skipper != nil {
							if why, _ := skipper.Skip(key, user); why != "" {
								continue
							}
						}
						want := sdk.Evaluate(key, user)
						want.Value = flagfile.Rounded(want.Value)
						got := ref.Normalize(file, key, en.Evaluate(key, user))
						got.Value = flagfile.Rounded(got.Value)
						require.Equal(t, want, got, "seed %d, %s (disabled: %t) for %v", seed, key, file.Flags[key].Disable, user)
						answers++
					}
				}
				sdk.Close()
			}
			t.Logf("%d identical answers", answers)
		})
	}
}

// disableAnyhow disables a flag, with its own offVariation, without any, or with a random one.
func disableAnyhow(r *rand.Rand, vendor string, f *flagfile.Flag) {
	f.Disable = true
	names := slices.Sorted(maps.Keys(f.Variations))
	switch r.IntN(3) {
	case 0:
		if len(names) > 0 {
			f.OffVariation = &names[r.IntN(len(names))]
		}
	case 1:
		f.OffVariation = nil
	}
	if _, served := off(vendor, f); !served {
		if len(names) == 0 { // a flag of LaunchDarkly can have no variation: nothing can be served
			f.Disable = false
			return
		}
		f.OffVariation = &names[r.IntN(len(names))]
	}
}

// off gives what the flag must serve, from the rule and not from our code. served is false when it must be refused.
func off(vendor string, f *flagfile.Flag) (want any, served bool) {
	if vendor == "flagsmith" {
		return map[string]any{"enabled": false}, true
	}
	if f.OffVariation != nil {
		return f.Variations[*f.OffVariation], true
	}
	if vendor == "unleash" {
		return map[string]any{"enabled": false}, true
	}
	if vendor == "flipt" && f.Extra[flagfile.ExtraOffIsDefault] == true {
		return nil, true
	}
	for _, v := range f.Variations {
		if _, ok := v.(bool); !ok {
			return nil, false
		}
	}
	return false, len(f.Variations) > 0
}

// assertOff compares the fields of the variation; the outcome of a reference can have more, or name them otherwise.
func assertOff(t *testing.T, want, got any) {
	t.Helper()
	wanted, isObject := want.(map[string]any)
	object, ok := got.(map[string]any)
	if variant, isVariant := object["variant"]; isVariant && !isObject { // Flipt
		if want == nil {
			want = ""
		}
		require.Equal(t, want, variant)
		return
	}
	if !isObject || !ok {
		require.Equal(t, want, got)
		return
	}
	if variant, isVariant := wanted["variant"].(map[string]any); isVariant { // Unleash
		require.Equal(t, variant["name"], object["variant"].(map[string]any)["name"])
	}
	for k, v := range wanted {
		if k != "variant" {
			require.Equal(t, fmt.Sprint(v), fmt.Sprint(object[k]), k)
		}
	}
	assert.NotNil(t, got)
}
