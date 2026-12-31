package flipt_test

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flipt"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flipt"
	client "go.flipt.io/flipt-client"
)

const (
	serverKey = "server-token"
	clientKey = "browser-token"
)

// service imports raw and serves it. It returns the URL and the path of the flag file.
func service(t *testing.T, raw []byte) (string, string) {
	t.Helper()
	path := save(t, raw)
	return start(t, `
  - name: production
    vendor: flipt
    serverKeys: [`+serverKey+`]
    clientKeys: [`+clientKey+`]
    file: `+path), path
}

// serve imports several documents, given by server keys.
func serve(t *testing.T, documents map[string][]byte) string {
	t.Helper()
	config := ""
	for keys, raw := range documents {
		config += "\n  - {name: " + strconv.Quote(keys) + ", vendor: flipt, serverKeys: " + keys + ", file: " + save(t,
			raw) + "}"
	}
	return start(t, config)
}

func save(t *testing.T, raw []byte) string {
	t.Helper()
	file, _, err := flipt.Vendor{}.Import(raw)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "production.yaml")
	require.NoError(t, file.Save(path))
	return path
}

func start(t *testing.T, environments string) string {
	t.Helper()
	vendors.Register(flipt.Vendor{})
	config := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(config, []byte("pollingInterval: 20ms\nenvironments:"+environments), 0o600))
	cfg, err := server.LoadConfig(config)
	require.NoError(t, err)
	s, err := server.New(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	wait, err := s.Start(ctx)
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { cancel(); srv.CloseClientConnections(); srv.Close(); wait() })
	return srv.URL
}

func local(t *testing.T, url, namespace string, options ...client.Option) *client.Client {
	t.Helper()
	c, err := client.NewClient(t.Context(), append([]client.Option{
		client.WithURL(url), // the only change in the application
		client.WithNamespace(namespace), client.WithClientTokenAuthentication(serverKey),
	}, options...)...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func TestOfficialSDK(t *testing.T) {
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(3, 7)), 12)
	url, path := service(t, raw)
	file, err := flagfile.Load(path)
	require.NoError(t, err)
	want, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	defer want.Close()
	users, err := reference.Reference{}.Contexts(raw)
	require.NoError(t, err)
	c, r := local(t, url, file.Extra["namespace"].(string)), rand.New(rand.NewPCG(1, 2))
	for range 500 {
		user := users(r)
		for flag, f := range file.Flags {
			req := &client.EvaluationRequest{
				FlagKey: flag, EntityID: user["entityId"].(string), Context: user["context"].(map[string]string),
			}
			var got prove.Outcome
			if f.Extra["type"] == "BOOLEAN_FLAG_TYPE" {
				a, err := c.EvaluateBoolean(t.Context(), req)
				require.NoError(t, err)
				got = prove.Outcome{Value: a.Enabled, Reason: a.Reason}
			} else {
				a, err := c.EvaluateVariant(t.Context(), req)
				require.NoError(t, err)
				got = prove.Outcome{
					Value:     map[string]any{"match": a.Match, "variant": a.VariantKey, "attachment": a.VariantAttachment},
					Variation: a.VariantKey, Reason: a.Reason,
				}
			}
			require.Equal(t, want.Evaluate(flag, user), got)
		}
	}
}

// TestUpdates edits the file while official SDKs are connected.
func TestUpdates(t *testing.T) {
	raw := checkout(segment("fr", "ALL", condition("STRING", "eq", "fr")), "OR", all)
	url, path := service(t, raw)
	enabled := func(c *client.Client) bool {
		a, err := c.EvaluateBoolean(t.Context(), &client.EvaluationRequest{FlagKey: "banner", EntityID: "u"})
		require.NoError(t, err)
		return a.Enabled
	}
	polling := local(t, url, "default", client.WithUpdateInterval(time.Second))
	streaming := local(t, url, "default", client.WithFetchMode(client.FetchModeStreaming))
	browser := events(t, url)
	require.False(t, enabled(polling))
	require.False(t, enabled(streaming))
	first := <-browser
	require.Regexp(t, `^data: {"etag":"[0-9a-f]{40}","type":"refetchEvaluation"}$`, first)
	file, err := flagfile.Load(path)
	require.NoError(t, err)
	file.Flags["banner"].Targeting[0].Split.Buckets[0].Weight = 100
	require.NoError(t, file.Save(path))
	require.Eventually(t, func() bool { return enabled(polling) && enabled(streaming) }, 15*time.Second,
		20*time.Millisecond)
	select {
	case line := <-browser:
		require.Regexp(t, `^data: {"etag":"[0-9a-f]{40}","type":"refetchEvaluation"}$`, line)
		require.NotEqual(t, first, line)
	case <-time.After(5 * time.Second):
		t.Fatal("no event for the browser")
	}
}

// events reads the stream the way browsers do.
func events(t *testing.T, url string) <-chan string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		url+"/client/v2/environments/default/namespaces/default/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+serverKey)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	out := make(chan string, 10)
	go func() {
		lines := bufio.NewScanner(resp.Body)
		for lines.Scan() {
			if strings.HasPrefix(lines.Text(), "data:") {
				out <- lines.Text()
			}
		}
	}()
	return out
}

func call(t *testing.T, method, url, authorization, body string, headers ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	for pair := range slices.Chunk(headers, 2) {
		req.Header.Set(pair[0], pair[1])
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(data)
}

func TestKeys(t *testing.T) {
	url, _ := service(t, checkout(segment("fr", "ALL", condition("NUMBER", "eq", "1")), "OR", all))
	const (
		snapshot = "/internal/v1/evaluation/snapshot/namespace/default"
		stream   = "/client/v2/environments/default/namespaces/default/stream"
		variant  = "/evaluate/v1/variant"
		boolean  = "/evaluate/v1/boolean"
		batch    = "/evaluate/v1/batch"
		flags    = "/api/v1/namespaces/default/flags"
		server   = "Bearer " + serverKey
		browser  = "Bearer " + clientKey
		question = `{"namespaceKey":"default","flagKey":"checkout","entityId":"u","context":{"x":"1"}}`
	)
	tests := []struct {
		name, method, path, key, body string
		status                        int
		want                          string
	}{
		{"definitions", "GET", snapshot, server, "", 200, `"checkout"`},
		{"definitions with a JWT", "GET", snapshot, "JWT " + serverKey, "", 200, `"checkout"`},
		{"client key never gives the definitions", "GET", snapshot, browser, "", 403, "client key"},
		{"definitions without key", "GET", snapshot, "", "", 401, "not authenticated"},
		{"definitions with an unknown key", "GET", snapshot, "Bearer nope", "", 401, ""},
		{"other namespace", "GET", snapshot + "s", server, "", 404, "not found"},
		{"other version", "GET", snapshot + "?reference=main", server, "", 400, "remove the reference"},
		{"stream with a client key", "GET", stream, browser, "", 403, ""},
		{"stream without key", "GET", stream, "", "", 401, ""},
		{"stream of another environment", "GET", strings.Replace(stream, "s/default", "s/staging", 1), server, "", 404,
			"staging/"},
		{"list", "GET", flags + "?limit=1", server, "", 200, `"nextPageToken":"1","totalCount":2`},
		{"second page", "GET", flags + "?limit=1&pageToken=1", server, "", 200, `"key":"checkout"`},
		{"bad page", "GET", flags + "?pageToken=x", server, "", 400, "not valid"},
		{"list with a client key", "GET", flags, browser, "", 403, ""},
		{"one flag", "GET", flags + "/checkout", server, "", 200, `"attachment":"{\"c\":1}"`},
		{"one unknown flag", "GET", flags + "/nope", server, "", 404, "default/nope"},
		{"variant", "POST", variant, browser, question, 200, `"variantKey":"blue"`},
		{"variant with a server key", "POST", variant, server, question, 200, `"MATCH_EVALUATION_REASON"`},
		{"variant without key", "POST", variant, "", question, 401, ""},
		{"wrong type", "POST", boolean, browser, question, 400, "VARIANT_FLAG_TYPE invalid"},
		{"invalid attribute", "POST", variant, browser, strings.Replace(question, `"1"`, `"a"`, 1), 200, `"match":false`},
		{"attribute that is not a text", "POST", variant, browser, strings.Replace(question, `"1"`, `1`, 1), 400,
			"json body"},
		{"unknown flag", "POST", boolean, browser, `{"flagKey":"nope"}`, 404, "default/nope"},
		{"unknown namespace", "POST", boolean, browser, `{"flagKey":"banner","namespaceKey":"a"}`, 404, ""},
		{"default namespace", "POST", boolean, browser, `{"flag_key":"banner","entity_id":"1"}`, 200, `"enabled"`},
		{"not JSON", "POST", variant, browser, `{`, 400, ""},
		{"huge", "POST", variant, browser, strings.Repeat(" ", 11<<20), 413, ""},
		{"batch", "POST", batch, browser, `{"requests":[` + question + `,{"flagKey":"nope"}]}`, 200, "NOT_FOUND_ERROR"},
		{"batch without key", "POST", batch, "", `{"requests":[` + question + `]}`, 401, ""},
		{"empty batch", "POST", batch, browser, `{}`, 200, `"responses":[]`},
		{"empty batch without key", "POST", batch, "", `{}`, 401, ""},
		{"browser", "OPTIONS", variant, "", "", 204, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := call(t, tt.method, url+tt.path, tt.key, tt.body)
			assert.Equal(t, tt.status, status, body)
			assert.Contains(t, body, tt.want)
			assert.NotContains(t, body, serverKey)
		})
	}
	status, _ := call(t, "GET", url+snapshot, server, "", "x-flipt-environment", "staging")
	assert.Equal(t, 404, status)
	resp, err := http.DefaultClient.Do(authorized(t, url+snapshot, ""))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	etag := resp.Header.Get("ETag")
	_, sent := call(t, "GET", url+snapshot, server, "")
	assert.Regexp(t, `^[0-9a-f]{40}$`, etag)
	assert.Contains(t, sent, `"digest":"`+etag+`"`)
	assert.Regexp(t, `"createdAt":"20\d\d-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z"`, sent)
	_, second := call(t, "GET", url+"/client/v2/environments/default/namespaces/default/snapshot", server, "")
	assert.Equal(t, sent, second)
	for _, same := range []string{`"` + etag + `"`, `W/"` + etag + `"`} { // written by a proxy
		status, _ := call(t, "GET", url+snapshot, server, "", "If-None-Match", same)
		assert.Equal(t, 304, status)
	}
	status, body := call(t, "GET", url+snapshot, server, "", "If-None-Match", etag)
	assert.Equal(t, 304, status)
	assert.Empty(t, body)
}

func authorized(t *testing.T, url, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+serverKey)
	return req
}

// TestOFREPKeys checks that OFREP takes the credentials of the evaluation API, and nothing more.
func TestOFREPKeys(t *testing.T) {
	doc := func(namespace, flag string) string {
		return save(t, []byte(`{"namespace":{"key":"`+namespace+`"},"flags":[{"key":"`+flag+`","name":"n",
			"enabled":true,"type":"BOOLEAN_FLAG_TYPE"}]}`))
	}
	environment := func(name, keys, file string) string {
		return "\n  - {name: " + name + ", vendor: flipt, " + keys + ", file: " + file + "}"
	}
	closed := environment("a", "serverKeys: [default/secret], clientKeys: [default/public]", doc("default", "a")) +
		environment("b", "serverKeys: [mobile/secret]", doc("mobile", "b")) +
		environment("c", "serverKeys: [staging/default/secret]", doc("default", "c")) +
		environment("d", "serverKeys: [plain]", doc("default", "d"))
	urls := map[bool]string{
		false: start(t, closed),
		true:  start(t, closed+environment("e", "clientKeys: [web/no-token]", doc("web", "e"))),
	}
	const authorization, apiKey = "Authorization", "X-API-Key"
	tests := []struct {
		name, header, key, namespace, environment string
		open                                      bool
		want                                      string // the flag, or nothing when it is refused
	}{
		{"token", authorization, "Bearer secret", "", "", false, "a"},
		{"token and namespace", authorization, "Bearer secret", "default", "", false, "a"},
		{"JWT", authorization, "JWT secret", "", "", false, "a"},
		{"API key", apiKey, "secret", "", "", false, "a"},
		{"client key", authorization, "Bearer public", "", "", false, "a"},
		{"plain key", authorization, "Bearer plain", "", "", false, "d"},
		{"other namespace", authorization, "Bearer secret", "mobile", "", false, "b"},
		{"other environment", authorization, "Bearer secret", "", "staging", false, "c"},
		{"whole key", authorization, "Bearer mobile/secret", "", "", false, "b"},
		{"client key of another namespace", authorization, "Bearer public", "mobile", "", false, ""},
		{"plain key, another namespace", authorization, "Bearer plain", "mobile", "", false, ""},
		{"whole key of another namespace", authorization, "Bearer default/secret", "mobile", "", false, ""},
		{"unknown environment", authorization, "Bearer secret", "", "nope", false, ""},
		{"unknown token", authorization, "Bearer nope", "", "", false, ""},
		{"no token", authorization, "", "web", "", false, ""},
		{"no token, open", authorization, "", "web", "", true, "e"},
		{"any token, open", authorization, "Bearer nope", "web", "", true, "e"},
		{"no token, closed namespace", authorization, "", "mobile", "", true, ""},
		{"no token, closed default namespace", authorization, "", "", "", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := call(t, "POST", urls[tt.open]+"/ofrep/v1/evaluate/flags", "", "{}", tt.header, tt.key,
				"X-Flipt-Namespace", tt.namespace, "X-Flipt-Environment", tt.environment)
			if tt.want == "" {
				assert.Equal(t, 401, status, body)
				return
			}
			assert.Equal(t, 200, status, body)
			assert.Contains(t, body, `{"flags":[{"key":"`+tt.want+`"`)
			// The evaluation API of Flipt says the same.
			if strings.Contains(tt.key, "/") || tt.header == apiKey {
				return
			}
			question := `{"flagKey":"` + tt.want + `","namespaceKey":"` + cmp.Or(tt.namespace, "default") + `"}`
			status, body = call(t, "POST", urls[tt.open]+"/evaluate/v1/boolean", tt.key, question, "X-Flipt-Environment",
				tt.environment)
			assert.Equal(t, 200, status, body)
		})
	}
}

// TestSharedToken serves two namespaces to SDKs which have one token, or none.
func TestSharedToken(t *testing.T) {
	doc := func(namespace, flag string) []byte {
		return []byte(`{"namespace":{"key":"` + namespace + `"},"flags":[{"key":"` + flag + `","name":"n",
			"enabled":true,"type":"BOOLEAN_FLAG_TYPE"}]}`)
	}
	url := serve(t, map[string][]byte{
		"[default/one, default/no-token]": doc("default", "a"),
		"[mobile/one]":                    doc("mobile", "b"),
		"[staging/default/one]":           doc("default", "c"),
	})
	tests := []struct {
		name, namespace, token, environment string
		status                              int
		want                                string
	}{
		{"default", "default", "one", "default", 200, `"a"`},
		{"mobile", "mobile", "one", "default", 200, `"b"`},
		{"environment", "default", "one", "staging", 200, `"c"`},
		{"no token", "default", "", "default", 200, `"a"`},
		{"unknown token, open namespace", "default", "other", "default", 200, `"a"`},
		{"unknown token, closed namespace", "mobile", "other", "default", 401, ""},
		{"no token, closed namespace", "mobile", "", "default", 401, ""},
		{"unknown namespace", "nope", "one", "default", 401, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authorization := ""
			if tt.token != "" {
				authorization = "Bearer " + tt.token
			}
			status, body := call(t, "GET", url+"/internal/v1/evaluation/snapshot/namespace/"+tt.namespace, authorization, "",
				"x-flipt-environment", tt.environment)
			assert.Equal(t, tt.status, status, body)
			assert.Contains(t, body, tt.want)
		})
	}
}

// TestVersions checks what the evaluation API answers for each version of Flipt.
func TestVersions(t *testing.T) {
	doc := `"namespace":{"key":"default"},"flags":[
		{"key":"off","name":"","enabled":false,"type":"BOOLEAN_FLAG_TYPE"},
		{"key":"","name":"","enabled":true,"type":"BOOLEAN_FLAG_TYPE"},
		{"key":"age","name":"","enabled":true,"type":"VARIANT_FLAG_TYPE","defaultVariant":{"id":"d","key":"d",
			"attachment":"{\"b\":\"\\u003c\\u2028\\\\u2028\",\"a\":1.0}"},"rules":[{"segmentOperator":"OR_SEGMENT_OPERATOR",
			"segments":[` + segment("s", "ALL", condition("NUMBER", "isnotoneof", "[1]")) + `],
			"distributions":[` + all + `]}]}]}`
	const plain, escaped = `{\"a\":1,\"b\":\"\u003c\u2028\\\\u2028\"}`, `{\"b\":\"\\u003c\\u2028\\\\u2028\",\"a\":1.0}`
	tests := []struct {
		version, reason, missing, attachment string
		invalid                              int
		one                                  bool // the number 1 matches
	}{
		{"1.38.0", "DEFAULT_EVALUATION_REASON", "", escaped, 400, true},
		{"1.62.2", "DEFAULT_EVALUATION_REASON", "", escaped, 200, false},
		{"2.14.3", "FLAG_DISABLED_EVALUATION_REASON", "default", plain, 200, false},
		{"", "FLAG_DISABLED_EVALUATION_REASON", "default", plain, 200, false},
	}
	for _, tt := range tests {
		t.Run("version "+tt.version, func(t *testing.T) {
			raw := []byte("{" + doc)
			if tt.version != "" {
				raw = from(tt.version, raw)
			}
			url, _ := service(t, raw)
			ask := func(path, body string) (int, string) {
				return call(t, "POST", url+"/evaluate/v1/"+path, "Bearer "+clientKey, body)
			}
			_, body := ask("boolean", `{"flagKey":"off"}`)
			assert.Contains(t, body, `"reason":"`+tt.reason+`"`)
			_, body = ask("batch", `{"requests":[{"flagKey":"nope"}]}`)
			assert.Contains(t, body, `"namespaceKey":"`+tt.missing+`"`)
			status, _ := ask("variant", `{"flagKey":"age","context":{"x":"old"}}`)
			assert.Equal(t, tt.invalid, status)
			_, body = ask("variant", `{"flagKey":"age","context":{"x":"1"}}`)
			assert.Equal(t, tt.one, strings.Contains(body, `"match":true`), body)
			_, body = ask("variant", `{"flagKey":"age"}`)
			assert.Contains(t, body, `"variantAttachment":"`+tt.attachment+`"`)
			status, body = ask("boolean", `{"flagKey":""}`)
			assert.Equal(t, 404, status)
			assert.Contains(t, body, `flag \"default\" not found`)
			_, body = call(t, "GET", url+"/internal/v1/evaluation/snapshot/namespace/default", "Bearer "+serverKey, "")
			assert.Contains(t, body, `{"key":"","name":""`)
		})
	}
}

// TestFetchVersion reads the version of the server, from its information or the format of the snapshot.
func TestFetchVersion(t *testing.T) {
	first := `{"namespace":{"key":"default"},"flags":[{"key":"f","name":"","enabled":true,"type":"VARIANT_FLAG_TYPE",
		"rules":[{"segmentOperator":"OR_SEGMENT_OPERATOR","segments":[],"distributions":[
		{"variantId":"1","variantKey":"a","rollout":9}]}]}]}`
	second := `{"namespace":{"key":"default"},"flags":[],"digest":"abc"}`
	tests := []struct {
		name, info, raw, option string
		status                  int
		want                    string
		warnings                int
	}{
		{"1", `{"version":"v1.62.2","isRelease":true}`, first, "", 200, "1.62.2", 0},
		{"2", `{"build":{"version":"v2.14.3"},"product":"oss"}`, second, "", 200, "2.14.3", 0},
		{"2, built by hand", `{"build":{"version":"v2.0.0-dev"}}`, second, "", 200, "2", 0},
		{"1, built by hand", `{"version":"dev"}`, first, "", 200, "1", 0},
		{"format of 1", `{}`, first, "", 404, "1", 0},
		{"format of 2", `{}`, second, "", 401, "2", 0},
		{"not json", `<html>`, second, "", 200, "2", 0},
		{"nothing says it", `{}`, `{"namespace":{"key":"default"},"flags":[{"key":"f","name":"","enabled":false,
			"type":"BOOLEAN_FLAG_TYPE"}]}`, "", 404, "", 1},
		{"option", `{"version":"v1.62.2"}`, first, "1.38.0", 200, "1.38.0", 0},
		{"invalid option", `{}`, first, "latest", 200, "error", 0},
		{"down", `{}`, first, "", 503, "error", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := http.NewServeMux()
			api.HandleFunc("GET /api/v2/environments/default/namespaces", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"items":[{"key":"default"}]}`)
			})
			api.HandleFunc("GET /meta/info", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.info)
			})
			api.HandleFunc("GET /internal/v1/evaluation/snapshot/namespace/default",
				func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tt.raw) })
			srv := httptest.NewServer(api)
			t.Cleanup(srv.Close)
			envs, err := flipt.Vendor{}.Fetch(t.Context(), vendors.FetchOptions{URL: srv.URL, Version: tt.option})
			if tt.want == "error" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, envs, 1)
			file, warnings, err := flipt.Vendor{}.Import(envs[0].Raw)
			require.NoError(t, err)
			assert.Equal(t, tt.want, file.Source.Version)
			assert.Len(t, warnings, tt.warnings, warnings)
		})
	}
}

func TestFetch(t *testing.T) {
	url, _ := service(t, checkout(segment("fr", "ALL", ""), "OR", all))
	api := http.NewServeMux()
	api.HandleFunc("GET /api/v1/namespaces", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = io.WriteString(w, `{"namespaces":[{"key":"default"}],"nextPageToken":"p2"}`)
			return
		}
		_, _ = io.WriteString(w, `{"namespaces":[{"key":"mobile"}],"nextPageToken":""}`)
	})
	api.HandleFunc("GET /internal/v1/evaluation/snapshot/namespace/{ns}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"namespace": map[string]string{"key": r.PathValue("ns")}, "flags": []any{},
			"env": r.Header.Get("x-flipt-environment"),
		})
	})
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	tests := []struct {
		name string
		o    vendors.FetchOptions
		want []string
	}{
		{"token of a namespace", vendors.FetchOptions{URL: url, Keys: []string{"default=" + serverKey}},
			[]string{"default"}},
		{"token and project", vendors.FetchOptions{URL: url + "/", Token: serverKey, Project: "default"},
			[]string{"default"}},
		{"key and project", vendors.FetchOptions{URL: url, Keys: []string{serverKey}, Project: "default"},
			[]string{"default"}},
		{"every namespace", vendors.FetchOptions{URL: srv.URL, Token: "secret"}, []string{"default", "mobile"}},
		{"environment", vendors.FetchOptions{URL: srv.URL, Project: "staging/web"}, []string{"web"}},
		{"snapshot", vendors.FetchOptions{Snapshot: []byte("{}")}, []string{"snapshot"}},
		{"client key", vendors.FetchOptions{URL: url, Token: clientKey, Project: "default"}, nil},
		{"wrong key", vendors.FetchOptions{URL: url, Token: "nope", Project: "default"}, nil},
		{"key without namespace", vendors.FetchOptions{URL: url, Keys: []string{serverKey}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envs, err := flipt.Vendor{}.Fetch(t.Context(), tt.o)
			if tt.want == nil {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), tt.o.Token+serverKey)
				return
			}
			require.NoError(t, err)
			var names []string
			for _, e := range envs {
				names = append(names, e.Name)
			}
			assert.Equal(t, tt.want, names)
			if tt.name == "environment" {
				assert.Contains(t, string(envs[0].Raw), `"staging"`)
			}
		})
	}
}

func TestFromOpenFeature(t *testing.T) {
	got := flipt.Vendor{}.FromOpenFeature(map[string]any{
		"targetingKey": "u", "plan": "pro", "age": 5, "price": 1.5, "beta": true, "none": nil, "list": []any{"a"},
	})
	assert.Equal(t, map[string]any{"entityId": "u", "context": map[string]string{
		"plan": "pro", "age": "5", "price": "1.5", "beta": "true", "list": `["a"]`,
	}}, got)
}
