package cli_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Flagsmith segments can read the name of the environment: a label of --key, or the name of a file, must not replace it.
func TestImportKeepsTheNameOfTheEnvironment(t *testing.T) {
	// Every condition reads the name of the environment.
	doc := `{"id": 1, "name": "Live (EU)", "api_key": "k", "updated_at": "2026-01-01T00:00:00+00:00",
		"identity_overrides": [], "project": {"id": 1, "name": "Shop", "hide_disabled_flags": false,
		"organisation": {"id": 1, "name": "Acme", "feature_analytics": false, "stop_serving_flags": false,
		"persist_trait_data": true}, "segments": [{"id": 1, "name": "live", "rules": [{"type": "ALL", "rules": [],
		"conditions": [{"operator": "EQUAL", "property_": "$.environment.name", "value": "Live (EU)"}]}],
		"feature_states": [{"feature": {"id": 1, "name": "f", "type": "STANDARD"}, "enabled": true,
		"django_id": 2, "featurestate_uuid": "a", "feature_state_value": "in", "multivariate_feature_state_values": []}]}]},
		"feature_states": [{"feature": {"id": 1, "name": "f", "type": "STANDARD"}, "enabled": false, "django_id": 1,
		"featurestate_uuid": "b", "feature_state_value": "out", "multivariate_feature_state_values": []}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(doc))
	}))
	defer server.Close()
	dir := t.TempDir()
	input := filepath.Join(dir, "download.json")
	require.NoError(t, os.WriteFile(input, []byte(doc), 0o600))

	tests := []struct {
		name string
		args []string
		file string
	}{
		{"label of a key", []string{"--url", server.URL + "/api/v1/", "--key", "production=ser.x"}, "production"},
		{"name of a file", []string{"--input", input}, "download"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := t.TempDir()
			text, err := run(t, append([]string{"import", "flagsmith", "--out", out}, tt.args...)...)
			require.NoError(t, err, text)
			path := filepath.Join(out, tt.file)
			content, err := os.ReadFile(path + ".yaml") //nolint:gosec // written by the test
			require.NoError(t, err)
			file, err := flagfile.Parse(content)
			require.NoError(t, err)
			assert.Equal(t, "Live (EU)", file.Source.Environment)
			text, err = run(t, "prove", "--original", path+".original.json", "--file", path+".yaml", "--random", "300")
			assert.NoError(t, err, text)
		})
	}
}
