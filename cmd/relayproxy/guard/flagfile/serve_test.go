package flagfile_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
	"github.com/thomaspoignant/go-feature-flag/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/internal/cache"
	"github.com/thomaspoignant/go-feature-flag/retriever/fileretriever"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
)

const users = 5000

// serve loads the file like an application and returns the users who get the variation of each flag.
func serve(t *testing.T, content []byte, format string) map[string][]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "flags")
	require.NoError(t, os.WriteFile(path, content, 0o600))
	client, err := ffclient.New(ffclient.Config{
		PollingInterval: time.Hour, FileFormat: format, Retriever: &fileretriever.Retriever{Path: path},
	})
	require.NoError(t, err)
	defer client.Close()
	flags, err := client.GetFlagsFromCache()
	require.NoError(t, err)
	out := map[string][]string{}
	for key := range flags {
		out[key] = make([]string, users)
		for i := range users {
			// beta makes the targeting rule of the files match
			user := ffcontext.NewEvaluationContextBuilder(fmt.Sprintf("user-%d", i)).AddCustom("beta", "true").Build()
			result, err := client.RawVariation(key, user, nil)
			require.NoError(t, err)
			require.False(t, result.Failed, "%+v", result)
			out[key][i] = result.VariationType
		}
	}
	return out
}

// checkRelease follows a release until its end, then rolls it back, and checks what the users get at each step.
func checkRelease(t *testing.T, content []byte, format, flagKey, rule, from, to string) {
	t.Helper()
	require.NoError(t, find(t, content, format, flagKey, rule).Err)
	original := serve(t, content, format)
	content, err := flagfile.Apply(content, format, flagKey, rule, state(engine.StatusWatching))
	require.NoError(t, err)

	released := make([]bool, users)
	for _, next := range []engine.State{
		ramping(0.5), ramping(5), ramping(33.3), ramping(95), state(engine.StatusCompleted), ramping(100),
		state(engine.StatusProbing), ramping(5), state(engine.StatusRolledBack),
	} {
		label := fmt.Sprintf("%s at %v%%", next.Status, next.Percentage)
		out, err := flagfile.Apply(content, format, flagKey, rule, next)
		require.NoError(t, err, "%s\n%s", label, content)
		again, err := flagfile.Apply(out, format, flagKey, rule, next)
		require.NoError(t, err, label)
		require.Equal(t, string(out), string(again), "%s: not stable", label)

		got := find(t, out, format, flagKey, rule)
		require.NoError(t, got.Err, "%s\n%s", label, out)
		assert.Equal(t, next, *got.Plan.State)
		assert.Equal(t, from, got.Plan.From)

		served := serve(t, out, format)
		require.Len(t, served[flagKey], users, "%s: the flag is not valid", label)
		released = checkServed(t, label, served[flagKey], released, next.Percentage, from, to)
		for key, want := range original {
			if key != flagKey {
				assert.Equal(t, want, served[key], "%s: flag %s changed", label, key)
			}
		}
		content = out
	}
}

func checkServed(
	t *testing.T, label string, served []string, before []bool, percentage float64, from, to string) []bool {
	t.Helper()
	after, count, gained, lost := make([]bool, users), 0, 0, 0
	for i, variation := range served {
		after[i] = variation == to
		if !after[i] {
			require.Equal(t, from, variation, label)
		}
		switch {
		case after[i] && !before[i]:
			gained++
		case !after[i] && before[i]:
			lost++
		}
		if after[i] {
			count++
		}
	}
	assert.Zero(t, min(gained, lost), "%s: %d users gained the variation while %d lost it", label, gained, lost)
	if percentage == 0 || percentage == 100 {
		assert.InDelta(t, percentage/100*users, count, 0, label)
	}
	assert.InDelta(t, percentage, 100*float64(count)/users, 2, label)
	return after
}

// The new file must also be accepted by the validation of the relay proxy, for the rule and for all the others.
func TestApply_ValidFlags(t *testing.T) {
	for name, tt := range layouts {
		t.Run(name, func(t *testing.T) {
			before, err := cache.ConvertToFlagStruct([]byte(tt.content), tt.format)
			require.NoError(t, err)
			out, err := flagfile.Apply([]byte(tt.content), tt.format, "f", tt.rule, ramping(5))
			require.NoError(t, err)
			flags, err := cache.ConvertToFlagStruct(out, tt.format)
			require.NoError(t, err)
			loaded := cache.NewInMemoryCache(&fflog.FFLogger{})
			loaded.Init(flags)
			assert.Len(t, loaded.Flags, len(before))
		})
	}
}
