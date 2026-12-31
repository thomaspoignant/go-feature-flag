package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type schemaFile struct {
	Defs map[string]json.RawMessage `json:"$defs"`
}

// Test_generate_guardedRollout checks that the committed schema knows every field of the guarded rollouts. The rest of
// the schema is not compared, it is updated by the release workflow.
func Test_generate_guardedRollout(t *testing.T) {
	generated, err := generate()
	require.NoError(t, err)
	committed, err := os.ReadFile("../../.schema/flag-schema.json")
	require.NoError(t, err)
	var got, want schemaFile
	require.NoError(t, json.Unmarshal(generated, &got))
	require.NoError(t, json.Unmarshal(committed, &want))

	for _, name := range []string{"GuardedRollout", "GuardedMetric", "GuardedTraces", "GuardedState"} {
		require.Contains(t, got.Defs, name)
		assert.JSONEq(t, string(got.Defs[name]), string(want.Defs[name]),
			"run: go run ./cmd/jsonschema-generator --schema-location=.schema/flag-schema.json")
	}
	for name := range got.Defs {
		if strings.HasPrefix(name, "Guarded") {
			assert.Contains(t, want.Defs, name)
		}
	}
	for _, s := range []schemaFile{got, want} {
		var rule struct {
			Properties map[string]struct {
				Ref string `json:"$ref"`
			} `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(s.Defs["Rule"], &rule))
		assert.Equal(t, "#/$defs/GuardedRollout", rule.Properties["guardedRollout"].Ref)
	}
}
