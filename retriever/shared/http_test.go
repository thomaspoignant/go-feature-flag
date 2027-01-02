package shared_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/retriever"
	"github.com/thomaspoignant/go-feature-flag/retriever/bitbucketretriever"
	"github.com/thomaspoignant/go-feature-flag/retriever/githubretriever"
	"github.com/thomaspoignant/go-feature-flag/retriever/gitlabretriever"
	"github.com/thomaspoignant/go-feature-flag/retriever/httpretriever"
)

func TestRetrieverErrorsOmitURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Original-URL", r.RequestURI)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	base := strings.Replace(srv.URL, "://", "://SECRET-user:SECRET-pass@", 1) + "/SECRET-path"
	for _, tt := range []struct {
		name string
		url  string
		want string
	}{
		{"status", base + "?token=SECRET-query", "403"},
		{"parse", base + "/%zz", "invalid"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for name, r := range map[string]retriever.Retriever{
				"http":      &httpretriever.Retriever{URL: tt.url},
				"github":    &githubretriever.Retriever{BaseURL: tt.url, RepositorySlug: "org/repo", FilePath: "flags.yaml"},
				"gitlab":    &gitlabretriever.Retriever{BaseURL: tt.url, RepositorySlug: "org/repo", FilePath: "flags.yaml"},
				"bitbucket": &bitbucketretriever.Retriever{BaseURL: tt.url, RepositorySlug: "org/repo", FilePath: "flags.yaml"},
			} {
				t.Run(name, func(t *testing.T) {
					_, err := r.Retrieve(context.Background())
					require.ErrorContains(t, err, tt.want)
					assert.NotContains(t, err.Error(), "SECRET")
				})
			}
		})
	}
}

func TestRetrieverRedirectErrorOmitsURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/SECRET-redirect/%zz")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	r := &httpretriever.Retriever{URL: srv.URL + "/SECRET-path"}
	_, err := r.Retrieve(context.Background())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "SECRET")
}

type failingBodyClient struct{}

func (failingBodyClient) Do(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(iotest.ErrReader(errors.New("failed reading " + req.URL.String()))),
	}, nil
}

func TestRetrieverBodyErrorOmitsURL(t *testing.T) {
	r := &httpretriever.Retriever{URL: "https://example.com/SECRET"}
	r.SetHTTPClient(failingBodyClient{})
	_, err := r.Retrieve(context.Background())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "SECRET")
}

func TestMissingRepositoryFieldOmitsOtherValues(t *testing.T) {
	for _, tt := range []struct {
		path, slug, missing string
	}{
		{"SECRET", "", "repositorySlug"},
		{"", "SECRET", "filePath"},
	} {
		t.Run(tt.missing, func(t *testing.T) {
			for _, r := range []retriever.Retriever{
				&githubretriever.Retriever{RepositorySlug: tt.slug, FilePath: tt.path},
				&gitlabretriever.Retriever{RepositorySlug: tt.slug, FilePath: tt.path},
				&bitbucketretriever.Retriever{RepositorySlug: tt.slug, FilePath: tt.path},
			} {
				_, err := r.Retrieve(context.Background())
				require.EqualError(t, err, tt.missing+" is required")
			}
		})
	}
}
