package prove

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

// rarely is a reference that can compare one of its flags for few users only.
type rarely struct{ compared string }

func (rarely) Vendor() string                                          { return "launchdarkly" }
func (rarely) Version() string                                         { return "test" }
func (r rarely) New([]byte) (Evaluator, error)                         { return r, nil }
func (rarely) Close()                                                  {}
func (rarely) RandomEnvironment(*rand.Rand, int) []byte                { return nil }
func (rarely) Evaluate(string, map[string]any) Outcome                 { return Outcome{} }
func (rarely) Normalize(*flagfile.File, string, engine.Answer) Outcome { return Outcome{} }

func (rarely) Contexts([]byte) (func(r *rand.Rand) map[string]any, error) {
	return func(r *rand.Rand) map[string]any {
		return map[string]any{"kind": "user", "key": fmt.Sprintf("user-%d", r.IntN(500))}
	}, nil
}

func (r rarely) Skip(flag string, user map[string]any) (string, bool) {
	if flag == "f000" && user["key"] != r.compared {
		return "another reason", false
	}
	return "", false
}

// A project that takes long is compared for fewer users. A flag is then not said to be compared for nobody because of
// that only.
func TestFewerUsers(t *testing.T) {
	flag := func(i int, more string) string {
		return fmt.Sprintf(`"f%03d": {"key": "f%03d", "version": 1, "on": true, "salt": "s", "offVariation": 0,
			"variations": [false, true], "fallthrough": {"variation": 1}, "rules": []%s}`, i, i, more)
	}
	project := func(size int) []byte {
		flags := []string{flag(0, "")}
		for i := 1; i < size; i++ {
			flags = append(flags, flag(i, fmt.Sprintf(`, "prerequisites": [{"key": "f%03d", "variation": 1}]`, i-1)))
		}
		return []byte(`{"segments": {}, "flags": {` + strings.Join(flags, ",") + `}}`)
	}
	const asked = 3000
	tests := []struct {
		name       string
		size       int
		compared   string
		fewer      bool
		incomplete []string
	}{
		{"small", 3, "user-100", false, nil},
		{"small, never compared", 3, "nobody", false, []string{"f000"}},
		{"long chain", 300, "user-100", true, nil},
		{"long chain, never compared", 300, "nobody", true, []string{"f000"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := project(tt.size)
			file, _, err := launchdarkly.Vendor{}.Import(raw)
			require.NoError(t, err)
			report, err := Run(launchdarkly.Vendor{}, rarely{tt.compared}, Options{
				Raw: raw, File: file, Random: asked, Seed: 1, OnlyDifferences: true, Rendered: true,
			})
			require.NoError(t, err)
			assert.Equal(t, tt.fewer, report.Fewer)
			assert.Equal(t, tt.incomplete, report.Incomplete)
			assert.Less(t, report.Flags["f002"].Compared, int64(2*asked+1))
			if tt.fewer {
				assert.Less(t, report.Flags["f002"].Compared, int64(500))
			}
		})
	}
}
