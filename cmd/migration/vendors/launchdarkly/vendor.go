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
func (Vendor) Dialect() engine.Dialect { return dialect{} }

const (
	defaultAPI = "https://app.launchdarkly.com"
	defaultSDK = "https://sdk.launchdarkly.com"
	// maxDocument bounds what is read from LaunchDarkly. Segments can be large.
	maxDocument = 1 << 30
)

// Fetch implements vendors.Vendor. It needs SDK keys (one per environment), or an API token that can read the project:
// the environments and their SDK keys are then listed with the REST API.
func (Vendor) Fetch(ctx stdcontext.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	if o.Client == nil {
		o.Client = &http.Client{Timeout: time.Minute}
	}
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
		envs, err := listEnvironments(ctx, o)
		if err != nil {
			return nil, err
		}
		for _, e := range envs {
			targets = append(targets, target{e.Key, e.APIKey})
		}
	}
	out := make([]vendors.Environment, 0, len(targets))
	for _, t := range targets {
		raw, err := get(ctx, o.Client, base(o.URL, defaultSDK)+"/sdk/latest-all", t.key)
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

func listEnvironments(ctx stdcontext.Context, o vendors.FetchOptions) ([]restEnvironment, error) {
	const pageSize = 50
	var all []restEnvironment
	for {
		u := fmt.Sprintf("%s/api/v2/projects/%s/environments?limit=%d&offset=%d",
			base(o.URL, defaultAPI), url.PathEscape(o.Project), pageSize, len(all))
		raw, err := get(ctx, o.Client, u, o.Token)
		if err != nil {
			return nil, fmt.Errorf("list of environments: %w", err)
		}
		var page struct {
			Items []restEnvironment `json:"items"`
			Total int               `json:"totalCount"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("list of environments: %w", err)
		}
		all = append(all, page.Items...)
		if len(page.Items) == 0 || len(all) >= page.Total {
			return all, nil
		}
	}
}

func base(custom, fallback string) string {
	if custom != "" {
		return strings.TrimSuffix(custom, "/")
	}
	return fallback
}

func get(ctx stdcontext.Context, client *http.Client, u, key string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", key)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LaunchDarkly answered %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxDocument))
}
