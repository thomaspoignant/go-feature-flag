package unleash

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	// maxDocument bounds what is read from an Unleash server.
	maxDocument = 1 << 30
	// clientSpec is the version of the protocol we understand. Without it, Unleash copies the segments in each flag.
	clientSpec       = "5.2.0"
	headerClientSpec = "Unleash-Client-Spec"
	pathFeatures     = "/api/client/features"
	apiSuffix        = "/api"
	// maxWait is the longest time between two attempts when the upstream is down.
	maxWait = 30 * time.Second
)

// Fetch implements vendors.Vendor. Each key is a server token (called client or backend token by Unleash), which gives
// access to one environment. A token given without a name uses the name written in the document.
func (Vendor) Fetch(ctx context.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	if len(o.Snapshot) > 0 {
		name, err := environmentName(o.Snapshot, "")
		if err != nil {
			return nil, err
		}
		return []vendors.Environment{{Project: o.Project, Name: name, Raw: o.Snapshot}}, nil
	}
	keys := o.Keys
	if len(keys) == 0 && o.Token != "" {
		keys = []string{o.Token}
	}
	if len(keys) == 0 {
		return nil, errors.New("give one backend (client) API token per environment, as name=token")
	}
	if o.URL == "" {
		return nil, errors.New("give the URL of the Unleash server, for example https://unleash.example.com/api")
	}
	out := make([]vendors.Environment, 0, len(keys))
	for i, k := range keys {
		name, token := splitKey(k)
		raw, _, err := download(ctx, o, token, "")
		if err == nil && name == "" {
			name, err = environmentName(raw, token)
		}
		if err != nil {
			// The token itself is a secret, the error must not contain it.
			return nil, fmt.Errorf("environment %d %q: %w", i+1, name, err)
		}
		out = append(out, vendors.Environment{Project: o.Project, Name: name, Raw: raw})
	}
	return out, nil
}

// splitKey reads name=token. A token looks like project:environment.secret, a name has no colon.
func splitKey(key string) (name, token string) {
	name, token, ok := strings.Cut(key, "=")
	if !ok || strings.Contains(name, ":") {
		return "", key
	}
	return name, token
}

func environmentName(raw []byte, token string) (string, error) {
	doc, err := parseDocument(raw)
	if err != nil {
		return "", err
	}
	if doc.Query != nil && doc.Query.Environment != "" {
		return doc.Query.Environment, nil
	}
	if _, rest, ok := strings.Cut(token, ":"); ok {
		if name, _, ok := strings.Cut(rest, "."); ok && name != "" {
			return name, nil
		}
	}
	return "default", nil
}

// baseURL accepts the URL of the server with or without the /api that the SDKs need.
func baseURL(u string) string {
	return strings.TrimSuffix(strings.TrimRight(u, "/"), apiSuffix)
}

// download returns the document of an environment, or nothing when it still is the version known.
func download(ctx context.Context, o vendors.FetchOptions, token, known string) (raw []byte, etag string, err error) {
	u := baseURL(o.URL) + pathFeatures
	if o.Project != "" {
		u += "?project=" + url.QueryEscape(o.Project)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", token)
	req.Header.Set(headerClientSpec, clientSpec)
	req.Header.Set("Unleash-Appname", "go-feature-flag-migration")
	if known != "" {
		req.Header.Set("If-None-Match", known)
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		return nil, known, nil
	case http.StatusUnauthorized:
		return nil, "", errors.New("the Unleash server does not know this API token (401)")
	case http.StatusForbidden:
		return nil, "", errors.New("the Unleash server refused this API token (403): a backend (client) token is needed, " +
			"not a frontend or admin one")
	default:
		return nil, "", fmt.Errorf("the Unleash server answered %s", resp.Status)
	}
	raw, err = io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err != nil {
		return nil, "", err
	}
	if len(raw) > maxDocument {
		return nil, "", fmt.Errorf("the document is larger than %d bytes", maxDocument)
	}
	// A proxy or a login page may answer 200 with something else.
	if _, err := parseDocument(raw); err != nil {
		return nil, "", err
	}
	return raw, resp.Header.Get("ETag"), nil
}

// Watch follows an Unleash server until ctx is done. Unleash answers 304 while nothing changes, so that polling often
// costs little. When the server is down, it is asked less and less often, at most every 30 seconds.
func (Vendor) Watch(
	ctx context.Context, o vendors.FetchOptions, every time.Duration, onChange func(raw []byte), onError func(error),
) {
	if len(o.Keys) != 1 {
		onError(fmt.Errorf("expected one token, got %d", len(o.Keys)))
		return
	}
	_, token := splitKey(o.Keys[0])
	etag, wait := "", every
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		raw, next, err := download(ctx, o, token, etag)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			onError(err)
			wait = max(every, min(2*wait, maxWait))
		default:
			etag, wait = next, every
			if raw != nil {
				onChange(raw)
			}
		}
		timer.Reset(wait)
	}
}
