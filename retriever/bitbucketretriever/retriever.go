package bitbucketretriever

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/internal"
	"github.com/thomaspoignant/go-feature-flag/retriever"
	"github.com/thomaspoignant/go-feature-flag/retriever/shared"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
)

// rateLimitPause is the time without any call to Bitbucket after it refused one because of the rate limit.
// Bitbucket Cloud does not tell when to retry: the limit is a number of requests over a rolling hour, so the longer
// the pause, the more requests are available again.
// https://support.atlassian.com/bitbucket-cloud/docs/api-request-limits/
const rateLimitPause = 5 * time.Minute

// Retriever is the interface to fetch the flags from Bitbucket.
type Retriever struct {
	RepositorySlug string
	FilePath       string
	Branch         string
	BitBucketToken string
	BaseURL        string
	Timeout        time.Duration
	httpClient     internal.HTTPClient
	logger         *fflog.FFLogger

	// mu guards the rate limit fields: a forced refresh can run at the same time as the polling.
	mu               sync.Mutex
	rateLimitedUntil time.Time
	nearRateLimit    bool
}

// Init keeps the logger used to warn when the rate limit is close.
func (r *Retriever) Init(_ context.Context, logger *fflog.FFLogger) error {
	r.logger = logger
	return nil
}

// Status is always ready: this retriever has nothing to connect to before calling Retrieve.
func (r *Retriever) Status() retriever.Status {
	return retriever.RetrieverReady
}

// Shutdown has nothing to release.
func (r *Retriever) Shutdown(_ context.Context) error {
	return nil
}

// Retrieve get the content of the file from the Bitbucket API
func (r *Retriever) Retrieve(ctx context.Context) ([]byte, error) {
	if r.FilePath == "" {
		return nil, fmt.Errorf("filePath is required")
	}
	if r.RepositorySlug == "" {
		return nil, fmt.Errorf("repositorySlug is required")
	}

	header := http.Header{}
	header.Add("Accept", "application/json")

	branch := r.Branch
	if branch == "" {
		branch = "main"
	}

	if r.BitBucketToken != "" {
		header.Add("Authorization", fmt.Sprintf("Bearer %s", r.BitBucketToken))
	}

	if err := r.checkRateLimit(); err != nil {
		return nil, err
	}

	if r.BaseURL == "" {
		r.BaseURL = "https://api.bitbucket.org"
	}

	URL := fmt.Sprintf(
		"%s/2.0/repositories/%s/src/%s/%s",
		r.BaseURL,
		r.RepositorySlug,
		branch,
		r.FilePath)

	resp, err := shared.CallHTTPAPI(ctx, URL, http.MethodGet, "", r.Timeout, header, r.httpClient)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	r.updateRateLimit(resp)

	if resp.StatusCode > 399 {
		return nil, fmt.Errorf("request to Bitbucket failed with code %d", resp.StatusCode)
	}

	return internal.ReadHTTPBody(resp.Body)
}

// SetHTTPClient set the HTTP client to use for the API call if you don't want to use the default one
func (r *Retriever) SetHTTPClient(client internal.HTTPClient) {
	r.httpClient = client
}

// checkRateLimit returns an error if Bitbucket refused a call less than rateLimitPause ago.
func (r *Retriever) checkRateLimit() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Now().Before(r.rateLimitedUntil) {
		return fmt.Errorf("rate limit exceeded. Next call will be after %s", r.rateLimitedUntil.Format(time.RFC3339))
	}
	return nil
}

// updateRateLimit pauses the calls when Bitbucket refuses one because of the rate limit, and warns when less than
// 20% of the requests remain.
func (r *Retriever) updateRateLimit(resp *http.Response) {
	// The header is not sent for all the requests, a missing header is the same as false.
	nearLimit, _ := strconv.ParseBool(resp.Header.Get("X-RateLimit-NearLimit"))

	r.mu.Lock()
	defer r.mu.Unlock()
	if resp.StatusCode == http.StatusTooManyRequests {
		r.rateLimitedUntil = time.Now().Add(rateLimitPause)
	}
	if nearLimit && !r.nearRateLimit {
		r.logger.Warn("Less than 20% of the Bitbucket API requests remain, increase the polling interval "+
			"to avoid reaching the rate limit", slog.String("repositorySlug", r.RepositorySlug))
	}
	r.nearRateLimit = nearLimit
}
