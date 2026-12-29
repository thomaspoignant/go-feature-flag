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

	// mu guards the fields below: a forced refresh can run at the same time as the polling.
	mu               sync.Mutex
	logger           *fflog.FFLogger
	status           retriever.Status
	rateLimitedUntil time.Time
	nearRateLimit    bool
}

// Init keeps the logger used to warn when the rate limit is close, and sets the status as ready.
func (r *Retriever) Init(_ context.Context, logger *fflog.FFLogger) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logger = logger
	r.status = retriever.RetrieverReady
	return nil
}

// Status is the function returning the internal state of the retriever.
func (r *Retriever) Status() retriever.Status {
	if r == nil {
		return retriever.RetrieverNotReady
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status == "" {
		return retriever.RetrieverNotReady
	}
	return r.status
}

// Shutdown sets the status as not ready and forgets the rate limit, so that the retriever starts clean if it is
// initialized again.
func (r *Retriever) Shutdown(_ context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = retriever.RetrieverNotReady
	r.rateLimitedUntil = time.Time{}
	r.nearRateLimit = false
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
