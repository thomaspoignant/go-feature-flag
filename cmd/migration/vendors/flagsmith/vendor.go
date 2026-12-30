// Package flagsmith lets Flagsmith SDKs talk to this service. The format of the documents and the bucketing follow the
// public documentation and the open source SDKs; nothing here depends on Flagsmith packages.
//
// The evaluators of Flagsmith do not agree on everything, so two sets of answers exist here:
//   - the ones of its Python core (flagsmith-flag-engine), which its server runs. They are sent to the SDKs in remote
//     evaluation: browsers, mobile applications, and server SDKs by default;
//   - the ones of the Go SDK, which has its own core (see EngineGo). They are only used to compare.
//
// An SDK in local evaluation gets the environment document and keeps using its own core, whatever the language.
package flagsmith

import (
	"context"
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
const Name = "flagsmith"

// Vendor implements vendors.Vendor.
type Vendor struct{}

var _ vendors.Vendor = Vendor{}

// Name implements vendors.Vendor.
func (Vendor) Name() string { return Name }

// Dialect implements vendors.Vendor.
func (Vendor) Dialect() engine.Dialect { return dialect{} }

const (
	defaultURL  = "https://api.flagsmith.com"
	keyHeader   = "X-Environment-Key"
	maxDocument = 1 << 30
	maxPages    = 100_000
)

// Fetch implements vendors.Vendor. It needs the server key (ser.xxx) of each environment, or an API key of the
// organisation and the id of the project: the environments and their server keys are then listed.
func (Vendor) Fetch(ctx context.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	if len(o.Snapshot) > 0 {
		return []vendors.Environment{{Project: o.Project, Name: "snapshot", Raw: o.Snapshot}}, nil
	}
	c := client{http: o.Client, base: apiBase(o.URL)}
	if c.http == nil {
		c.http = &http.Client{Timeout: time.Minute}
	}
	type target struct{ name, key string }
	var targets []target
	for _, k := range o.Keys {
		name, key, ok := strings.Cut(k, "=")
		if !ok {
			name, key = "", k
		}
		if !strings.HasPrefix(key, "ser.") {
			return nil, errors.New(`flag definitions need a server-side key, which starts with "ser."`)
		}
		targets = append(targets, target{name, key})
	}
	if len(targets) == 0 {
		if o.Token == "" || o.Project == "" {
			return nil, errors.New("give the server-side key of each environment, or an organisation API key and a project id")
		}
		envs, err := c.environments(ctx, o.Token, o.Project)
		if err != nil {
			return nil, fmt.Errorf("list of environments: %w", err)
		}
		for name, key := range envs {
			targets = append(targets, target{name, key})
		}
	}
	out := make([]vendors.Environment, 0, len(targets))
	for i, t := range targets {
		raw, name, err := c.document(ctx, t.key)
		if t.name == "" {
			t.name = name
		}
		if t.name == "" {
			t.name = fmt.Sprintf("environment-%d", i+1)
		}
		if err != nil {
			return nil, fmt.Errorf("environment %q: %w", t.name, err)
		}
		out = append(out, vendors.Environment{Project: o.Project, Name: t.name, Raw: raw})
	}
	return out, nil
}

// apiBase accepts the two forms of URL found in the documentation of the SDKs, with and without /api/v1/.
func apiBase(custom string) string {
	if custom == "" {
		custom = defaultURL
	}
	return strings.TrimSuffix(strings.TrimSuffix(custom, "/"), "/api/v1") + "/api/v1/"
}

type client struct {
	http *http.Client
	base string
}

// document downloads an environment. Flagsmith splits the identity overrides over several pages when there are many.
func (c client) document(ctx context.Context, key string) (raw []byte, name string, err error) {
	var first map[string]json.RawMessage
	var identities []json.RawMessage
	page := ""
	for n := 0; ; n++ {
		u := c.base + "environment-document/"
		if page != "" {
			u += "?page_id=" + url.QueryEscape(page)
		}
		data, header, err := c.get(ctx, u, keyHeader, key)
		if err != nil {
			return nil, "", err
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, "", err
		}
		var list []json.RawMessage
		if doc["identity_overrides"] != nil {
			if err := json.Unmarshal(doc["identity_overrides"], &list); err != nil {
				return nil, "", err
			}
		}
		identities = append(identities, list...)
		next := nextPage(header.Get("Link"))
		if first == nil {
			first, raw = doc, data
			_ = json.Unmarshal(doc["name"], &name) // without a name, a number is used
			if next == "" {
				return raw, name, nil
			}
		}
		if next == "" {
			break
		}
		if next == page || n > maxPages {
			return nil, "", errors.New("the pages of the document never end")
		}
		page = next
	}
	if first["identity_overrides"], err = json.Marshal(identities); err != nil {
		return nil, "", err
	}
	raw, err = json.Marshal(first)
	return raw, name, err
}

// nextPage reads the header Link: </api/v1/environment-document/?page_id=xxx>; rel="next".
func nextPage(link string) string {
	target, _, ok := strings.Cut(strings.TrimPrefix(link, "<"), ">")
	if !ok {
		return ""
	}
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	return u.Query().Get("page_id")
}

// environments lists the environments of a project with one of their server-side keys.
func (c client) environments(ctx context.Context, token, project string) (map[string]string, error) {
	var envs struct {
		Results []struct {
			Name   string `json:"name"`
			APIKey string `json:"api_key"`
		} `json:"results"`
	}
	err := c.list(ctx, "environments/?project="+url.QueryEscape(project), token, &envs, &envs.Results)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range envs.Results {
		var keys []struct {
			Key       string     `json:"key"`
			Active    *bool      `json:"active"`
			ExpiresAt *time.Time `json:"expires_at"`
		}
		if err := c.list(ctx, "environments/"+url.PathEscape(e.APIKey)+"/api-keys/", token, nil, &keys); err != nil {
			return nil, fmt.Errorf("server-side keys of %q: %w", e.Name, err)
		}
		for _, k := range keys {
			if (k.Active == nil || *k.Active) && (k.ExpiresAt == nil || k.ExpiresAt.After(time.Now())) {
				out[e.Name] = k.Key
				break
			}
		}
		if out[e.Name] == "" {
			return nil, fmt.Errorf("the environment %q has no active server-side key, create one in its settings", e.Name)
		}
	}
	return out, nil
}

// list reads a list, given directly or in the field "results" of page.
func (c client) list(ctx context.Context, path, token string, page, list any) error {
	data, _, err := c.get(ctx, c.base+path, "Authorization", "Api-Key "+token)
	if err != nil {
		return err
	}
	if page != nil && len(data) > 0 && strings.HasPrefix(strings.TrimSpace(string(data[:min(len(data), 64)])), "{") {
		return json.Unmarshal(data, page)
	}
	return json.Unmarshal(data, list)
}

func (c client) get(ctx context.Context, u, header, value string) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set(header, value)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("the server of Flagsmith answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument))
	return data, resp.Header, err
}
