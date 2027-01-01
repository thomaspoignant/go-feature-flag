package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/cli"
)

type object = map[string]any

// diamond writes flags that each need the next two.
func diamond(t *testing.T, vendor string, count int) string {
	t.Helper()
	flags := object{}
	for i := range count {
		key, needs := fmt.Sprintf("flag-%d", i), []object{}
		for j := i + 1; j < count && j <= i+2; j++ {
			need := fmt.Sprintf("flag-%d", j)
			if vendor == "configcat" {
				needs = append(needs, object{"p": object{"f": need, "c": 0, "v": object{"b": true}}})
			} else {
				needs = append(needs, object{"key": need, "variation": 1})
			}
		}
		if vendor == "configcat" {
			flags[key] = object{"t": 0, "i": "off", "v": object{"b": false},
				"r": []object{{"c": needs, "s": object{"i": "on", "v": object{"b": true}}}}}
		} else {
			flags[key] = object{"key": key, "version": 1, "on": true, "salt": "s", "offVariation": 0, "rules": []object{},
				"variations": []bool{false, true}, "prerequisites": needs, "fallthrough": object{"variation": 1}}
		}
	}
	document := object{"segments": object{}, "flags": flags}
	if vendor == "configcat" {
		document = object{"p": object{"u": "https://example.com", "r": 0, "s": "salt"}, "f": flags}
	}
	data, err := json.Marshal(document)
	require.NoError(t, err)
	return string(data)
}

// The exit code never says more than what was compared.
func TestExitCodes(t *testing.T) {
	growthBook := func(list int) string {
		emails := make([]string, list)
		for i := range emails {
			emails[i] = fmt.Sprintf(`"user-%d@example.com"`, i)
		}
		return `{"features": {"flag": {"defaultValue": 0, "rules": [{"id": "r", "force": 1, "condition": {"email": {"$in": [` +
			strings.Join(emails, ",") + `]}}}]}}}`
	}
	const exercised, left = "was exercised", "These values of the conditions were not tried, so they are not proven:\n  flag: "
	tests := []struct {
		name, vendor, document string
		aim                    string
		from, to               string // an edit of the flag file
		check, prove           int
		contains, not          string // in the output of prove
	}{
		{name: "the same", vendor: "growthbook", document: growthBook(3), contains: exercised, not: left},
		{name: "a wrong value", vendor: "growthbook", document: growthBook(3), from: "user-1@", to: "user-9@", prove: 1,
			contains: "Differences:"},
		{name: "values not tried", vendor: "growthbook", document: growthBook(3), aim: "0", contains: left, not: exercised},
		{name: "flags not compared", vendor: "launchdarkly", document: diamond(t, "launchdarkly", 60), check: 2, prove: 2,
			contains: "With fewer users (--random)", not: exercised},
		{name: "a document that the SDK cannot load", vendor: "configcat", document: diamond(t, "configcat", 60), check: 2,
			prove: 2, not: exercised},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			raw := filepath.Join(dir, "raw.json")
			require.NoError(t, os.WriteFile(raw, []byte(tt.document), 0o600))
			_, err := run(t, "import", tt.vendor, "--input", raw, "--out", dir)
			require.NoError(t, err)
			files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
			require.NoError(t, err)
			require.Len(t, files, 1)
			file := files[0]
			if tt.from != "" {
				data, err := os.ReadFile(file)
				require.NoError(t, err)
				require.Contains(t, string(data), tt.from)
				require.NoError(t, os.WriteFile(file, []byte(strings.Replace(string(data), tt.from, tt.to, 1)), 0o600))
			}
			out, err := run(t, "check", file)
			assert.Equal(t, tt.check, cli.ExitCode(err), "%s %v", out, err)
			if tt.check == 2 {
				assert.Contains(t, out, "valid")
				require.ErrorContains(t, err, "no difference found, some flags could not be compared")
			}
			aim := tt.aim
			if aim == "" {
				aim = "1"
			}
			original := strings.TrimSuffix(file, ".yaml") + ".original.json"
			out, err = run(t, "prove", "--original", original, "--file", file, "--random", "300", "--aim", aim)
			assert.Equal(t, tt.prove, cli.ExitCode(err), "%s %v", out, err)
			assert.Contains(t, out, tt.contains)
			if tt.not != "" {
				assert.NotContains(t, out, tt.not)
			}
		})
	}
	assert.Equal(t, 1, cli.ExitCode(errors.New("anything else")))
}
