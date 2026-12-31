// Package configcat lets ConfigCat SDKs talk to this service. The format of the document and the bucketing follow the
// public documentation and the open source SDKs; nothing here depends on ConfigCat packages.
//
// What the Go SDK does not read, but another one does, is kept in the flag file and sent back: every SDK gets the same
// answers as with ConfigCat. This service itself answers like the Go SDK. The JS SDK is different on these points,
// whatever server it uses:
//   - a custom attribute that is an empty text is missing for the conditions, the Go SDK compares it;
//   - a boolean custom attribute is compared as "true" or "false", the Go SDK ignores the condition;
//   - percentages that do not add up to 100, a rule that serves nothing and a value of the wrong type are errors, the
//     Go SDK goes on with the next rule or serves the value;
//   - with a cycle of prerequisites, the rules before the one in the cycle still work;
//   - an attribute that is an object, or a list with something else than texts, is compared as its JSON text, the Go
//     SDK ignores the condition;
//   - a list given as a JSON text is refused when it contains null, the Go SDK reads an empty text;
//   - a "not in segment" condition, when a condition of the segment meets an invalid version: only
//     one of the SDKs matches;
//   - numbers of more than 15 digits, or below 0.0001, are not written the same way when they are compared as text or
//     used for bucketing;
//   - "0x10", "1_0", "inf", "nan" and "1e400" are not numbers the same way;
//   - versions are limited to 2^53 and to 256 characters, and can start with "v";
//   - with an empty email or country, the percentage options use the empty text, the Go SDK ignores them. With an empty
//     name of attribute, they are ignored, the Go SDK uses the identifier;
//   - a comparator that does not exist and a whole number above 2^53 are errors, the latter for the whole document.
//
// The SDKs of the previous generations read config_v5.json or config_v4.json, made from the same flags: see older.go.
// What they cannot express is left out of these documents, with a warning at import. The Go SDK 5 also takes "is one
// of" for true when a value of the list only contains the attribute: this comes from this SDK, whatever server it uses.
package configcat

import (
	"context"
	"encoding/base64"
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
const Name = "configcat"

// Vendor implements vendors.Vendor.
type Vendor struct{}

var _ vendors.Vendor = Vendor{}

// Name implements vendors.Vendor.
func (Vendor) Name() string { return Name }

// Dialect implements vendors.Vendor.
func (Vendor) Dialect() engine.Dialect { return dialect{} }

const (
	defaultAPI = "https://api.configcat.com"
	defaultCDN = "https://cdn-global.configcat.com"
	// maxDocument bounds what is read from ConfigCat.
	maxDocument = 256 << 20
	// maxRedirects is the limit of the SDKs.
	maxRedirects = 3
)

// Fetch implements vendors.Vendor. It needs SDK keys (one per config and environment), or credentials of the Public
// Management API as "user:password" and a product ID: the configs, environments and SDK keys are then listed.
func (Vendor) Fetch(ctx context.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	if o.Client == nil {
		o.Client = &http.Client{Timeout: time.Minute}
	}
	targets := make([]target, 0, len(o.Keys))
	cdn, custom := strings.TrimSuffix(o.URL, "/"), o.URL != ""
	for i, k := range o.Keys {
		// The key itself contains no "=".
		name, key, ok := strings.Cut(k, "=")
		if !ok {
			name, key = fmt.Sprintf("environment-%d", i+1), k
		}
		targets = append(targets, target{name, key})
	}
	if len(targets) == 0 {
		if o.Token == "" || o.Project == "" {
			return nil, errors.New("give the SDK key of each environment, or API credentials (user:password) and a product ID")
		}
		var err error
		if targets, err = listKeys(ctx, o); err != nil {
			return nil, err
		}
		// The custom URL is then the one of the API.
		cdn, custom = "", false
	}
	if cdn == "" {
		cdn = defaultCDN
	}
	out := make([]vendors.Environment, 0, len(targets))
	for _, t := range targets {
		raw, err := download(ctx, o.Client, cdn, custom, t.key)
		if err != nil {
			return nil, fmt.Errorf("environment %q: %w", t.name, err)
		}
		out = append(out, vendors.Environment{Project: o.Project, Name: t.name, Raw: raw})
	}
	return out, nil
}

type target struct{ name, key string }

// download follows the redirections written in the document, which depend on where the data is stored.
func download(ctx context.Context, client *http.Client, base string, custom bool, key string) ([]byte, error) {
	const should, force = 1, 2
	for range maxRedirects {
		raw, err := get(ctx, client, base+pathPrefix+key+pathSuffix, "")
		if err != nil {
			return nil, err
		}
		var c struct {
			Preferences nativePreferences `json:"p"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, fmt.Errorf("invalid document: %w", err)
		}
		p := c.Preferences
		if p.url() == "" || p.url() == base || p.Redirect == nil ||
			*p.Redirect != force && (custom || *p.Redirect != should) {
			return raw, nil
		}
		if !strings.HasPrefix(p.url(), "https://") {
			return nil, fmt.Errorf("redirected to %q, which is not secure", p.url())
		}
		base = strings.TrimSuffix(p.url(), "/")
	}
	return nil, errors.New("too many redirections")
}

func listKeys(ctx context.Context, o vendors.FetchOptions) ([]target, error) {
	api := defaultAPI
	if o.URL != "" {
		api = strings.TrimSuffix(o.URL, "/")
	}
	call := func(out any, format string, ids ...any) error {
		for i := range ids {
			ids[i] = url.PathEscape(fmt.Sprint(ids[i]))
		}
		raw, err := get(ctx, o.Client, api+fmt.Sprintf(format, ids...), o.Token)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	var configs []struct {
		ID   string `json:"configId"`
		Name string `json:"name"`
	}
	if err := call(&configs, "/v1/products/%s/configs", o.Project); err != nil {
		return nil, fmt.Errorf("list of configs: %w", err)
	}
	var environments []struct {
		ID   string `json:"environmentId"`
		Name string `json:"name"`
	}
	if err := call(&environments, "/v1/products/%s/environments", o.Project); err != nil {
		return nil, fmt.Errorf("list of environments: %w", err)
	}
	var out []target
	for _, c := range configs {
		for _, e := range environments {
			var keys struct {
				Primary string `json:"primary"`
			}
			if err := call(&keys, "/v1/configs/%s/environments/%s", c.ID, e.ID); err != nil {
				return nil, fmt.Errorf("SDK key of config %q, environment %q: %w", c.Name, e.Name, err)
			}
			if keys.Primary != "" {
				out = append(out, target{c.Name + " " + e.Name, keys.Primary})
			}
		}
	}
	return out, nil
}

// get never puts the URL in its errors: it contains the SDK key.
func get(ctx context.Context, client *http.Client, u, credentials string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, errors.New("invalid URL")
	}
	if credentials != "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	}
	resp, err := client.Do(req)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ConfigCat answered %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err == nil && len(raw) > maxDocument {
		err = errors.New("the document is too large")
	}
	return raw, err
}
