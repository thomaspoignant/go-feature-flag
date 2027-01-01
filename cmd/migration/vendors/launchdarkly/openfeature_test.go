package launchdarkly_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

func TestFromOpenFeature(t *testing.T) {
	tests := []struct {
		name string
		in   map[string]any
		want map[string]any
	}{
		{"no context", nil, map[string]any{"kind": "user"}},
		{"targeting key", map[string]any{"targetingKey": "a", "plan": "pro"},
			map[string]any{"kind": "user", "key": "a", "plan": "pro"}},
		{"targeting key wins over key", map[string]any{"targetingKey": "a", "key": "b"},
			map[string]any{"kind": "user", "key": "a"}},
		{"key only", map[string]any{"key": "b"}, map[string]any{"kind": "user", "key": "b"}},
		{"other kind", map[string]any{"kind": "org", "targetingKey": "a"}, map[string]any{"kind": "org", "key": "a"}},
		{"several kinds", map[string]any{"kind": "multi", "targetingKey": "ignored", "plan": "ignored",
			"user": map[string]any{"targetingKey": "a"}, "org": map[string]any{"key": "o"}},
			map[string]any{"kind": "multi", "user": map[string]any{"key": "a"}, "org": map[string]any{"key": "o"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, launchdarkly.Vendor{}.FromOpenFeature(tt.in))
		})
	}
}

func TestOFREP(t *testing.T) {
	url, _ := service(t, reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(3, 7)), 10))
	const path = "/ofrep/v1/evaluate/flags"
	valid := `{"context":{"targetingKey":"a"}}`
	tests := []struct {
		name, path, header, key, body string
		code                          int
		errorCode                     string
	}{
		{"no key", path + "/x", "", "", valid, http.StatusUnauthorized, "GENERAL"},
		{"client key is not enough", path + "/x", "X-API-Key", "client-side-id", valid, http.StatusUnauthorized, "GENERAL"},
		{"unknown flag", path + "/no-such-flag", "X-API-Key", sdkKey, valid, http.StatusNotFound, "FLAG_NOT_FOUND"},
		{"invalid body", path + "/x", "Authorization", "Bearer " + sdkKey, `{`, http.StatusBadRequest, "PARSE_ERROR"},
		{"too large", path + "/x", "X-API-Key", sdkKey,
			`{"context":{"a":"` + string(bytes.Repeat([]byte("a"), 2<<20)) + `"}}`,
			http.StatusRequestEntityTooLarge, "PARSE_ERROR"},
		{"every flag", path, "Authorization", "Bearer " + sdkKey, valid, http.StatusOK, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, url+tt.path, bytes.NewBufferString(tt.body))
			require.NoError(t, err)
			if tt.header != "" {
				req.Header.Set(tt.header, tt.key)
			}
			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			assert.Equal(t, tt.code, res.StatusCode)
			var out struct {
				ErrorCode string           `json:"errorCode"`
				Flags     []map[string]any `json:"flags"`
			}
			require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
			assert.Equal(t, tt.errorCode, out.ErrorCode)
			if tt.code == http.StatusOK {
				assert.Len(t, out.Flags, 10)
			}
		})
	}
}

// TestEveryDigit checks that every endpoint sends a big whole number of a file in YAML with all its digits.
func TestEveryDigit(t *testing.T) {
	const number = "123456789012345678901"
	url, _ := service(t, []byte(`{"flags":{"f":{"key":"f","version":1,"on":true,"salt":"s","clientSide":true,
		"variations":[`+number+`],"fallthrough":{"variation":0}}},"segments":{}}`))
	user := base64.URLEncoding.EncodeToString([]byte(`{"kind":"user","key":"a"}`))
	tests := []struct{ name, method, path, key, body string }{
		{"stream", http.MethodGet, "/all", sdkKey, ""},
		{"polling", http.MethodGet, "/sdk/latest-all", sdkKey, ""},
		{"stream, second version", http.MethodGet, "/sdk/stream", sdkKey, ""},
		{"polling, second version", http.MethodGet, "/sdk/poll", sdkKey, ""},
		{"browser", http.MethodGet, "/sdk/evalx/client-side-id/contexts/" + user, "", ""},
		{"stream of a browser", http.MethodGet, "/eval/client-side-id/" + user, "", ""},
		{"phone", http.MethodGet, "/msdk/evalx/contexts/" + user, "mob-key", ""},
		{"OFREP", http.MethodPost, "/ofrep/v1/evaluate/flags/f", "Bearer " + sdkKey, `{"context":{"targetingKey":"a"}}`},
		{"OFREP, every flag", http.MethodPost, "/ofrep/v1/evaluate/flags", "Bearer " + sdkKey,
			`{"context":{"targetingKey":"a"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, tt.method, url+tt.path, strings.NewReader(tt.body))
			require.NoError(t, err)
			if tt.key != "" {
				req.Header.Set("Authorization", tt.key)
			}
			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			require.Equal(t, http.StatusOK, res.StatusCode)
			var got strings.Builder
			for lines := bufio.NewScanner(res.Body); !strings.Contains(got.String(), number) && lines.Scan(); {
				got.WriteString(lines.Text())
			}
			assert.Contains(t, got.String(), number)
			assert.NotContains(t, got.String(), "12345678901234568")
		})
	}
}
