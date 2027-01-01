package statsig_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

// shapes are values of conditions: one value where a list is needed, a list where one value is needed, and others.
// The bucket of "user-1" with the salt "s" is 335.
//
//nolint:gochecknoglobals
var shapes = []any{
	nil, 335, 335.5, "335", "x", "1.2.3", "", true, object{"a": 1}, "list", 1600000000000,
	[]any{}, []any{"x"}, []any{335}, []any{"335"}, []any{335, 336}, []any{335.5}, []any{true}, []any{nil}, []any{335, "x"},
	[]any{[]any{"x"}}, []any{"1.2.3"}, []any{1600000000000}, []any{"list"}, []any{"x", nil},
}

//nolint:gochecknoglobals
var shapeOperators = []string{
	"any", "none", "ANY", "None", "any_case_sensitive", "none_case_sensitive", "str_starts_with_any", "str_ends_with_any",
	"str_contains_any", "str_contains_none", "array_contains_any", "array_contains_none", "array_contains_all",
	"not_array_contains_all", "gt", "gte", "lt", "lte", "version_gt", "version_gte", "version_lt", "version_lte", "version_eq",
	"version_neq", "str_matches", "eq", "neq", "before", "after", "on", "in_segment_list", "not_in_segment_list",
}

func shapeGate(name string, conditions ...object) object {
	return object{
		"name": name, "type": "feature_gate", "salt": "s", "enabled": true, "idType": "userID", "defaultValue": false,
		"rules": []any{object{
			"name": "r", "id": "r", "salt": "r", "passPercentage": 100, "returnValue": true, "idType": "userID", "conditions": conditions,
		}},
	}
}

func shapeUsers() []object {
	users := []object{{"userID": "user-1"}, {"userID": "user-2"}, {"userID": "x"}}
	for _, v := range []any{"", "x", "335", 335.0, 336.0, true, "1.2.3", 1.6e12, []any{"x"}, []any{335.0}, []any{}, []any{"335", "x"}} {
		users = append(users, object{"userID": "user-1", "custom": object{"a": v}})
	}
	return append(users, object{"userID": "user-1", "statsigEnvironment": object{"a": "x"}})
}

// refused tells if the Go SDK crashes on the document: it reads the buckets of a list as numbers when it starts.
func refused(kind, op string, target any) bool {
	list, isList := target.([]any)
	return kind == "user_bucket" && (op == "any" || op == "none") && isList && slices.ContainsFunc(list, func(v any) bool {
		switch v.(type) {
		case int, float64:
			return false
		}
		return true
	})
}

// TestShapes gives each operator values of every shape.
func TestShapes(t *testing.T) {
	for _, kind := range []string{"user_field", "unit_id", "user_bucket", "environment_field", "current_time", "target_app"} {
		t.Run(kind, func(t *testing.T) {
			gates, said := []object{}, []string{}
			add := func(conditions ...object) {
				gates = append(gates, shapeGate(fmt.Sprintf("g%d", len(gates)), conditions...))
				said = append(said, text(conditions))
			}
			condition := func(op string, target any) object {
				return object{
					"type": kind, "field": "a", "operator": op, "targetValue": target, "idType": "userID",
					"additionalValues": object{"salt": "s"},
				}
			}
			for _, op := range shapeOperators {
				for _, target := range shapes {
					if !refused(kind, op, target) {
						add(condition(op, target))
					}
				}
			}
			for _, before := range []any{[]any{}, 335, []any{1}} { // the SDK reads the next lists in another way
				add(condition("none", before), condition("any", []any{335.5}))
			}
			raw, err := json.Marshal(object{
				"has_updates": true, "time": 1, "feature_gates": gates, "dynamic_configs": []any{}, "layer_configs": []any{},
				"app_id": "x", "id_lists": object{"list": true}, "id_list_contents": object{"list": []any{hashedID("user-1")}},
			})
			require.NoError(t, err)
			file, _, err := statsig.Vendor{}.Import(raw)
			require.NoError(t, err)
			document, err := statsig.Vendor{}.Render(file)
			require.NoError(t, err)
			en, err := engine.New(file, statsig.Vendor{}.Dialect())
			require.NoError(t, err)
			for _, doc := range [][]byte{raw, document} {
				official, err := reference.Reference{}.New(doc)
				require.NoError(t, err)
				different := map[string]bool{}
				for i := range gates {
					key := fmt.Sprintf("gate:g%d", i)
					for _, u := range shapeUsers() {
						want, got := official.Evaluate(key, u), reference.Reference{}.Normalize(file, key, en.Evaluate(key, u))
						if want != got && !different[said[i]] {
							different[said[i]] = true
							t.Errorf("%s for %s: want %v, got %v", strings.TrimSpace(said[i]), text(u), want, got)
						}
					}
				}
				official.Close()
			}
		})
	}
}

func hashedID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return base64.StdEncoding.EncodeToString(sum[:])[:8]
}
