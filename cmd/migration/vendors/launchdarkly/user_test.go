package launchdarkly

import (
	"encoding/json"
	"testing"

	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAttributeTwice compares with the reader of LaunchDarkly the users in the format before contexts that have an
// attribute both at the top and in "custom".
func TestAttributeTwice(t *testing.T) {
	tests := map[string]string{
		"custom last":            `{"key":"u","country":"FR","custom":{"country":"DE"}}`,
		"top last":               `{"key":"u","custom":{"country":"DE"},"country":"FR"}`,
		"null in custom, last":   `{"key":"u","country":"FR","custom":{"country":null}}`,
		"null in custom, first":  `{"key":"u","custom":{"country":null},"country":"FR"}`,
		"null at the top, last":  `{"key":"u","custom":{"country":"DE"},"country":null}`,
		"another type in custom": `{"key":"u","email":"a@b.c","custom":{"email":5}}`,
		"custom twice":           `{"key":"u","custom":{"a":1},"country":"FR","custom":{"a":1,"country":"DE"},"z":1,"ip":"x"}`,
		"all, custom first": `{"custom":{"ip":"1","avatar":"1","email":"1","firstName":"1","lastName":"1","name":"1"},` +
			`"ip":"2","avatar":"2","email":"2","firstName":"2","lastName":"2","name":"2","key":"u"}`,
		"all, custom last": `{"ip":"2","avatar":"2","email":"2","firstName":"2","lastName":"2","name":"2","key":"u",` +
			`"custom":{"ip":"1","avatar":"1","email":"1","firstName":"1","lastName":"1","name":"1"}}`,
		"not twice": `{"key":"u","country":"FR","custom":{"plan":"pro"}}`,
	}
	for name, text := range tests {
		t.Run(name, func(t *testing.T) {
			check := func(data []byte, ctx map[string]any) {
				var want ldcontext.Context
				require.NoError(t, json.Unmarshal(data, &want))
				got, err := parseContext(ctx)
				require.NoError(t, err)
				for _, k := range append([]string{"name", "plan", "a"}, userAttributes...) {
					v := want.GetValue(k)
					assert.Equal(t, v.AsArbitraryValue(), got.single(userKind)[k], k)
				}
			}
			ctx, err := readContext([]byte(text))
			require.NoError(t, err)
			check([]byte(text), ctx)

			// Without the text, the order is the one of the alphabet.
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(text), &m))
			sorted, err := json.Marshal(m)
			require.NoError(t, err)
			check(sorted, m)
		})
	}
}
