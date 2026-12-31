package store

import (
	"context"
	"crypto/sha1" //nolint:gosec // the identifiers of git are SHA-1 hashes
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/internal"
	"github.com/thomaspoignant/go-feature-flag/retriever/githubretriever"
	"github.com/thomaspoignant/go-feature-flag/retriever/shared"
)

// githubStore is a file of a GitHub repository. The revision is the hash of the git blob, each write is a commit. The
// token or the GitHub App needs the permission to write the contents, on a branch that accepts direct commits.
type githubStore struct {
	retriever *githubretriever.Retriever
	recorder  *requestRecorder
	branch    string
	timeout   time.Duration
	mu        sync.Mutex
}

func newGitHub(conf retrieverconf.RetrieverConf, timeout time.Duration) guard.Store {
	token := conf.AuthToken
	if token == "" {
		token = conf.GithubToken //nolint:staticcheck // still accepted by the retriever
	}
	branch := conf.Branch
	if branch == "" {
		branch = retrieverconf.DefaultRetrieverConfig.GitBranch
	}
	s := &githubStore{
		retriever: &githubretriever.Retriever{
			RepositorySlug: conf.RepositorySlug, Branch: branch, FilePath: conf.Path, GithubToken: token,
			BaseURL: conf.BaseURL, Timeout: timeout, AppID: conf.GitHubAppID,
			InstallationID: conf.GitHubInstallationID, PrivateKey: conf.GitHubAppPrivateKey,
			PrivateKeyFile: conf.GitHubAppPrivateKeyFile,
		},
		recorder: &requestRecorder{client: internal.HTTPClientWithTimeout(timeout)},
		branch:   branch,
		timeout:  timeout,
	}
	s.retriever.SetHTTPClient(s.recorder)
	return s
}

// requestRecorder keeps the last request that read the file. A write goes to the same URL with the same credentials,
// so the retriever stays the only one to deal with the tokens of the GitHub Apps.
type requestRecorder struct {
	client internal.HTTPClient
	url    *url.URL
	header http.Header
}

func (r *requestRecorder) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		r.url, r.header = req.URL, req.Header.Clone()
	}
	return r.client.Do(req)
}

func (s *githubStore) Read(ctx context.Context) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read(ctx)
}

func (s *githubStore) read(ctx context.Context) ([]byte, string, error) {
	content, err := s.retriever.Retrieve(ctx)
	if err != nil {
		return nil, "", err
	}
	return content, blobHash(content), nil
}

// blobHash is the name of a content in git.
func blobHash(content []byte) string {
	h := sha1.New() //nolint:gosec // the identifiers of git are SHA-1 hashes
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(content))
	_, _ = h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

type githubCommit struct {
	Message string `json:"message"`
	Content []byte `json:"content"` // encoded in base64
	SHA     string `json:"sha"`
	Branch  string `json:"branch"`
}

func (s *githubStore) Write(ctx context.Context, content []byte, revision, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Reading first gives a valid token, and avoids a request that would fail.
	_, current, err := s.read(ctx)
	if err != nil {
		return err
	}
	if current != revision {
		return guard.ErrConflict
	}
	if content == nil {
		content = []byte{} // null is not accepted
	}
	body, err := json.Marshal(githubCommit{Message: message, Content: content, SHA: revision, Branch: s.branch})
	if err != nil {
		return err
	}
	target := *s.recorder.url
	target.RawQuery = ""
	header := s.recorder.header
	header.Set("Accept", "application/vnd.github+json")
	header.Set("Content-Type", "application/json")
	resp, err := shared.CallHTTPAPI(ctx, target.String(), http.MethodPut, string(body), s.timeout, header, s.recorder)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return githubResult(resp)
}

func githubResult(resp *http.Response) error {
	switch {
	case resp.StatusCode < http.StatusMultipleChoices:
		return nil
	case resp.StatusCode == http.StatusConflict:
		return guard.ErrConflict
	}
	var body struct {
		Message string `json:"message"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body) // only to explain the error
	reason := strings.TrimSpace(body.Message)
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
		reason += " (is the token allowed to write the contents of the repository?)"
	}
	return errors.New(strings.TrimSpace(fmt.Sprintf("GitHub refused the commit with code %d: %s", resp.StatusCode, reason)))
}
