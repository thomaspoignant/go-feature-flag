package statsig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	defaultURL = "https://statsigapi.net"
	// maxDocument bounds what is read from Statsig. Id lists can be large.
	maxDocument = 1 << 30
	// minInterval is the shortest time between two requests to Statsig, which is what its SDKs do.
	minInterval = 10 * time.Second
	maxInterval = 2 * time.Minute
)

// Fetch implements vendors.Vendor. Each key is a server secret key. Statsig gives the environments (tiers) in one
// document, and the environment of the user selects: one key is enough, unless keys are limited to a target app.
func (v Vendor) Fetch(ctx context.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	if len(o.Snapshot) > 0 {
		if _, err := parseNative(o.Snapshot); err != nil {
			return nil, err
		}
		return []vendors.Environment{{Project: o.Project, Name: "production", Raw: o.Snapshot}}, nil
	}
	keys := o.Keys
	if len(keys) == 0 && o.Token != "" {
		keys = []string{o.Token}
	}
	if len(keys) == 0 {
		return nil, errors.New("give a server secret key of Statsig, as name=key")
	}
	out := make([]vendors.Environment, 0, len(keys))
	for i, k := range keys {
		name, key, ok := strings.Cut(k, "=")
		if !ok {
			name, key = "production", k
			if i > 0 {
				name = fmt.Sprintf("environment-%d", i+1)
			}
		}
		raw, _, err := newSource(o, key).load(ctx)
		if err != nil {
			return nil, fmt.Errorf("environment %q: %w", name, err)
		}
		out = append(out, vendors.Environment{Project: o.Project, Name: name, Raw: raw})
	}
	return out, nil
}

// Watch follows Statsig until ctx is done. Only what changed is downloaded: Statsig is given the time of the known
// document, and the end of each id list is requested.
func (Vendor) Watch(
	ctx context.Context, o vendors.FetchOptions, every time.Duration, onChange func(raw []byte), onError func(error),
) {
	if len(o.Keys) != 1 {
		onError(fmt.Errorf("expected one key, got %d", len(o.Keys)))
		return
	}
	src := newSource(o, o.Keys[0])
	if o.URL == "" || strings.Contains(o.URL, "statsig") {
		every = max(every, minInterval)
	}
	wait := every
	for {
		raw, changed, err := src.load(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			onError(err)
			wait = max(every, min(2*wait, maxInterval))
		default:
			wait = every
			if changed {
				onChange(raw)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// remote is a Statsig project, or another instance of this service, and what is already known of it.
type remote struct {
	client   *http.Client
	base     string
	key      string
	document map[string]json.RawMessage
	time     int64
	lists    map[string]*remoteList
}

type remoteList struct {
	entry listIndexEntry
	size  int
	ids   []string
	// position of each id in ids, whose removed ids are empty.
	position map[string]int
}

func newSource(o vendors.FetchOptions, key string) *remote {
	r := &remote{client: o.Client, base: defaultURL, key: key, lists: map[string]*remoteList{}}
	if o.URL != "" {
		// The URL given to the SDKs ends with /v1.
		r.base = strings.TrimSuffix(strings.TrimRight(o.URL, "/"), "/v1")
	}
	if r.client == nil {
		r.client = &http.Client{Timeout: time.Minute}
	}
	return r
}

func (r *remote) load(ctx context.Context) (raw []byte, changed bool, err error) {
	u := r.base + "/v1/download_config_specs"
	if r.time > 0 {
		u += fmt.Sprintf("?sinceTime=%d", r.time)
	}
	data, err := r.call(ctx, http.MethodGet, u)
	if err != nil {
		return nil, false, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, false, fmt.Errorf("invalid document: %w", err)
	}
	next, nextTime := r.document, r.time
	if string(top["has_updates"]) == jsonTrue {
		d, err := parseNative(data)
		if err != nil {
			return nil, false, err
		}
		changed = true
		next, nextTime = top, d.Time
	} else if next == nil {
		return nil, false, errors.New("there is no document for this key")
	}
	listsChanged, err := r.loadLists(ctx)
	if err != nil {
		return nil, false, err
	}
	// Only now: after an error, the next call must ask for the same things.
	r.document, r.time = next, nextTime
	if !changed && !listsChanged {
		return nil, false, nil
	}
	contents := make(map[string][]string, len(r.lists))
	for name, l := range r.lists {
		contents[name] = l.kept()
	}
	out := make(map[string]json.RawMessage, len(r.document)+1)
	for k, v := range r.document {
		out[k] = v
	}
	if out["id_list_contents"], err = json.Marshal(contents); err != nil {
		return nil, false, err
	}
	raw, err = json.Marshal(out)
	return raw, true, err
}

func (r *remote) loadLists(ctx context.Context) (changed bool, err error) {
	data, err := r.call(ctx, http.MethodPost, r.base+"/v1/get_id_lists")
	if err != nil {
		return false, fmt.Errorf("id lists: %w", err)
	}
	var index map[string]listIndexEntry
	if err := json.Unmarshal(data, &index); err != nil {
		return false, fmt.Errorf("id lists: %w", err)
	}
	for name, entry := range index {
		if entry.URL == "" || entry.FileID == "" {
			continue // ignored by the SDKs too
		}
		l := r.lists[name]
		if l == nil || (l.entry.FileID != entry.FileID && entry.CreationTime >= l.entry.CreationTime) {
			l = &remoteList{entry: entry, position: map[string]int{}}
		}
		if entry.Size > l.size {
			if err := r.download(ctx, l); err != nil {
				return changed, fmt.Errorf("id list %q: %w", name, err)
			}
		}
		if r.lists[name] != l || entry.Size > l.entry.Size {
			changed = true
		}
		l.entry.Size = max(l.entry.Size, entry.Size)
		r.lists[name] = l
	}
	for name := range r.lists {
		if _, ok := index[name]; !ok {
			delete(r.lists, name)
			changed = true
		}
	}
	return changed, nil
}

// download reads the end of a list. The key is not sent: the file can be on another site.
func (r *remote) download(ctx context.Context, l *remoteList) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.entry.URL, nil)
	if err != nil {
		return errors.New("its URL is not valid")
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", l.size))
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("answer of Statsig: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusOK && l.size > 0 {
		if len(data) < l.size {
			return errors.New("the file is shorter than before")
		}
		data = data[l.size:] // the server does not know how to send a part of a file
	}
	if len(data) > 0 && data[0] != '+' && data[0] != '-' {
		return errors.New("this is not an id list")
	}
	l.size += len(data)
	l.apply(string(data))
	return nil
}

func (l *remoteList) apply(lines string) {
	for line := range strings.SplitSeq(lines, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 2 {
			continue
		}
		id := line[1:]
		at, known := l.position[id]
		switch {
		case line[0] == '+' && !known:
			l.position[id] = len(l.ids)
			l.ids = append(l.ids, id)
		case line[0] == '-' && known:
			l.ids[at] = ""
			delete(l.position, id)
		}
	}
}

func (l *remoteList) kept() []string {
	return slices.DeleteFunc(slices.Clone(l.ids), func(id string) bool { return id == "" })
}

func (r *remote) call(ctx context.Context, method, u string) ([]byte, error) {
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader("{}")
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set(headerKey, r.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("answer of Statsig: %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxDocument))
}
