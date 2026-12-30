// Package flipt lets Flipt SDKs talk to this service. The format of the documents and the bucketing follow the public
// documentation, the open source client SDKs (MIT) and the answers of the official evaluators; nothing here depends on
// Flipt packages.
//
// The two evaluators of Flipt do not agree on everything, so two sets of answers exist here:
//   - the ones of its server, for the SDKs that call the evaluation API (/evaluate/v1);
//   - the ones of the engine inside the SDKs that evaluate locally (see EngineClient). They are only used to compare:
//     these SDKs get the snapshot and keep using their own engine.
//
// An environment served here is one namespace of Flipt.
package flipt

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Name of the vendor in configurations and flag files.
const Name = "flipt"

// Vendor implements vendors.Vendor.
type Vendor struct{}

var _ vendors.Vendor = Vendor{}

// Name implements vendors.Vendor.
func (Vendor) Name() string { return Name }

// Dialect implements vendors.Vendor.
func (Vendor) Dialect() engine.Dialect { return dialect{} }

const (
	defaultURL       = "http://localhost:8080"
	defaultNamespace = "default"

	environmentHeader = "X-Flipt-Environment"
	versionHeader     = "X-Flipt-Accept-Server-Version"
	// serverVersion is the format of snapshot asked for: the first one with default variants.
	serverVersion = "1.47.0"
	snapshotPath  = "/internal/v1/evaluation/snapshot/namespace/"

	maxDocument = 1 << 30
	maxPages    = 100_000
)

// Fetch implements vendors.Vendor. An environment is a namespace. They are, in this order: the names of the keys
// (namespace=token), the project, or every namespace the token can list. With Flipt v2, the project can be written
// environment/namespace.
func (Vendor) Fetch(ctx context.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	if len(o.Snapshot) > 0 {
		raw, err := withVersion(o.Snapshot, o.Version)
		return []vendors.Environment{{Project: o.Project, Name: "snapshot", Raw: raw}}, err
	}
	c := client{http: o.Client, base: strings.TrimSuffix(o.URL, "/")}
	if c.http == nil {
		c.http = &http.Client{Timeout: time.Minute}
	}
	if c.base == "" {
		c.base = defaultURL
	}
	type target struct{ namespace, token string }
	var targets []target
	namespace := o.Project
	if environment, rest, ok := strings.Cut(o.Project, "/"); ok {
		c.environment, namespace = environment, rest
	}
	for _, k := range o.Keys {
		// A token can end with "=".
		if ns, token, ok := strings.Cut(k, "="); ok && token != "" {
			targets = append(targets, target{ns, token})
		} else if namespace != "" {
			targets = append(targets, target{namespace, k})
		} else {
			return nil, errors.New("write the keys as namespace=token, or give the namespace as project")
		}
	}
	if len(targets) == 0 && namespace != "" {
		targets = append(targets, target{namespace, o.Token})
	}
	if len(targets) == 0 {
		list, err := c.namespaces(ctx, o.Token)
		if err != nil {
			return nil, fmt.Errorf("list of namespaces: %w (the project can be used to give one namespace)", err)
		}
		for _, ns := range list {
			targets = append(targets, target{ns, o.Token})
		}
	}
	out := make([]vendors.Environment, 0, len(targets))
	for _, t := range targets {
		version := o.Version
		if version == "" {
			var err error
			if version, err = c.version(ctx, t.token); err != nil {
				return nil, fmt.Errorf("version of the server: %w", err)
			}
		}
		raw, err := c.get(ctx, snapshotPath+url.PathEscape(t.namespace), t.token)
		if err != nil {
			return nil, fmt.Errorf("namespace %q: %w", t.namespace, err)
		}
		if raw, err = withVersion(raw, version); err != nil {
			return nil, err
		}
		out = append(out, vendors.Environment{Project: c.environment, Name: t.namespace, Raw: raw})
	}
	return out, nil
}

type client struct {
	http        *http.Client
	base        string
	environment string
}

func (c client) namespaces(ctx context.Context, token string) ([]string, error) {
	var out []string
	page := ""
	for range maxPages {
		path := "/api/v1/namespaces"
		if page != "" {
			path += "?pageToken=" + url.QueryEscape(page)
		}
		data, err := c.get(ctx, path, token)
		var refused *statusError
		if page == "" && errors.As(err, &refused) && refused.code == http.StatusNotFound {
			return c.namespaces2(ctx, token)
		}
		if err != nil {
			return nil, err
		}
		var list struct {
			Namespaces []struct {
				Key string `json:"key"`
			} `json:"namespaces"`
			Next string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, err
		}
		for _, ns := range list.Namespaces {
			out = append(out, ns.Key)
		}
		if list.Next == "" {
			if len(out) == 0 {
				return nil, errors.New("there is none")
			}
			return out, nil
		}
		if list.Next == page {
			break
		}
		page = list.Next
	}
	return nil, errors.New("the list never ends")
}

// namespaces2 is namespaces for Flipt 2.
func (c client) namespaces2(ctx context.Context, token string) ([]string, error) {
	environment := url.PathEscape(cmp.Or(c.environment, defaultNamespace))
	data, err := c.get(ctx, "/api/v2/environments/"+environment+"/namespaces", token)
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Key string `json:"key"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	if len(list.Items) == 0 {
		return nil, errors.New("there is none")
	}
	out := make([]string, len(list.Items))
	for i, ns := range list.Items {
		out[i] = ns.Key
	}
	return out, nil
}

// version is empty when the server does not say it.
func (c client) version(ctx context.Context, token string) (string, error) {
	data, err := c.get(ctx, "/meta/info", token)
	var refused *statusError
	switch {
	case errors.As(err, &refused) && slices.Contains(
		[]int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}, refused.code):
		return "", nil
	case err != nil:
		return "", err
	}
	return versionOf(data), nil
}

type statusError struct {
	code   int
	status string
}

func (e *statusError) Error() string { return "the server of Flipt answered " + e.status }

func (c client) get(ctx context.Context, path, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if c.environment != "" {
		req.Header.Set(environmentHeader, c.environment)
	}
	req.Header.Set(versionHeader, serverVersion)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{resp.StatusCode, resp.Status}
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxDocument))
}
