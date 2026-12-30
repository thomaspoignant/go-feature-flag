package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	forwardQueue = 1024
	// forwardMemory bounds the usage data kept while the upstream is down.
	forwardMemory  = 64 << 20
	forwardTimeout = 10 * time.Second
	forwardMaxWait = 30 * time.Second
	largeDocument  = 1 << 20
)

type environment struct {
	cfg    EnvironmentConfig
	vendor vendors.Vendor
	log    *slog.Logger
	client *http.Client

	current atomic.Pointer[vendors.Snapshot]
	mu      sync.Mutex
	changed chan struct{}
	// source identifies the content already loaded, to skip identical ones.
	source [sha256.Size]byte
	stat   os.FileInfo

	forwards chan forwarded
	waiting  atomic.Int64 // bytes in forwards
	dropped  atomic.Int64
}

type forwarded struct {
	path   string
	header http.Header
	body   []byte
}

// Watcher is implemented by vendors that can follow an upstream server better than by downloading everything at
// each interval. Watch calls onChange with each native document, and returns when ctx is done.
type Watcher interface {
	Watch(
		ctx context.Context, opts vendors.FetchOptions, every time.Duration,
		onChange func(raw []byte), onError func(error),
	)
}

var _ vendors.Served = (*environment)(nil)

func newEnvironment(cfg EnvironmentConfig, log *slog.Logger) (*environment, error) {
	v, err := vendors.Get(cfg.Vendor)
	if err != nil {
		return nil, err
	}
	return &environment{
		cfg: cfg, vendor: v, log: log.With("environment", cfg.Name, "vendor", cfg.Vendor),
		client:  &http.Client{Timeout: 30 * time.Second},
		changed: make(chan struct{}), forwards: make(chan forwarded, forwardQueue),
	}, nil
}

func (e *environment) Name() string               { return e.cfg.Name }
func (e *environment) Current() *vendors.Snapshot { return e.current.Load() }
func (e *environment) HasUpstream() bool          { return e.cfg.Upstream != nil }

// SecureKeys returns the keys that sign the contexts of client-side SDKs, and nothing when the secure mode is off.
func (e *environment) SecureKeys() []string {
	if !e.cfg.SecureMode {
		return nil
	}
	return e.cfg.ServerKeys
}

func (e *environment) Changed() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.changed
}

func (e *environment) Forward(path string, header http.Header, body []byte) {
	if !e.HasUpstream() {
		return
	}
	size := int64(len(body))
	if e.waiting.Add(size) <= forwardMemory {
		select {
		case e.forwards <- forwarded{path: path, header: header.Clone(), body: body}:
			return
		default:
		}
	}
	e.waiting.Add(-size)
	if n := e.dropped.Add(1); n%100 == 1 {
		e.log.Warn("upstream too slow, usage data dropped", "dropped", n)
	}
}

// load makes a file the current one. The previous one stays when the new one is invalid.
func (e *environment) load(file *flagfile.File) error {
	if file.Source.Vendor != e.cfg.Vendor {
		return fmt.Errorf("the flags come from %q, expected %q", file.Source.Vendor, e.cfg.Vendor)
	}
	en, err := vendors.NewEngine(file)
	if err != nil {
		return err
	}
	payload, err := e.render(file)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(payload)
	e.mu.Lock()
	defer e.mu.Unlock()
	revision := time.Now().UnixMilli()
	if previous := e.current.Load(); previous != nil && revision <= previous.Revision {
		revision = previous.Revision + 1
	}
	e.current.Store(&vendors.Snapshot{
		Engine: en, Payload: payload, ETag: `"` + hex.EncodeToString(sum[:16]) + `"`, Revision: revision,
	})
	close(e.changed)
	e.changed = make(chan struct{})
	e.log.Info("flags loaded", "flags", len(file.Flags), "segments", len(file.Segments), "revision", revision)
	return nil
}

func (e *environment) render(file *flagfile.File) ([]byte, error) {
	next, ok := e.vendor.(vendors.NextRenderer)
	if !ok {
		return e.vendor.Render(file)
	}
	var previous []byte
	if s := e.Current(); s != nil {
		previous = s.Payload
	}
	return next.RenderNext(file, previous)
}

func (e *environment) loadRaw(raw []byte) (bool, error) {
	sum := sha256.Sum256(raw)
	if e.Current() != nil && sum == e.source {
		return false, nil
	}
	file, warnings, err := e.vendor.Import(raw)
	if err != nil {
		return false, err
	}
	for _, w := range warnings {
		e.log.Warn("import", "flag", w.Flag, "segment", w.Segment, "message", w.Message)
	}
	if err := e.load(file); err != nil {
		return false, err
	}
	e.source = sum
	freeMemory(len(raw))
	return true, nil
}

func (e *environment) loadFile() error {
	info, err := os.Stat(e.cfg.File)
	if err != nil {
		return err
	}
	if e.stat != nil && os.SameFile(info, e.stat) && info.ModTime().Equal(e.stat.ModTime()) &&
		info.Size() == e.stat.Size() {
		return nil
	}
	data, err := os.ReadFile(e.cfg.File)
	if err != nil {
		return err
	}
	// Remember the file even when it is invalid, so that the error is logged once.
	e.stat = info
	sum := sha256.Sum256(data)
	if e.Current() != nil && sum == e.source {
		return nil
	}
	file, err := flagfile.Parse(data)
	if err != nil {
		return err
	}
	file.ModifiedAt = info.ModTime()
	if err := e.load(file); err != nil {
		return err
	}
	e.source = sum
	freeMemory(len(data))
	return nil
}

// freeMemory gives the memory used to read a large document back to the system. Go would keep it for the next one, and
// the service would look several times bigger than the flags it holds.
func freeMemory(size int) {
	if size >= largeDocument {
		debug.FreeOSMemory()
	}
}

// start loads the flags once, then keeps them up to date until ctx is done.
func (e *environment) start(ctx context.Context, every time.Duration, wg *sync.WaitGroup) error {
	if e.cfg.Upstream == nil {
		if err := e.loadFile(); err != nil {
			return fmt.Errorf("environment %q: %w", e.cfg.Name, err)
		}
		wg.Go(func() { e.watchFile(ctx, every) })
		return nil
	}
	if e.cfg.Upstream.Backup != "" {
		raw, err := os.ReadFile(e.cfg.Upstream.Backup)
		if err == nil {
			_, err = e.loadRaw(raw)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			e.log.Warn("backup ignored", "error", err)
		}
	}
	wg.Go(func() { e.watchUpstream(ctx, every) })
	wg.Go(func() { e.forward(ctx) })
	return nil
}

func (e *environment) watchFile(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := e.loadFile(); err != nil {
				e.log.Error("flag file ignored, the previous flags stay in use", "error", err)
			}
		}
	}
}

func (e *environment) onRaw(raw []byte) {
	changed, err := e.loadRaw(raw)
	if err != nil {
		e.log.Error("upstream flags ignored, the previous flags stay in use", "error", err)
		return
	}
	if changed && e.cfg.Upstream.Backup != "" {
		if err := flagfile.WriteAtomic(e.cfg.Upstream.Backup, raw); err != nil {
			e.log.Error("backup not saved", "error", err)
		}
	}
}

func (e *environment) watchUpstream(ctx context.Context, every time.Duration) {
	opts := vendors.FetchOptions{
		URL: e.cfg.Upstream.URL, Keys: []string{e.cfg.Upstream.Token}, Client: e.client,
	}
	onError := func(err error) { e.log.Warn("upstream unavailable, the previous flags stay in use", "error", err) }
	if w, ok := e.vendor.(Watcher); ok {
		w.Watch(ctx, opts, every, e.onRaw, onError)
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		envs, err := e.vendor.Fetch(ctx, opts)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			onError(err)
		case len(envs) != 1:
			onError(fmt.Errorf("expected one environment, got %d", len(envs)))
		default:
			e.onRaw(envs[0].Raw)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (e *environment) forward(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-e.forwards:
			e.send(ctx, f)
			e.waiting.Add(-int64(len(f.body)))
		}
	}
}

// send tries again, less and less often, while the upstream is down or overloaded.
func (e *environment) send(ctx context.Context, f forwarded) {
	for wait := time.Second; ; wait = min(2*wait, forwardMaxWait) {
		again, err := e.post(ctx, f)
		if err == nil || ctx.Err() != nil {
			return
		}
		e.log.Warn("usage data not sent to the upstream", "path", f.path, "error", err, "retry", again)
		if !again {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (e *environment) post(ctx context.Context, f forwarded) (again bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, forwardTimeout)
	defer cancel()
	base := strings.TrimSuffix(e.cfg.Upstream.URL, "/")
	if strings.HasPrefix(f.path, "/api/") {
		// The URL given to Unleash SDKs already ends with /api.
		base = strings.TrimSuffix(base, "/api")
	}
	url := base + f.path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(f.body))
	if err != nil {
		return false, err
	}
	req.Header = f.header
	req.Header.Set("Authorization", e.cfg.Upstream.Token)
	resp, err := e.client.Do(req)
	if err != nil {
		return true, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= http.StatusBadRequest {
		again = resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests
		return again, fmt.Errorf("status %d", resp.StatusCode)
	}
	return false, nil
}
