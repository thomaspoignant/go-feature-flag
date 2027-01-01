package controller

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const flags = `# the flags of the shop
checkout:
  variations:
    old: false
    new: true
  defaultRule:
    variation: old
    guardedRollout:
      from: old
      to: new
      steps: [10, 50, 100]
      stepDuration: 20s
      baseline: 5s
      settle: 1s
      metrics:
        - name: errors
          type: errors
          total: requests_total
          bad: failures_total
`

// memory is a store shared by several controllers.
type memory struct {
	mu       sync.Mutex
	content  []byte
	messages []string
	readErr  error
	writeErr error
	// lostAnswer applies the next write and reports an error.
	lostAnswer bool
	before     func(m *memory) // called before a write, without the lock
}

func revision(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func (m *memory) Read(context.Context) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.content, revision(m.content), m.readErr
}

func (m *memory) Write(_ context.Context, content []byte, rev, message string) error {
	if m.before != nil {
		m.before(m)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writeErr != nil {
		return m.writeErr
	}
	if rev != revision(m.content) {
		return guard.ErrConflict
	}
	m.content = content
	m.messages = append(m.messages, message)
	if m.lostAnswer {
		m.lostAnswer = false
		return errors.New("timeout")
	}
	return nil
}

func (m *memory) state(t *testing.T) engine.State {
	t.Helper()
	found, err := flagfile.Find(m.content, "yaml")
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.NoError(t, found[0].Err)
	return stateOf(found[0].Plan)
}

// service is a fake telemetry: 200 requests per tick, split according to the percentage in the store.
type service struct {
	store  *memory
	broken bool
	silent bool
	panics bool
	// latency adds the metric slow, the same for both variations.
	latency bool
	opened  int
	// openErr prevents the next sources from being opened.
	openErr error
}

func (s *service) Close() { s.opened-- }

func (s *service) Poll(context.Context, time.Time) (engine.Observation, error) {
	if s.panics {
		s.panics = false
		panic("a bug")
	}
	if s.silent {
		return engine.Observation{}, errors.New("prometheus is down")
	}
	found, _ := flagfile.Find(s.store.content, "yaml")
	p := stateOf(found[0].Plan).Percentage
	sample := engine.Sample{Control: engine.Arm{Total: 200 - 2*p, Bad: 1}, Treatment: engine.Arm{Total: 2 * p}}
	if s.broken {
		sample.Treatment.Bad = p
	}
	samples := map[string]engine.Sample{"errors": sample}
	if s.latency {
		slow := func(total float64) engine.Arm {
			return engine.Arm{Total: total, Buckets: []float64{0.5 * total, 0.9 * total, total}}
		}
		samples["slow"] = engine.Sample{Bounds: []float64{0.1, 0.5, 1}, Control: slow(200 - 2*p), Treatment: slow(2 * p)}
	}
	return engine.Observation{Samples: samples}, nil
}

type clock struct{ at time.Time }

func newTestController(store *memory, svc *service, c *clock, refreshed *int) *Controller {
	out := New(Options{
		Targets: []Target{{Flagset: "default", Store: store, Format: "yaml", Refresh: func(_ context.Context, peers bool) {
			if refreshed != nil && peers {
				*refreshed++
			}
		}}},
		Open: func(string, string, plan.GuardedRollout) (guard.Source, error) {
			if svc.openErr != nil {
				return nil, svc.openErr
			}
			svc.opened++
			return svc, nil
		},
	})
	out.now = func() time.Time { return c.at }
	return out
}

func advance(c *clock, seconds int, controllers ...*Controller) {
	for range seconds {
		c.at = c.at.Add(time.Second)
		for _, ctl := range controllers {
			if c.at.Second()%5 == 0 {
				ctl.load(context.Background())
			}
			ctl.tick(context.Background())
			ctl.running.Wait()
		}
	}
}

func TestController(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		scenario  func(c *clock, m *memory, s *service, ctl *Controller)
		want      engine.Status
		wantShare float64
	}{
		{
			name:      "a healthy release completes unattended",
			scenario:  func(c *clock, _ *memory, _ *service, ctl *Controller) { advance(c, 200, ctl) },
			want:      engine.StatusCompleted,
			wantShare: 100,
		},
		{
			name: "a broken release is rolled back",
			scenario: func(c *clock, _ *memory, s *service, ctl *Controller) {
				advance(c, 10, ctl)
				s.broken = true
				advance(c, 15, ctl)
			},
			want: engine.StatusRolledBack,
		},
		{
			name: "a rollback that cannot be written is retried even if the service looks healthy again",
			scenario: func(c *clock, m *memory, s *service, ctl *Controller) {
				advance(c, 10, ctl)
				s.broken = true
				m.writeErr = errors.New("read-only file system")
				advance(c, 15, ctl)
				s.broken, m.writeErr = false, nil
				advance(c, 1, ctl)
			},
			want: engine.StatusRolledBack,
		},
		{
			name: "without telemetry nobody gets the new variation",
			scenario: func(c *clock, _ *memory, s *service, ctl *Controller) {
				s.silent = true
				advance(c, 300, ctl)
			},
			want: engine.StatusWatching,
		},
		{
			name: "the percentage does not move when the telemetry dies halfway",
			scenario: func(c *clock, _ *memory, s *service, ctl *Controller) {
				advance(c, 10, ctl)
				s.silent = true
				advance(c, 300, ctl)
			},
			want:      engine.StatusRamping,
			wantShare: 10,
		},
		{
			name: "an unreadable flag file does not blind the controller",
			scenario: func(c *clock, m *memory, s *service, ctl *Controller) {
				advance(c, 10, ctl)
				m.readErr = errors.New("timeout")
				advance(c, 6, ctl)
				s.broken = true
				advance(c, 15, ctl)
				m.readErr = nil
				advance(c, 1, ctl)
			},
			want: engine.StatusRolledBack,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &memory{content: []byte(flags)}
			svc, c := &service{store: store}, &clock{at: start}
			ctl := newTestController(store, svc, c, nil)
			tt.scenario(c, store, svc, ctl)
			got := store.state(t)
			assert.Equal(t, tt.want, got.Status, got.Reason)
			assert.InDelta(t, tt.wantShare, got.Percentage, 0.001)
			assert.Contains(t, string(store.content), "# the flags of the shop")
		})
	}
}

func TestController_TwoRelays(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	refreshed := 0
	a, b := newTestController(store, svc, c, &refreshed), newTestController(store, svc, c, &refreshed)
	advance(c, 200, a, b)
	assert.Equal(t, engine.StatusCompleted, store.state(t).Status)
	assert.Len(t, store.messages, 5, "each step is written once: %v", store.messages)
	assert.GreaterOrEqual(t, refreshed, 5, "the peers are refreshed after each step")
	assert.Equal(t, a.Statuses()[0].State.Status, b.Statuses()[0].State.Status)
}

func TestController_FailsOver(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	a, b := newTestController(store, svc, c, nil), newTestController(store, svc, c, nil)
	advance(c, 12, a, b)
	require.Equal(t, engine.StatusRamping, store.state(t).Status)
	svc.broken = true // and the first relay proxy dies
	advance(c, 15, b)
	assert.Equal(t, engine.StatusRolledBack, store.state(t).Status)
}

func TestController_Conflict(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	edits := 0
	store.before = func(m *memory) {
		if edits++; edits == 1 {
			m.content = append(m.content, []byte("other: {variations: {a: 1, b: 2}, defaultRule: {variation: a}}\n")...)
		}
	}
	advance(c, 12, newTestController(store, svc, c, nil))
	assert.Equal(t, engine.StatusRamping, store.state(t).Status)
	assert.Contains(t, string(store.content), "other:", "the edit of a person is kept")
}

func TestController_WritesTheFirstState(t *testing.T) {
	// Without a variation the rule is not valid for the evaluation until the controller writes it.
	content := strings.Replace(flags, "    variation: old\n", "", 1)
	store := &memory{content: []byte(content), writeErr: errors.New("read-only file system")}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	advance(c, 60, ctl)
	assert.Equal(t, content, string(store.content), "nobody gets the new variation when the file is read-only")
	assert.Contains(t, ctl.Statuses()[0].Error, "read-only file system")

	store.writeErr = nil
	advance(c, 1, ctl)
	assert.Equal(t, engine.StatusWatching, store.state(t).Status)
	assert.Equal(t, c.at, store.state(t).Since)
	assert.Contains(t, string(store.content), "variation: old")
	assert.Empty(t, ctl.Statuses()[0].Error)
	advance(c, 12, ctl)
	assert.Equal(t, engine.StatusRamping, store.state(t).Status)
}

func TestController_RestartForgetsTheEvidence(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	advance(c, 12, ctl)
	svc.broken = true
	advance(c, 20, ctl)
	require.Equal(t, engine.StatusRolledBack, store.state(t).Status)

	svc.broken = false // the bug is fixed, a person removes the state
	store.content = []byte(flags)
	advance(c, 200, ctl)
	assert.Equal(t, engine.StatusCompleted, store.state(t).Status, store.state(t).Reason)
}

// The flag file says what a release was held for, so a relay that starts again does not let it climb.
func TestController_RestartKeepsTheDoubt(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		held   bool
	}{
		{name: "in doubt", reason: "held [in doubt: slow, slowest 50%]", held: true},
		{name: "not in doubt", reason: "no harm so far"},
		{name: "another metric", reason: "held [in doubt: gone]"},
		{name: "edited by a person", reason: "held [in doubt: slow, slowest 50%] I looked, it is fine"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
			content := flags + "        - name: slow\n          type: latency\n          histogram: duration_seconds\n"
			held, err := flagfile.Apply([]byte(content), "yaml", "checkout", "", engine.State{
				Status: engine.StatusRamping, Percentage: 10, Started: c.at, Since: c.at, Reason: tt.reason})
			require.NoError(t, err)
			store := &memory{content: held}
			ctl := newTestController(store, &service{store: store, latency: true}, c, nil)
			for range 100 {
				advance(c, 1, ctl)
				if tt.held {
					require.LessOrEqual(t, store.state(t).Percentage, 10.0, store.state(t).Reason)
				}
			}
			if tt.held {
				assert.Contains(t, store.state(t).Reason, "[in doubt: slow, slowest 50%]")
				assert.Contains(t, ctl.Statuses()[0].Waiting, "slow was in doubt before this controller started")
				return
			}
			assert.Greater(t, store.state(t).Percentage, 10.0)
		})
	}
}

// The first controller restarts the release, the other one must not judge it with what it saw before.
func TestController_RestartWithTwoRelays(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	a, b := newTestController(store, svc, c, nil), newTestController(store, svc, c, nil)
	advance(c, 14, a, b)
	require.Equal(t, engine.StatusRamping, store.state(t).Status)
	store.content = []byte(flags)
	advance(c, 5, a, b)
	assert.Equal(t, engine.StatusWatching, store.state(t).Status, "the baseline is measured again")
}

func TestController_RefreshesARollbackReportedAsFailed(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c, refreshed := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, 0
	ctl := newTestController(store, svc, c, &refreshed)
	advance(c, 12, ctl)
	svc.broken, store.lostAnswer = true, true
	refreshed = 0
	advance(c, 20, ctl)
	require.Equal(t, engine.StatusRolledBack, store.state(t).Status)
	assert.Equal(t, 1, refreshed)
}

func TestController_SurvivesABug(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	advance(c, 12, ctl)
	svc.panics = true
	advance(c, 1, ctl)
	svc.broken = true
	advance(c, 20, ctl)
	assert.Equal(t, engine.StatusRolledBack, store.state(t).Status)
}

func TestController_ClosesTheSourceOfAFinishedRelease(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	advance(c, 200, newTestController(store, svc, c, nil))
	require.Equal(t, engine.StatusCompleted, store.state(t).Status)
	assert.Zero(t, svc.opened)
	other := newTestController(store, svc, c, nil)
	advance(c, 10, other)
	assert.Zero(t, svc.opened, "a finished release is not opened")
	assert.Equal(t, engine.StatusCompleted, other.Statuses()[0].State.Status)
}

// A wrong edit during the release must not leave the new variation without anybody to watch it.
func TestController_InvalidEditDuringTheRelease(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	advance(c, 12, ctl)
	require.Equal(t, engine.StatusRamping, store.state(t).Status)
	store.content = []byte(strings.Replace(string(store.content), "steps: [10, 50, 100]", "steps: [10, 50]", 1))
	advance(c, 100, ctl)
	assert.Contains(t, string(store.content), "percentage: 10", "it does not climb")
	assert.Contains(t, ctl.Statuses()[0].Error, "steps")
	svc.broken = true
	advance(c, 20, ctl)
	assert.Contains(t, string(store.content), "status: rolledBack")
}

// withoutState is what the documentation says to do to start a release again.
func withoutState(t *testing.T, content []byte) []byte {
	t.Helper()
	var out []string
	skip := false
	for line := range strings.SplitSeq(string(content), "\n") {
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if strings.TrimSpace(line) == "state:" {
			skip = true
			continue
		}
		if skip = skip && indent > 6; !skip {
			out = append(out, line)
		}
	}
	got := strings.Join(out, "\n")
	require.NotContains(t, got, "status:")
	require.Contains(t, got, "progressiveRollout:")
	return []byte(got)
}

func TestController_StateRemovedDuringTheRelease(t *testing.T) {
	for name, broken := range map[string]bool{"healthy": false, "harmful": true} {
		t.Run(name, func(t *testing.T) {
			store := &memory{content: []byte(flags)}
			svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
			ctl := newTestController(store, svc, c, nil)
			advance(c, 12, ctl)
			require.Equal(t, engine.StatusRamping, store.state(t).Status)
			store.content = withoutState(t, store.content)
			ctl.load(t.Context())
			advance(c, 2, ctl)
			assert.Equal(t, engine.StatusWatching, store.state(t).Status, "it starts again")
			svc.broken = broken
			advance(c, 200, ctl)
			want := engine.StatusCompleted
			if broken {
				want = engine.StatusRolledBack
			}
			assert.Equal(t, want, store.state(t).Status)
		})
	}
}

// The users who still get the variation of the previous release must get the old one back.
func TestController_AnotherVariationDuringTheRelease(t *testing.T) {
	store := &memory{content: []byte(strings.Replace(flags, "    new: true\n", "    new: true\n    third: true\n", 1))}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	advance(c, 12, ctl)
	require.Equal(t, engine.StatusRamping, store.state(t).Status)
	store.content = []byte(strings.Replace(string(withoutState(t, store.content)), "to: new", "to: third", 1))
	ctl.load(t.Context())
	advance(c, 2, ctl)
	assert.Equal(t, engine.StatusWatching, store.state(t).Status)
	assert.NotContains(t, string(store.content), "variation: new")
	advance(c, 200, ctl)
	assert.Equal(t, engine.StatusCompleted, store.state(t).Status)
	assert.NotContains(t, string(store.content), "variation: new")
}

func TestController_SourceThatCannotBeOpenedDuringTheRelease(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	advance(c, 12, ctl)
	svc.openErr = errors.New("the traces are not enabled")
	store.content = []byte(strings.Replace(string(store.content), "stepDuration: 20s", "stepDuration: 21s", 1))
	advance(c, 60, ctl)
	assert.Equal(t, engine.StatusRamping, store.state(t).Status)
	assert.InDelta(t, 10, store.state(t).Percentage, 0, "it does not climb")
	assert.Contains(t, ctl.Statuses()[0].Error, "not enabled")
	svc.broken = true
	advance(c, 20, ctl)
	assert.Equal(t, engine.StatusRolledBack, store.state(t).Status)
}

// A relay that could not write for a while must follow the release of the other one, not start it again.
func TestController_FollowsAReleaseStartedByAnotherRelay(t *testing.T) {
	store := &memory{content: []byte(flags)}
	readOnly := &memory{content: []byte(flags), writeErr: errors.New("read-only")}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	a, b := newTestController(store, svc, c, nil), newTestController(readOnly, svc, c, nil)
	advance(c, 12, a, b)
	require.Equal(t, engine.StatusRamping, store.state(t).Status)
	readOnly.content = store.content
	b.load(t.Context())
	readOnly.writeErr = nil
	b.tick(t.Context())
	b.running.Wait()
	assert.Equal(t, engine.StatusRamping, readOnly.state(t).Status)
}

func TestController_InvalidEditThenRollbackByAnotherRelay(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c, refreshed := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, 0
	core, logs := observer.New(zap.ErrorLevel)
	ctl := New(Options{Logger: zap.New(core), Targets: []Target{{Store: store, Format: "yaml",
		Refresh: func(context.Context, bool) { refreshed++ }}},
		Open: func(string, string, plan.GuardedRollout) (guard.Source, error) { return svc, nil }})
	ctl.now = func() time.Time { return c.at }
	advance(c, 12, ctl)
	store.content = []byte(strings.Replace(string(store.content), "steps: [10, 50, 100]", "steps: [10, 50]", 1))
	ctl.load(t.Context())
	content, err := flagfile.Apply(store.content, "yaml", "checkout", "",
		engine.State{Status: engine.StatusRolledBack, Since: c.at, Reason: "another relay"})
	require.NoError(t, err)
	store.content = content
	refreshed = 0
	advance(c, 60, ctl)
	assert.Equal(t, 1, refreshed)
	assert.LessOrEqual(t, logs.Len(), 2)
	assert.Equal(t, engine.StatusRolledBack, ctl.Statuses()[0].State.Status)
}

// During a probe of another relay, nobody gets the new variation: its silence is not a harm.
func TestController_InvalidEditThenProbeByAnotherRelay(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	core, logs := observer.New(zap.ErrorLevel)
	ctl := newTestController(store, svc, c, nil)
	ctl.opts.Logger = zap.New(core)
	advance(c, 12, ctl)
	svc.openErr = errors.New("the traces are not enabled")
	store.content = []byte(strings.Replace(string(store.content), "stepDuration: 20s", "stepDuration: 21s", 1))
	advance(c, 10, ctl)
	content, err := flagfile.Apply(store.content, "yaml", "checkout", "",
		engine.State{Status: engine.StatusProbing, Since: c.at, Resume: 10, Reason: "another relay"})
	require.NoError(t, err)
	store.content = content
	ctl.load(t.Context())
	advance(c, 60, ctl)
	assert.Equal(t, engine.StatusProbing, store.state(t).Status)
	assert.Equal(t, 1, logs.Len(), "the edit is reported once")
}

func TestController_RuleTakenOverByAPerson(t *testing.T) {
	split := `# mine now
checkout:
  variations: {old: false, new: true, third: true}
  defaultRule:
    percentage: {old: 80, third: 20}
    guardedRollout: {from: old, to: new, metrics: [{name: errors, type: errors, total: a, bad: b}]%s}
`
	for name, state := range map[string]string{
		"state removed": "", "state kept": ", state: {status: ramping, step: 0, percentage: 10, since: 2026-01-01T00:00:06Z}",
	} {
		t.Run(name, func(t *testing.T) {
			store := &memory{content: []byte(flags)}
			svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
			ctl := newTestController(store, svc, c, nil)
			advance(c, 12, ctl)
			edited := fmt.Sprintf(split, state)
			store.content = []byte(edited)
			svc.broken = true
			ctl.tick(t.Context()) // before the file is read again
			ctl.running.Wait()
			advance(c, 60, ctl)
			assert.Equal(t, edited, string(store.content))
			assert.Zero(t, svc.opened)
			assert.Contains(t, ctl.Statuses()[0].Error, `already serves "third"`)
		})
	}
}

func TestController_SeveralFilesInAFlagset(t *testing.T) {
	first, second := &memory{content: []byte(flags)}, &memory{content: []byte(`broken:
  variations: {a: 1, b: 2}
  defaultRule: {variation: a, guardedRollout: {from: a, to: c, metrics: []}}
`)}
	svc, c := &service{store: first}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	core, logs := observer.New(zap.ErrorLevel)
	refresh := func(context.Context, bool) {}
	ctl := New(Options{Logger: zap.New(core),
		Targets: []Target{{Flagset: "default", Store: first, Format: "yaml", Refresh: refresh},
			{Flagset: "default", Store: second, Format: "yaml", Refresh: refresh}},
		Open: func(string, string, plan.GuardedRollout) (guard.Source, error) { return svc, nil }})
	ctl.now = func() time.Time { return c.at }
	advance(c, 200, ctl)
	assert.Equal(t, 1, logs.Len())
	assert.Len(t, ctl.Statuses(), 2)
	assert.Equal(t, engine.StatusCompleted, first.state(t).Status)
}

// The file says 0% during a probe: only the running release knows what was served before.
func TestController_StepsEditedDuringAProbe(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	advance(c, 12, ctl)
	ramping := store.state(t)
	require.Equal(t, engine.StatusRamping, ramping.Status)
	require.InDelta(t, 10, ramping.Percentage, 0)

	probing := engine.State{Status: engine.StatusProbing, Step: ramping.Step, Since: c.at, Reason: "a probe"}
	content, err := flagfile.Apply(store.content, "yaml", "checkout", "", probing)
	require.NoError(t, err)
	store.content = content
	ctl.load(t.Context())
	require.InDelta(t, 10, ctl.releases[ctl.opts.Targets[0].key("checkout", "")].engine.Served(), 0)

	store.content = []byte(strings.Replace(string(content), "steps: [10, 50, 100]", "steps: [80, 100]", 1))
	ctl.load(t.Context())
	got := ctl.releases[ctl.opts.Targets[0].key("checkout", "")].engine
	assert.Equal(t, engine.StatusProbing, got.State().Status)
	assert.InDelta(t, 10, got.Served(), 0)
}

func TestController_DisabledFlag(t *testing.T) {
	disabled := flags + "  disable: true\n"
	store := &memory{content: []byte(disabled)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	advance(c, 60, ctl)
	assert.Equal(t, disabled, string(store.content))
	assert.Equal(t, "the flag is disabled", ctl.Statuses()[0].Waiting)

	store.content = []byte(flags)
	advance(c, 200, ctl)
	assert.Equal(t, engine.StatusCompleted, store.state(t).Status)
}

func TestController_IgnoresAContentOlderThanItsDecision(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	old, err := flagfile.Find(store.content, "yaml")
	require.NoError(t, err)
	advance(c, 12, ctl)
	require.Equal(t, engine.StatusRamping, ctl.Statuses()[0].State.Status)
	ctl.reconcile(&ctl.opts.Targets[0], old, 0) // read before the first decision, handled after it
	assert.Equal(t, engine.StatusRamping, ctl.Statuses()[0].State.Status)
}

func TestController_Statuses(t *testing.T) {
	store := &memory{content: []byte(flags + `broken:
  variations: {a: 1, b: 2}
  defaultRule: {variation: a, guardedRollout: {from: a, to: c, metrics: []}}
`)}
	svc, c := &service{store: store}, &clock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctl := newTestController(store, svc, c, nil)
	core, logs := observer.New(zap.ErrorLevel)
	ctl.opts.Logger = zap.New(core)
	ctl.load(context.Background())
	ctl.load(context.Background())
	assert.Equal(t, 1, logs.Len(), "the error is not repeated each time the file is read")
	all := ctl.Statuses()
	require.Len(t, all, 2)
	assert.Equal(t, "broken", all[0].Flag)
	assert.NotEmpty(t, all[0].Error)
	assert.Equal(t, "checkout", all[1].Flag)
	assert.Empty(t, all[1].Error)
}

func TestController_RunStops(t *testing.T) {
	store := &memory{content: []byte(flags)}
	svc := &service{store: store}
	ctl := New(Options{Interval: 5 * time.Millisecond, ReadInterval: 10 * time.Millisecond,
		Targets: []Target{{Store: store, Format: "yaml", Refresh: func(context.Context, bool) {}}},
		Open:    func(string, string, plan.GuardedRollout) (guard.Source, error) { return svc, nil }})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { ctl.Run(ctx); close(done) }()
	require.Eventually(t, func() bool { s := ctl.Statuses(); return len(s) == 1 && s[0].Waiting != "" },
		5*time.Second, 5*time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the controller does not stop")
	}
}
