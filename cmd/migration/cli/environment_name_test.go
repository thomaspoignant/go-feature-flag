package cli_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// nameConditions are on the name of the environment. Each one decides a flag.
var nameConditions = []struct{ operator, value string }{ //nolint:gochecknoglobals
	{"EQUAL", ""},
	{"NOT_EQUAL", ""},
	{"EQUAL", "label"},
	{"NOT_EQUAL", "label"},
	{"EQUAL", "Production"},
	{"CONTAINS", "label"},
	{"NOT_CONTAINS", "label"},
	{"REGEX", "^$"},
	{"IN", "label,Production"},
	{"IS_SET", ""},
	{"IS_NOT_SET", ""},
}

// nameDocument builds an environment of Flagsmith. name is the JSON of the field, with its comma.
func nameDocument(t *testing.T, name string) []byte {
	t.Helper()
	type object = map[string]any
	states, segments := make([]any, 0, len(nameConditions)), make([]any, 0, len(nameConditions))
	for i, c := range nameConditions {
		state := func(value string) object {
			return object{
				"feature": object{"id": i + 1, "name": c.operator + " " + c.value, "type": "STANDARD"}, "enabled": true,
				"feature_state_value": value, "django_id": i + 1, "multivariate_feature_state_values": []any{},
			}
		}
		override := state("yes")
		override["feature_segment"] = object{"priority": 0}
		states = append(states, state("no"))
		segments = append(segments, object{
			"id": i + 1, "name": "s", "feature_states": []any{override}, "rules": []any{object{
				"type": "ALL", "rules": []any{}, "conditions": []any{object{
					"operator": c.operator, "property_": "$.environment.name", "value": c.value,
				}},
			}},
		})
	}
	rest, err := json.Marshal(object{
		"id": 1, "api_key": "k", "updated_at": "2024-01-01T00:00:00Z", "feature_states": states,
		"identity_overrides": []any{}, "project": object{
			"id": 1, "name": "p", "organisation": object{"id": 1, "name": "o"}, "segments": segments,
		},
	})
	require.NoError(t, err)
	return []byte("{" + name + string(rest[1:]))
}

// values gives the value of each flag for one user.
func values(t *testing.T, ask func(flag string) any) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, c := range nameConditions {
		flag := c.operator + " " + c.value
		value, ok := ask(flag).(map[string]any)
		require.True(t, ok, flag)
		out[flag], _ = value["value"].(string)
	}
	return out
}

func sdkValues(t *testing.T, document []byte) map[string]string {
	t.Helper()
	ref, err := prove.Get("flagsmith")
	require.NoError(t, err)
	e, err := ref.New(document)
	require.NoError(t, err)
	if c, ok := e.(interface{ Close() }); ok {
		defer c.Close()
	}
	return values(t, func(flag string) any {
		return e.Evaluate(flag, map[string]any{"identifier": "u", "traits": map[string]any{}}).Value
	})
}

// served gives the document sent to the SDKs, and the value of each flag in remote evaluation.
func served(t *testing.T, file string) ([]byte, map[string]string) {
	t.Helper()
	const key = "ser.key"
	config := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(config, []byte("environments:\n  - {name: label, vendor: flagsmith, serverKeys: ["+key+
		"], file: "+file+"}\n"), 0o600))
	cfg, err := server.LoadConfig(config)
	require.NoError(t, err)
	s, err := server.New(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	_, err = s.Start(t.Context())
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	get := func(path string) []byte {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, http.NoBody)
		require.NoError(t, err)
		req.Header.Set("X-Environment-Key", key)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		data, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.StatusCode, string(data))
		return data
	}
	var answer struct {
		Flags []struct {
			Value   string `json:"feature_state_value"`
			Feature struct {
				Name string `json:"name"`
			} `json:"feature"`
		} `json:"flags"`
	}
	require.NoError(t, json.Unmarshal(get("/api/v1/identities/?identifier=u"), &answer))
	remote := map[string]string{}
	for _, f := range answer.Flags {
		remote[f.Feature.Name] = f.Value
	}
	return get("/api/v1/environment-document/"), remote
}

// TestEnvironmentName checks that the conditions on the name of a Flagsmith environment read the one of its document,
// even when it has none, and never the label given to the import.
func TestEnvironmentName(t *testing.T) {
	tests := []struct {
		name, field string
		source      string // source.environment
		warning     bool
		yes         []string // some of the flags whose condition is true
		no          []string
	}{
		{"named", `"name":"Production",`, "Production", false, []string{"EQUAL Production", "NOT_EQUAL label", "IS_SET "},
			[]string{"EQUAL ", "EQUAL label"}},
		{"empty", `"name":"",`, "label", false, []string{"EQUAL ", "NOT_EQUAL label", "IS_SET "},
			[]string{"EQUAL label", "CONTAINS label", "NOT_EQUAL "}},
		{"missing", "", "label", true, []string{"EQUAL ", "NOT_EQUAL label"},
			[]string{"EQUAL label", "CONTAINS label", "NOT_EQUAL "}},
		{"null", `"name":null,`, "label", true, []string{"EQUAL ", "NOT_EQUAL label"}, []string{"EQUAL label"}},
	}
	for _, tt := range tests {
		for _, from := range []string{"input", "key"} {
			t.Run(tt.name+" with --"+from, func(t *testing.T) {
				document, dir := nameDocument(t, tt.field), t.TempDir()
				args := []string{"import", "flagsmith", "--out", dir}
				if from == "input" {
					raw := filepath.Join(t.TempDir(), "label.json")
					require.NoError(t, os.WriteFile(raw, document, 0o600))
					args = append(args, "--input", raw)
				} else {
					api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						_, _ = w.Write(document)
					}))
					defer api.Close()
					args = append(args, "--url", api.URL, "--key", "label=ser.key")
				}
				out, err := run(t, args...)
				require.NoError(t, err)
				assert.Contains(t, out, "label: 11 flags")
				const warning = "the environment has no name. Here the conditions on $.environment.name read an empty text"
				assert.Equal(t, tt.warning, strings.Contains(out, warning), out)
				assert.NotContains(t, out, "read as empty")

				path := filepath.Join(dir, "label.yaml")
				original := filepath.Join(dir, "label.original.json")
				out, err = run(t, "prove", "--original", original, "--file", path, "--random", "200")
				require.NoError(t, err, out)
				out, err = run(t, "check", path)
				require.NoError(t, err, out)

				file, err := flagfile.Load(path)
				require.NoError(t, err)
				assert.Equal(t, tt.source, file.Source.Environment)
				e, err := vendors.NewEngine(file)
				require.NoError(t, err)
				want := sdkValues(t, document)
				for _, flag := range tt.yes {
					assert.Equal(t, "yes", want[flag], flag)
				}
				for _, flag := range tt.no {
					assert.Equal(t, "no", want[flag], flag)
				}
				assert.Equal(t, want, values(t, func(flag string) any {
					return e.Evaluate(flag, map[string]any{"identifier": "u", "engine": "go"}).Value
				}))
				sent, remote := served(t, path)
				assert.Equal(t, want, sdkValues(t, sent))
				assert.Equal(t, values(t, func(flag string) any {
					return e.Evaluate(flag, map[string]any{"identifier": "u"}).Value
				}), remote)
			})
		}
	}
}

// TestEnvironmentNameOfOlderFiles checks the files without extra.environmentName: the conditions read the label.
func TestEnvironmentNameOfOlderFiles(t *testing.T) {
	dir := t.TempDir()
	raw, path := filepath.Join(dir, "label.json"), filepath.Join(dir, "label.yaml")
	require.NoError(t, os.WriteFile(raw, nameDocument(t, `"name":"",`), 0o600))
	_, err := run(t, "import", "flagsmith", "--input", raw, "--out", dir)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	const field = "  environmentName: \"\"\n"
	require.Contains(t, string(data), field)

	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), field, "", 1)), 0o600))
	sent, remote := served(t, path)
	assert.Equal(t, "yes", remote["EQUAL label"])
	assert.Equal(t, "yes", sdkValues(t, sent)["EQUAL label"])

	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), field, "  environmentName: 5\n", 1)), 0o600))
	_, err = run(t, "check", path)
	require.ErrorContains(t, err, "extra.environmentName must be a text")
}
