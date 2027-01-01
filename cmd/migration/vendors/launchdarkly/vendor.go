// Package launchdarkly lets LaunchDarkly SDKs talk to this service. The format of the documents and the bucketing
// follow the public documentation and the open source SDKs; nothing here depends on LaunchDarkly packages.
package launchdarkly

import (
	stdcontext "context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Name of the vendor in configurations and flag files.
const Name = "launchdarkly"

// Vendor implements vendors.Vendor.
type Vendor struct{}

var _ vendors.Vendor = Vendor{}

// Name implements vendors.Vendor.
func (Vendor) Name() string { return Name }

// Dialect implements vendors.Vendor.
func (Vendor) Dialect() engine.Dialect { return &dialect{} }

const (
	defaultURL = "https://app.launchdarkly.com"
	apiVersion = "20240415"
	// maxDocument bounds what is read from LaunchDarkly. Segments can be large.
	maxDocument = 1 << 30
)

// Fetch implements vendors.Vendor. It needs SDK keys (one per environment), or an API token that can read the project:
// the environments and their SDK keys are then listed with the REST API.
func (Vendor) Fetch(ctx stdcontext.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	if o.Client == nil {
		o.Client = &http.Client{Timeout: time.Minute}
	}
	api, sdk := hosts(o.URL)
	type target struct{ name, key string }
	var targets []target
	for i, k := range o.Keys {
		name, key, ok := strings.Cut(k, "=")
		if !ok {
			name, key = fmt.Sprintf("environment-%d", i+1), k
		}
		targets = append(targets, target{name, key})
	}
	if len(targets) == 0 {
		if o.Token == "" || o.Project == "" {
			return nil, errors.New("give the SDK key of each environment, or an API token and a project")
		}
		envs, err := listEnvironments(ctx, o, api)
		if err != nil {
			return nil, err
		}
		for _, e := range envs {
			if e.APIKey == "" || strings.Contains(e.APIKey, "*") {
				return nil, fmt.Errorf("the API token cannot read the SDK key of the environment %q: give it with --key", e.Key)
			}
			targets = append(targets, target{e.Key, e.APIKey})
		}
	}
	out := make([]vendors.Environment, 0, len(targets))
	for _, t := range targets {
		raw, err := get(ctx, o.Client, sdk+"/sdk/latest-all", t.key)
		if err != nil {
			return nil, fmt.Errorf("environment %q: %w", t.name, err)
		}
		out = append(out, vendors.Environment{Project: o.Project, Name: t.name, Raw: raw})
	}
	return out, nil
}

type restEnvironment struct {
	Key    string `json:"key"`
	APIKey string `json:"apiKey"`
}

// listEnvironments reads every page. totalCount and the links to the next page are optional in the description of the
// API, so the list only ends for sure with an empty page.
func listEnvironments(ctx stdcontext.Context, o vendors.FetchOptions, api string) ([]restEnvironment, error) {
	const pageSize = 50
	var all []restEnvironment
	seen := map[string]bool{}
	for offset := 0; ; {
		u := fmt.Sprintf("%s/api/v2/projects/%s/environments?limit=%d&offset=%d",
			api, url.PathEscape(o.Project), pageSize, offset)
		raw, err := get(ctx, o.Client, u, o.Token)
		if err != nil {
			return nil, fmt.Errorf("list of environments: %w", err)
		}
		var page struct {
			Items []restEnvironment `json:"items"`
			Total *int              `json:"totalCount"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("list of environments: %w", err)
		}
		before := len(all)
		for _, e := range page.Items {
			if !seen[e.Key] { // an environment created meanwhile moves the others
				seen[e.Key] = true
				all = append(all, e)
			}
		}
		offset += len(page.Items)
		if len(all) == before || (page.Total != nil && offset >= *page.Total) {
			return all, nil
		}
	}
}

// hosts gives the URLs of the REST API and of the SDK API. LaunchDarkly has them on two hosts of the same domain, for
// its commercial, European (app.eu.launchdarkly.com) and federal (app.launchdarkly.us) instances. Any other URL is
// used for both, like the one of a proxy.
func hosts(custom string) (api, sdk string) {
	custom = strings.TrimSuffix(custom, "/")
	if custom == "" {
		custom = defaultURL
	}
	for _, domain := range []string{"launchdarkly.com", "eu.launchdarkly.com", "launchdarkly.us"} {
		if custom == "https://app."+domain || custom == "https://sdk."+domain {
			return "https://app." + domain, "https://sdk." + domain
		}
	}
	return custom, custom
}

const (
	maxTries = 5
	maxWait  = 15 * time.Second
)

// get downloads a document. The REST API limits the number of requests per ten seconds.
func get(ctx stdcontext.Context, client *http.Client, u, key string) ([]byte, error) {
	for try := 1; ; try++ {
		data, wait, err := getOnce(ctx, client, u, key)
		if wait == 0 || try == maxTries {
			return data, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// getOnce returns how long to wait before another try, 0 when it would not help.
func getOnce(ctx stdcontext.Context, client *http.Client, u, key string) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", key)
	req.Header.Set("LD-API-Version", apiVersion)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("LaunchDarkly answered %s", resp.Status)
		if resp.StatusCode == http.StatusTooManyRequests {
			return nil, retryAfter(resp.Header, time.Now()), err
		}
		return nil, 0, err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument))
	return data, 0, err
}

func retryAfter(h http.Header, now time.Time) time.Duration {
	wait := time.Second
	if seconds, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
		wait = time.Duration(seconds) * time.Second
	} else if reset, err := strconv.ParseInt(h.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
		wait = time.UnixMilli(reset).Sub(now)
	}
	return min(max(wait, 10*time.Millisecond), maxWait)
}
