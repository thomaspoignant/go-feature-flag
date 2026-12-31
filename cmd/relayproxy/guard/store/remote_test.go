package store

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/fsouza/fake-gcs-server/fakestorage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"google.golang.org/api/option"
	"k8s.io/client-go/rest"
)

// remote is a fake service that holds one file.
type remote struct {
	mu      sync.Mutex
	content string
	version int
	// between is called once, just before a write is checked: another writer is faster.
	between func()
	// status makes every write fail.
	status int
	// requests that wrote the file
	writes []*http.Request
	bodies []string
}

func (r *remote) set(content string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.content, r.version = content, r.version+1
}

func (r *remote) get() (string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.content, r.version
}

// write returns the status of a write: conflict when valid is false.
func (r *remote) write(req *http.Request, conflict int, decode func(body []byte) (content string, valid bool)) int {
	body, _ := io.ReadAll(req.Body)
	if hook := r.between; hook != nil {
		r.between = nil
		hook()
	}
	r.writes, r.bodies = append(r.writes, req), append(r.bodies, string(body))
	if r.status != 0 {
		return r.status
	}
	content, valid := decode(body)
	if !valid {
		return conflict
	}
	r.set(content)
	return http.StatusOK
}

func (r *remote) serve(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.URL
}

// checkRemote is checkStore, plus the changes and the failures during a write.
func checkRemote(t *testing.T, s guard.Store, r *remote) {
	t.Helper()
	checkStore(t, s, r.set)
	ctx := context.Background()
	_, revision, err := s.Read(ctx)
	require.NoError(t, err)
	r.between = func() { r.set("faster") }
	require.ErrorIs(t, s.Write(ctx, []byte("lost"), revision, "race"), guard.ErrConflict)
	content, revision, err := s.Read(ctx)
	require.NoError(t, err)
	assert.Equal(t, "faster", string(content))

	r.status = http.StatusForbidden
	err = s.Write(ctx, []byte("refused"), revision, "")
	require.Error(t, err)
	require.NotErrorIs(t, err, guard.ErrConflict)
	require.ErrorIs(t, s.Write(ctx, nil, "", ""), guard.ErrConflict, "a write without a revision")
}

func TestS3(t *testing.T) {
	r := &remote{content: "v1"}
	etag := func(content string) string {
		sum := md5.Sum([]byte(content))
		return `"` + hex.EncodeToString(sum[:]) + `"`
	}
	url := r.serve(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/bucket/flags.yaml" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if req.Method == http.MethodPut {
			w.WriteHeader(r.write(req, http.StatusPreconditionFailed, func(body []byte) (string, bool) {
				current, _ := r.get()
				return string(body), req.Header.Get("If-Match") == etag(current)
			}))
			return
		}
		content, _ := r.get()
		w.Header().Set("ETag", etag(content))
		w.Header().Set("Content-Type", "text/yaml")
		w.Header().Set("x-amz-meta-team", "shop")
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		if req.Method == http.MethodGet {
			_, _ = io.WriteString(w, content)
		}
	})
	t.Setenv("AWS_ENDPOINT_URL", url)
	t.Setenv("AWS_REGION", "eu-west-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "id")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	conf := retrieverconf.RetrieverConf{Kind: "s3", Bucket: "bucket", Item: "flags.yaml", PathStyle: true}
	s, err := New(conf)
	require.NoError(t, err)
	checkRemote(t, s, r)
	assert.Equal(t, "text/yaml", r.writes[0].Header.Get("Content-Type"))
	assert.Equal(t, "shop", r.writes[0].Header.Get("X-Amz-Meta-Team"))

	conf.Item = "missing"
	s, err = New(conf)
	require.NoError(t, err)
	_, _, err = s.Read(t.Context())
	require.ErrorContains(t, err, "s3://bucket/missing")
	require.ErrorContains(t, s.Write(t.Context(), nil, "x", ""), "s3://bucket/missing")
}

func TestConfigMap(t *testing.T) {
	r := &remote{content: "v1"}
	configMap := func() map[string]any {
		content, version := r.get()
		return map[string]any{"kind": "ConfigMap", "apiVersion": "v1",
			"metadata": map[string]any{"name": "flags", "namespace": "ns", "resourceVersion": strconv.Itoa(version + 1)},
			"data":     map[string]string{"flags.yaml": content, "other": "kept"}}
	}
	url := r.serve(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path != "/api/v1/namespaces/ns/configmaps/flags" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if req.Method == http.MethodPut {
			status := r.write(req, http.StatusConflict, func(body []byte) (string, bool) {
				var got struct {
					Metadata struct {
						ResourceVersion string `json:"resourceVersion"`
					} `json:"metadata"`
					Data map[string]string `json:"data"`
				}
				require.NoError(t, json.Unmarshal(body, &got))
				assert.Equal(t, "kept", got.Data["other"])
				_, version := r.get()
				return got.Data["flags.yaml"], got.Metadata.ResourceVersion == strconv.Itoa(version+1)
			})
			if status != http.StatusOK {
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure",
					"code": status, "reason": map[int]string{http.StatusConflict: "Conflict"}[status]})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(configMap())
	})
	cfg := &rest.Config{Host: url, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	s, err := newConfigMap(cfg, "ns", "flags", "flags.yaml")
	require.NoError(t, err)
	checkRemote(t, s, r)

	for _, tt := range []struct{ name, key, want string }{
		{"flags", "missing", "no key missing"}, {"missing", "flags.yaml", "unable to read the config map ns/missing"},
	} {
		s, err := newConfigMap(cfg, "ns", tt.name, tt.key)
		require.NoError(t, err)
		_, _, err = s.Read(t.Context())
		require.ErrorContains(t, err, tt.want)
		require.ErrorContains(t, s.Write(t.Context(), nil, "x", ""), tt.want)
	}
	_, err = newConfigMap(&rest.Config{Host: "://"}, "", "", "")
	require.Error(t, err)
}

func githubServer(t *testing.T, r *remote, token string) string {
	return r.serve(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/v3/app/installations/2/access_tokens" {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour)})
			return
		}
		assert.Equal(t, "Bearer "+token, req.Header.Get("Authorization"))
		if req.URL.Path != "/api/v3/repos/org/repo/contents/a dir/flags.yaml" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if req.Method == http.MethodGet {
			assert.Equal(t, "prod", req.URL.Query().Get("ref"))
			content, _ := r.get()
			_, _ = io.WriteString(w, content)
			return
		}
		status := r.write(req, http.StatusConflict, func(body []byte) (string, bool) {
			var got githubCommit
			require.NoError(t, json.Unmarshal(body, &got))
			assert.Equal(t, "prod", got.Branch)
			assert.Empty(t, req.URL.RawQuery)
			current, _ := r.get()
			return string(got.Content), got.SHA == blobHash([]byte(current))
		})
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"message": "Resource not accessible"}`)
	})
}

func TestGitHub(t *testing.T) {
	r := &remote{content: "v1"}
	conf := retrieverconf.RetrieverConf{Kind: "github", RepositorySlug: "org/repo", Branch: "prod", Path: "a dir/flags.yaml",
		GithubToken: "secret", BaseURL: githubServer(t, r, "secret") + "/api/v3"}
	s, err := New(conf)
	require.NoError(t, err)
	checkRemote(t, s, r)
	assert.Contains(t, r.bodies[0], `"message":"to v2"`)

	_, revision, err := s.Read(t.Context())
	require.NoError(t, err)
	require.EqualError(t, s.Write(t.Context(), nil, revision, ""), "GitHub refused the commit with code 403: "+
		"Resource not accessible (is the token allowed to write the contents of the repository?)")
	assert.Contains(t, r.bodies[len(r.bodies)-1], `"content":""`)
	r.status = http.StatusUnprocessableEntity
	require.ErrorContains(t, s.Write(t.Context(), nil, revision, ""), "code 422: Resource not accessible")

	conf.Path = "missing"
	s, err = New(conf)
	require.NoError(t, err)
	require.ErrorContains(t, s.Write(t.Context(), nil, "x", ""), "404")
}

func TestGitHub_App(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	r := &remote{content: "v1"}
	s, err := New(retrieverconf.RetrieverConf{Kind: "github", RepositorySlug: "org/repo", Branch: "prod",
		Path: "a dir/flags.yaml", BaseURL: githubServer(t, r, "from-the-app") + "/api/v3",
		GitHubAppID: 1, GitHubInstallationID: 2, GitHubAppPrivateKey: string(pem.EncodeToMemory(
			&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	require.NoError(t, err)
	checkRemote(t, s, r)
}

func TestBlobHash(t *testing.T) {
	// echo hello | git hash-object --stdin
	assert.Equal(t, "ce013625030ba8dba906f756967f9e9ca394464a", blobHash([]byte("hello\n")))
}

func TestGCS(t *testing.T) {
	attrs := fakestorage.ObjectAttrs{BucketName: "bucket", Name: "flags.yaml", ContentType: "text/yaml",
		CacheControl: "no-store", Metadata: map[string]string{"team": "shop"}}
	server, err := fakestorage.NewServerWithOptions(fakestorage.Options{NoListener: true,
		InitialObjects: []fakestorage.Object{{ObjectAttrs: attrs, Content: []byte("v1")}}})
	require.NoError(t, err)
	t.Cleanup(server.Stop)
	transport := &hookTransport{next: server.HTTPClient().Transport}
	client := option.WithHTTPClient(&http.Client{Transport: transport})
	set := func(content string) {
		server.CreateObject(fakestorage.Object{ObjectAttrs: attrs, Content: []byte(content)})
	}
	s, err := newGCS(t.Context(), "bucket", "flags.yaml", client)
	require.NoError(t, err)
	checkStore(t, s, set)
	object, err := server.GetObject("bucket", "flags.yaml")
	require.NoError(t, err)
	assert.Equal(t, "text/yaml", object.ContentType)
	assert.Equal(t, "no-store", object.CacheControl)
	assert.Equal(t, "shop", object.Metadata["team"])

	_, revision, err := s.Read(t.Context())
	require.NoError(t, err)
	transport.between = func() { set("faster") }
	require.ErrorIs(t, s.Write(t.Context(), []byte("lost"), revision, ""), guard.ErrConflict)
	require.ErrorIs(t, s.Write(t.Context(), nil, "", ""), guard.ErrConflict)

	s, err = newGCS(t.Context(), "bucket", "missing", client)
	require.NoError(t, err)
	_, _, err = s.Read(t.Context())
	require.ErrorContains(t, err, "gs://bucket/missing")
	require.ErrorContains(t, s.Write(t.Context(), nil, "1", ""), "gs://bucket/missing")
	_, err = newGCS(t.Context(), "", "", option.WithAuthCredentialsJSON(option.ServiceAccount, []byte("{")))
	require.Error(t, err)
}

// hookTransport calls between once, before the next upload.
type hookTransport struct {
	next    http.RoundTripper
	between func()
}

func (h *hookTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if h.between != nil && req.Method == http.MethodPost {
		hook := h.between
		h.between = nil
		hook()
	}
	resp, err := h.next.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("fake GCS: %w", err)
	}
	return resp, nil
}
