package bitbucketretriever_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/retriever"
	"github.com/thomaspoignant/go-feature-flag/retriever/bitbucketretriever"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
)

var _ retriever.InitializableRetriever = (*bitbucketretriever.Retriever)(nil)

// bitbucketAPI answers with the only rate limit headers documented by Bitbucket Cloud:
// https://support.atlassian.com/bitbucket-cloud/docs/api-request-limits/
type bitbucketAPI struct {
	statusCode int
	nearLimit  string
	calls      int
}

func (b *bitbucketAPI) Do(_ *http.Request) (*http.Response, error) {
	b.calls++
	header := http.Header{}
	header.Set("X-RateLimit-Limit", "1000")
	header.Set("X-RateLimit-Resource", "api")
	if b.nearLimit != "" {
		header.Set("X-RateLimit-NearLimit", b.nearLimit)
	}
	return &http.Response{
		StatusCode: b.statusCode,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(sampleText())),
	}, nil
}

func newRetriever(api *bitbucketAPI) *bitbucketretriever.Retriever {
	r := &bitbucketretriever.Retriever{RepositorySlug: "gofeatureflag/config-repo", FilePath: "flags.yaml"}
	r.SetHTTPClient(api)
	return r
}

func TestRetriever_StopsCallingBitbucketWhenRateLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &bitbucketAPI{statusCode: http.StatusTooManyRequests}
		r := newRetriever(api)

		_, err := r.Retrieve(t.Context())
		require.EqualError(t, err, "request to Bitbucket failed with code 429")
		require.Equal(t, 1, api.calls)

		api.statusCode = http.StatusOK
		time.Sleep(5*time.Minute - time.Second)
		_, err = r.Retrieve(t.Context())
		require.ErrorContains(t, err, "rate limit exceeded. Next call will be after")
		require.Equal(t, 1, api.calls, "Bitbucket must not be called during the pause")

		time.Sleep(time.Second)
		got, err := r.Retrieve(t.Context())
		require.NoError(t, err)
		assert.Equal(t, sampleText(), string(got))
		assert.Equal(t, 2, api.calls)
	})
}

func TestRetriever_CanBeUsedAgainAfterShutdown(t *testing.T) {
	tests := []struct {
		name            string
		firstStatusCode int
		wantFirstErr    assert.ErrorAssertionFunc
	}{
		{name: "after a successful call", firstStatusCode: http.StatusOK, wantFirstErr: assert.NoError},
		{name: "during a rate limit pause", firstStatusCode: http.StatusTooManyRequests, wantFirstErr: assert.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := &bytes.Buffer{}
			logger := &fflog.FFLogger{LeveledLogger: slog.New(slog.NewTextHandler(logs, nil))}
			api := &bitbucketAPI{statusCode: tt.firstStatusCode, nearLimit: "true"}
			r := newRetriever(api)
			assert.Equal(t, retriever.RetrieverNotReady, r.Status())

			require.NoError(t, r.Init(t.Context(), logger))
			assert.Equal(t, retriever.RetrieverReady, r.Status())
			_, err := r.Retrieve(t.Context())
			tt.wantFirstErr(t, err)

			require.NoError(t, r.Shutdown(t.Context()))
			assert.Equal(t, retriever.RetrieverNotReady, r.Status())

			api.statusCode = http.StatusOK
			require.NoError(t, r.Init(t.Context(), logger))
			assert.Equal(t, retriever.RetrieverReady, r.Status())
			_, err = r.Retrieve(t.Context())
			require.NoError(t, err)
			assert.Equal(t, 2, api.calls)
			assert.Equal(t, 2, strings.Count(logs.String(), "level=WARN"), "the warning starts again after a restart")
		})
	}
}

func TestRetriever_KeepsCallingBitbucketAfterOtherErrors(t *testing.T) {
	api := &bitbucketAPI{statusCode: http.StatusInternalServerError}
	r := newRetriever(api)
	for range 2 {
		_, err := r.Retrieve(t.Context())
		require.EqualError(t, err, "request to Bitbucket failed with code 500")
	}
	assert.Equal(t, 2, api.calls)
}

func TestRetriever_WarnsWhenCloseToTheRateLimit(t *testing.T) {
	tests := []struct {
		name string
		// nearLimit is the value of the X-RateLimit-NearLimit header of each call, empty when it is not sent.
		nearLimit    []string
		wantWarnings int
	}{
		{name: "header never sent", nearLimit: []string{"", ""}, wantWarnings: 0},
		{name: "not close to the limit", nearLimit: []string{"false", "false"}, wantWarnings: 0},
		{name: "warns once while close to the limit", nearLimit: []string{"false", "true", "true"}, wantWarnings: 1},
		{name: "warns again after a recovery", nearLimit: []string{"true", "false", "true"}, wantWarnings: 2},
		{name: "a missing header is a recovery", nearLimit: []string{"true", "", "true"}, wantWarnings: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := &bytes.Buffer{}
			api := &bitbucketAPI{statusCode: http.StatusOK}
			r := newRetriever(api)
			require.NoError(t, r.Init(t.Context(), &fflog.FFLogger{LeveledLogger: slog.New(slog.NewTextHandler(logs, nil))}))
			assert.Equal(t, retriever.RetrieverReady, r.Status())

			for _, nearLimit := range tt.nearLimit {
				api.nearLimit = nearLimit
				_, err := r.Retrieve(t.Context())
				require.NoError(t, err, "being close to the limit must not stop the calls")
			}
			assert.Equal(t, tt.wantWarnings, strings.Count(logs.String(), "level=WARN"), logs.String())
			assert.Equal(t, len(tt.nearLimit), api.calls)
			require.NoError(t, r.Shutdown(t.Context()))
		})
	}

	t.Run("without Init there is no logger", func(t *testing.T) {
		_, err := newRetriever(&bitbucketAPI{statusCode: http.StatusOK, nearLimit: "true"}).Retrieve(t.Context())
		require.NoError(t, err)
	})
}
