package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	watchInterval = 100 * time.Millisecond
	warmUp        = 4 * time.Second
	// afterwards is how long the shop is observed after the end of a release: long enough for the clients that are
	// waiting for an answer to give up.
	afterwards = 6 * time.Second
)

// Release is a running release and the history of its flag file.
type Release struct {
	*Stack
	started time.Time

	mu        sync.Mutex
	snapshots []snapshot
}

// begin starts the shop, then releases the new variation. The caller closes the stack.
func begin(ctx context.Context, s *Stack) (*Release, error) {
	if err := s.up(ctx); err != nil {
		return nil, err
	}
	time.Sleep(warmUp)
	r := &Release{Stack: s, started: time.Now()}
	content := guardedFlag(s.setup)
	if !s.guarded {
		start := time.Now().Add(s.setup.Baseline)
		content = clockFlag(start, start.Add(s.clockDuration()))
	}
	if err := s.writeFlags(content); err != nil {
		return nil, err
	}
	r.record()
	go r.watch(ctx)
	return r, nil
}

// clockDuration is the time that a harmless guarded release needs: both have the same speed.
func (s *Stack) clockDuration() time.Duration {
	return time.Duration(1+bytes.Count([]byte(s.setup.Steps), []byte(","))) * s.setup.Step
}

func (r *Release) watch(ctx context.Context) {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.record()
		}
	}
}

func (r *Release) record() {
	content, err := os.ReadFile(r.flagFile)
	if err != nil {
		content = nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.snapshots); n > 0 && bytes.Equal(r.snapshots[n-1].content, content) {
		return
	}
	r.snapshots = append(r.snapshots, parseSnapshot(content, time.Now()))
}

func (r *Release) history() []snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]snapshot(nil), r.snapshots...)
}

// current is the last valid content.
func (r *Release) current() snapshot {
	all := r.history()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].valid {
			return all[i]
		}
	}
	return snapshot{}
}

// waitFor returns false when the condition did not happen in time.
func (r *Release) waitFor(ctx context.Context, timeout time.Duration, ok func(snapshot) bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if ok(r.current()) {
			return true
		}
		time.Sleep(watchInterval)
	}
	return false
}

// relayStatus is the answer of GET /admin/v1/guard/releases, reduced to what the bench needs.
type relayStatus struct {
	Releases []struct {
		State struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"state"`
		Waiting string          `json:"waiting"`
		Error   string          `json:"error"`
		History []decision      `json:"history"`
		Current json.RawMessage `json:"evidence"`
	} `json:"releases"`
}

type decision struct {
	At    time.Time       `json:"at"`
	State json.RawMessage `json:"state"`
	Cause json.RawMessage `json:"cause,omitempty"`
}

func (s *Stack) relayStatus(ctx context.Context, i int) (relayStatus, error) {
	var out relayStatus
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url(relayName(i))+"/admin/v1/guard/releases",
		http.NoBody)
	if err != nil {
		return out, err
	}
	req.Header.Set("X-API-Key", adminKey)
	resp, err := client.Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(content, &out)
}

// active is the relay proxy that wrote the last decision.
func (s *Stack) active(ctx context.Context) int {
	best, at := 0, time.Time{}
	for i := range s.relays() {
		status, err := s.relayStatus(ctx, i)
		if err != nil {
			continue
		}
		for _, release := range status.Releases {
			for _, d := range release.History {
				if d.At.After(at) {
					best, at = i, d.At
				}
			}
		}
	}
	return best
}

// decisions returns what every relay proxy decided.
func (s *Stack) decisions(ctx context.Context) map[string]relayStatus {
	out := map[string]relayStatus{}
	for i := range s.relays() {
		if status, err := s.relayStatus(ctx, i); err == nil {
			out[relayName(i)] = status
		}
	}
	return out
}
