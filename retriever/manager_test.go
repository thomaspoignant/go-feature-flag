package retriever_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/internal/cache"
	"github.com/thomaspoignant/go-feature-flag/internal/notification"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"github.com/thomaspoignant/go-feature-flag/retriever"
	"github.com/thomaspoignant/go-feature-flag/testutils/mock"
	"github.com/thomaspoignant/go-feature-flag/testutils/mock/mockretriever"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
)

// TestManagerInit_AllRetrieverTypes tests the Init function with all possible retriever types
// and interface combinations to ensure comprehensive coverage.
func TestManagerInit_AllRetrieverTypes(t *testing.T) {
	tests := []struct {
		name                    string
		retrievers              []retriever.Retriever
		expectError             bool
		expectedInitCalls       map[string]bool
		expectedStatusCalls     map[string]bool
		expectedShutdownCalls   map[string]bool
		startWithRetrieverError bool
	}{
		{
			name: "All retriever interface types - successful initialization",
			retrievers: []retriever.Retriever{
				mockretriever.NewSimpleRetriever("simple"),
				mockretriever.NewInitializableRetrieverLegacy("legacy"),
				mockretriever.NewInitializableRetriever("standard"),
				mockretriever.NewInitializableRetrieverWithFlagset("flagset"),
			},
			expectError: false,
			expectedInitCalls: map[string]bool{
				"legacy":   true,
				"standard": true,
				"flagset":  true,
			},
			expectedStatusCalls: map[string]bool{
				"legacy":   true,
				"standard": true,
				"flagset":  true,
			},
		},
		{
			name: "Mixed retriever types with one initialization failure",
			retrievers: []retriever.Retriever{
				mockretriever.NewSimpleRetriever("simple"),
				mockretriever.NewInitializableRetrieverLegacy("legacy"),
				mockretriever.NewInitializableRetriever("standard"),
				mockretriever.NewInitializableRetrieverWithFlagset("flagset"),
			},
			expectError: false,
			expectedInitCalls: map[string]bool{
				"legacy":   true,
				"standard": true,
				"flagset":  true,
			},
		},
		{
			name: "All retrievers fail initialization",
			retrievers: []retriever.Retriever{
				func() *mockretriever.InitializableRetriever {
					r := mockretriever.NewInitializableRetriever("standard")
					r.InitShouldFail = true
					return r
				}(),
				func() *mockretriever.InitializableRetrieverWithFlagset {
					r := mockretriever.NewInitializableRetrieverWithFlagset("flagset")
					r.InitShouldFail = true
					return r
				}(),
			},
			expectError: true,
			expectedInitCalls: map[string]bool{
				"standard": true,
				"flagset":  true,
			},
		},
		{
			name: "Only simple retrievers (no initialization needed)",
			retrievers: []retriever.Retriever{
				mockretriever.NewSimpleRetriever("simple1"),
				mockretriever.NewSimpleRetriever("simple2"),
				mockretriever.NewSimpleRetriever("simple3"),
			},
			expectError: false,
		},
		{
			name:        "Empty retrievers slice",
			retrievers:  []retriever.Retriever{},
			expectError: false,
		},
		{
			name: "Mixed success and failure with StartWithRetrieverError enabled",
			retrievers: []retriever.Retriever{
				func() *mockretriever.InitializableRetriever {
					r := mockretriever.NewInitializableRetriever("standard")
					r.InitShouldFail = true
					return r
				}(),
				mockretriever.NewInitializableRetrieverWithFlagset("flagset"),
			},
			startWithRetrieverError: true,
			expectError:             true, // Still errors during initialization phase, StartWithRetrieverError only applies to retrieval phase
			expectedInitCalls: map[string]bool{
				"standard": true,
				"flagset":  true,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			logger := fflog.FFLogger{}
			cacheManager := cache.New(notification.NewService([]notifier.Notifier{}), "", &logger)

			config := retriever.ManagerConfig{
				FileFormat:              "yaml",
				StartWithRetrieverError: tt.startWithRetrieverError,
				PollingInterval:         0, // Disable polling for tests
			}

			manager := retriever.NewManager(config, tt.retrievers, cacheManager, &logger)
			err := manager.Init(ctx)

			// Assert
			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}

			// Verify that Init was called on the expected retrievers
			assertInitCalls(t, tt.retrievers, tt.expectedInitCalls)

			// Clean up
			_ = manager.Shutdown(ctx)
		})
	}
}

// findRetrieverByName returns the first retriever exposing GetName() == name,
// or nil when none matches.
func findRetrieverByName(retrievers []retriever.Retriever, name string) retriever.Retriever {
	for _, r := range retrievers {
		if named, ok := r.(interface{ GetName() string }); ok && named.GetName() == name {
			return r
		}
	}
	return nil
}

// initCalled reports whether Init was recorded as called on a mock retriever.
// The second return value is false when r is not an initializable mock type.
func initCalled(r retriever.Retriever) (called bool, ok bool) {
	switch v := r.(type) {
	case *mockretriever.InitializableRetrieverLegacy:
		return v.InitCalled, true
	case *mockretriever.InitializableRetriever:
		return v.InitCalled, true
	case *mockretriever.InitializableRetrieverWithFlagset:
		return v.InitCalled, true
	default:
		return false, false
	}
}

// assertInitCalls verifies that Init was called on each retriever that the test
// case expects to have been initialized.
func assertInitCalls(t *testing.T, retrievers []retriever.Retriever, expected map[string]bool) {
	t.Helper()
	for name, shouldBeCalled := range expected {
		if !shouldBeCalled {
			continue
		}
		r := findRetrieverByName(retrievers, name)
		assert.NotNil(t, r, "Retriever %s should have been found", name)
		if called, ok := initCalled(r); ok {
			assert.True(t, called, "Init should have been called on %s", name)
		}
	}
}

// formatHintingRetriever is a local test double that implements
// retriever.FormatHinter so the test can verify that the manager honors the
// retriever-declared output format.
type formatHintingRetriever struct {
	format  string
	content []byte
}

func (r *formatHintingRetriever) Retrieve(_ context.Context) ([]byte, error) {
	return r.content, nil
}

func (r *formatHintingRetriever) OutputFormat() string {
	return r.format
}

// TestManagerInit_FormatHinterOverridesGlobalFileFormat verifies that a
// Retriever implementing FormatHinter causes the manager to parse its output
// with the declared format, overriding the global ManagerConfig.FileFormat.
//
// The TOML payload below would fail to parse as YAML (the configured global
// format), so a passing Init proves the hinter took effect.
func TestManagerInit_FormatHinterOverridesGlobalFileFormat(t *testing.T) {
	tomlContent := []byte(`["test-flag"]
[test-flag.variations]
A = true
B = false
[test-flag.defaultRule]
variation = "A"
`)

	tests := []struct {
		name        string
		hintFormat  string
		globalFmt   string
		expectError bool
	}{
		{
			name:        "FormatHinter toml overrides global yaml",
			hintFormat:  "toml",
			globalFmt:   "yaml",
			expectError: false,
		},
		{
			name:        "Empty FormatHinter falls back to global yaml and fails on toml content",
			hintFormat:  "",
			globalFmt:   "yaml",
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			logger := fflog.FFLogger{}
			cacheManager := cache.New(notification.NewService([]notifier.Notifier{}), "", &logger)

			r := &formatHintingRetriever{format: tt.hintFormat, content: tomlContent}
			config := retriever.ManagerConfig{
				FileFormat:      tt.globalFmt,
				PollingInterval: 0,
			}
			manager := retriever.NewManager(config, []retriever.Retriever{r}, cacheManager, &logger)
			err := manager.Init(ctx)

			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
			_ = manager.Shutdown(ctx)
		})
	}
}

func TestManagerFlagLookupsAcrossRetrievers(t *testing.T) {
	child := &formatHintingRetriever{content: []byte(`
child:
  variations: {new: true}
  defaultRule: {variation: new}
  dependsOn: [{flag: parent, variation: enabled}]
`)}
	parent := &formatHintingRetriever{content: []byte(`
parent:
  variations: {enabled: true}
  defaultRule: {variation: enabled}
`)}
	logger := &fflog.FFLogger{}
	manager := retriever.NewManager(
		retriever.ManagerConfig{FileFormat: "yaml"},
		[]retriever.Retriever{child, parent},
		cache.New(notification.NewService(nil), "", logger),
		logger,
	)
	require.NoError(t, manager.Init(t.Context()))
	defer func() { assert.NoError(t, manager.Shutdown(t.Context())) }()

	definitions, err := manager.GetFlagDefinitions()
	require.NoError(t, err)
	require.Contains(t, definitions, "child")
	require.Contains(t, definitions, "parent")

	legacy, err := manager.GetFlagsFromCache(t.Context())
	require.NoError(t, err)
	assert.Equal(t, definitions, legacy)

	wantChild := flag.FlagWithParents{
		Flag:    definitions["child"],
		Parents: flag.Parents[flag.Flag]{"parent": definitions["parent"]},
	}
	single, err := manager.GetFlagWithParents("child")
	require.NoError(t, err)
	assert.Equal(t, wantChild, single)

	all, err := manager.GetAllFlagsForEvaluation()
	require.NoError(t, err)
	assert.Equal(t, flag.FlagWithParents{Flag: definitions["parent"]}, all["parent"])
	assert.Equal(t, wantChild, all["child"])

	filtered, err := manager.GetListOfFlagsForEvaluation([]string{"child"})
	require.NoError(t, err)
	assert.Equal(t, map[string]flag.FlagWithParents{"child": wantChild}, filtered)
}

func TestManagerFlagLookupsWithoutCache(t *testing.T) {
	var manager retriever.Manager

	definitions, err := manager.GetFlagDefinitions()
	assert.Error(t, err)
	assert.Nil(t, definitions)

	all, err := manager.GetAllFlagsForEvaluation()
	assert.Error(t, err)
	assert.Nil(t, all)

	filtered, err := manager.GetListOfFlagsForEvaluation([]string{"child"})
	assert.Error(t, err)
	assert.Nil(t, filtered)
}

// countingRetriever counts how many times Retrieve was called. It is read from the test
// goroutine while the background updater writes to it, hence the mutex.
type countingRetriever struct {
	mu    sync.Mutex
	calls int
}

func (r *countingRetriever) Retrieve(_ context.Context) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return []byte(`{"test-flag":{"variations":{"A":true,"B":false},` +
		`"defaultRule":{"variation":"A"}}}`), nil
}

func (r *countingRetriever) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func newPollingManager(t *testing.T, r retriever.Retriever) *retriever.Manager {
	t.Helper()
	logger := fflog.FFLogger{}
	cacheManager := cache.New(notification.NewService([]notifier.Notifier{}), "", &logger)
	// ManagerConfig.PollingInterval is not clamped, the 1s floor lives in ffclient.Config.
	return retriever.NewManager(retriever.ManagerConfig{
		FileFormat:      "json",
		PollingInterval: 10 * time.Millisecond,
	}, []retriever.Retriever{r}, cacheManager, &logger)
}

// TestManagerShutdownStopsThePolling makes sure that Shutdown stops the background updater.
// Before this was fixed, the polling goroutine outlived Close() forever and kept retrieving
// flags, updating the cache and rewriting the persistent flag configuration file.
func TestManagerShutdownStopsThePolling(t *testing.T) {
	ctx := context.Background()
	r := &countingRetriever{}
	manager := newPollingManager(t, r)
	require.NoError(t, manager.Init(ctx))

	require.Eventually(t, func() bool { return r.Calls() > 1 },
		time.Second, 10*time.Millisecond, "the polling never started")

	require.NoError(t, manager.Shutdown(ctx))
	callsAtShutdown := r.Calls()

	require.Never(t, func() bool { return r.Calls() > callsAtShutdown },
		200*time.Millisecond, 10*time.Millisecond,
		"the background updater is still polling after Shutdown")
}

// TestManagerStopPollingIsIdempotent guards against a "close of closed channel" panic:
// SetOffline() calls StopPolling, and Shutdown() calls it again.
func TestManagerStopPollingIsIdempotent(t *testing.T) {
	ctx := context.Background()
	manager := newPollingManager(t, &countingRetriever{})
	require.NoError(t, manager.Init(ctx))

	assert.NotPanics(t, func() {
		manager.StopPolling()
		manager.StopPolling()
		_ = manager.Shutdown(ctx)
	})
}

// TestManagerStopPollingWithPollingDisabled makes sure that stopping a manager that never
// started a background updater is a no-op instead of a nil-pointer dereference.
func TestManagerStopPollingWithPollingDisabled(t *testing.T) {
	ctx := context.Background()
	logger := fflog.FFLogger{}
	cacheManager := cache.New(notification.NewService([]notifier.Notifier{}), "", &logger)
	manager := retriever.NewManager(retriever.ManagerConfig{
		FileFormat:      "json",
		PollingInterval: -1 * time.Second,
	}, []retriever.Retriever{&countingRetriever{}}, cacheManager, &logger)
	require.NoError(t, manager.Init(ctx))

	assert.NotPanics(t, func() {
		manager.StartPolling(ctx)
		manager.StopPolling()
		_ = manager.Shutdown(ctx)
	})
}

type changingRetriever struct {
	mu    sync.Mutex
	calls int
}

func (r *changingRetriever) Retrieve(_ context.Context) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return []byte(fmt.Sprintf(`{"flag-%d":{"variations":{"A":true,"B":false},`+
		`"defaultRule":{"variation":"A"}}}`, r.calls)), nil
}

func (r *changingRetriever) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func TestManagerDisableNotifier(t *testing.T) {
	tests := []struct {
		name         string
		mode         notifier.DisableMode
		wantOnUpdate bool
	}{
		{name: "never", mode: notifier.DisableNever, wantOnUpdate: true},
		{name: "empty behaves as never", mode: "", wantOnUpdate: true},
		{name: "onInit", mode: notifier.DisableOnInit, wantOnUpdate: true},
		{name: "always", mode: notifier.DisableAlways, wantOnUpdate: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			logger := fflog.FFLogger{}
			mockNotifier := &mock.Notifier{}
			r := &changingRetriever{}
			cacheManager := cache.New(notification.NewService([]notifier.Notifier{mockNotifier}), "", &logger)
			manager := retriever.NewManager(retriever.ManagerConfig{
				FileFormat:      "json",
				DisableNotifier: tt.mode,
				PollingInterval: 10 * time.Millisecond,
			}, []retriever.Retriever{r}, cacheManager, &logger)
			require.NoError(t, manager.Init(ctx))
			defer func() { _ = manager.Shutdown(ctx) }()

			require.Eventually(t, func() bool { return r.Calls() > 3 },
				2*time.Second, 10*time.Millisecond, "the polling never started")
			time.Sleep(100 * time.Millisecond)

			calls := mockNotifier.GetNotifyCalls()
			if tt.wantOnUpdate {
				assert.Positive(t, calls, "updates after init must notify")
			} else {
				assert.Zero(t, calls, "no notifier call expected")
			}
		})
	}
}

// TestManagerInit_PersistentFileReadAsYAML checks that when the retrievers are
// down at start, the manager loads the persistent flag configuration file. That
// file is always written in YAML, so it must be read back as YAML even when
// FileFormat is set to another format (here json).
func TestManagerInit_PersistentFileReadAsYAML(t *testing.T) {
	ctx := context.Background()
	logger := fflog.FFLogger{}
	cacheManager := cache.New(notification.NewService([]notifier.Notifier{}), "", &logger)

	persistFile := filepath.Join(t.TempDir(), "persisted-flags.yaml")
	yamlFlags := []byte(`test-flag:
  variations:
    A: true
    B: false
  defaultRule:
    variation: A
`)
	require.NoError(t, os.WriteFile(persistFile, yamlFlags, 0o600))

	config := retriever.ManagerConfig{
		// FileFormat is json, but the persistent file is YAML: the manager must
		// still read it back as YAML.
		FileFormat:                      "json",
		PersistentFlagConfigurationFile: persistFile,
		PollingInterval:                 0,
	}
	down := mockretriever.NewSimpleRetriever("down")
	down.ShouldFail = true
	manager := retriever.NewManager(config, []retriever.Retriever{down}, cacheManager, &logger)

	require.NoError(t, manager.Init(ctx))
	defer func() { _ = manager.Shutdown(ctx) }()

	flags, err := manager.GetFlagsFromCache(ctx)
	require.NoError(t, err)
	assert.Contains(t, flags, "test-flag")
}

// TestManagerInit_UnreadablePersistentFile checks that a persistent file that cannot be read
// is always reported: as an error when Init fails, in the logs when StartWithRetrieverError
// allows to start without flags.
func TestManagerInit_UnreadablePersistentFile(t *testing.T) {
	tests := []struct {
		name                    string
		startWithRetrieverError bool
		wantErr                 assert.ErrorAssertionFunc
	}{
		{name: "init fails", startWithRetrieverError: false, wantErr: assert.Error},
		{name: "start without flags", startWithRetrieverError: true, wantErr: assert.NoError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			persistFile := filepath.Join(t.TempDir(), "persisted-flags.yaml")
			require.NoError(t, os.WriteFile(persistFile, []byte("test-flag: [unclosed"), 0o600))

			var logs bytes.Buffer
			logger := fflog.FFLogger{LeveledLogger: slog.New(slog.NewTextHandler(&logs, nil))}
			cacheManager := cache.New(notification.NewService([]notifier.Notifier{}), "", &logger)
			down := mockretriever.NewSimpleRetriever("down")
			down.ShouldFail = true
			manager := retriever.NewManager(retriever.ManagerConfig{
				PersistentFlagConfigurationFile: persistFile,
				StartWithRetrieverError:         tt.startWithRetrieverError,
			}, []retriever.Retriever{down}, cacheManager, &logger)

			err := manager.Init(ctx)
			defer func() { _ = manager.Shutdown(ctx) }()
			tt.wantErr(t, err)

			// Both causes must be visible, in the returned error or in the logs.
			output := logs.String()
			if err != nil {
				output = err.Error()
			}
			assert.Contains(t, output, "yaml:")
			assert.Contains(t, output, "retrieve failed")
		})
	}
}

// slowRetriever blocks its second call until it is released, and returns what it read before.
type slowRetriever struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (r *slowRetriever) Retrieve(context.Context) ([]byte, error) {
	content := func(variation string) []byte {
		return []byte("flag: {variations: {a: 1, b: 2}, defaultRule: {variation: " + variation + "}}")
	}
	switch r.calls.Add(1) {
	case 1:
		return content("a"), nil
	case 2:
		close(r.started)
		<-r.release
		return content("a"), nil
	default:
		return content("b"), nil
	}
}

// TestManagerIgnoresAnOlderRetrieval makes sure that a slow poll does not undo a change that was read after it started.
func TestManagerIgnoresAnOlderRetrieval(t *testing.T) {
	ctx := context.Background()
	r := &slowRetriever{started: make(chan struct{}), release: make(chan struct{})}
	logger := &fflog.FFLogger{}
	manager := retriever.NewManager(retriever.ManagerConfig{FileFormat: "yaml"}, []retriever.Retriever{r},
		cache.New(notification.NewService(nil), "", logger), logger)
	require.NoError(t, manager.Init(ctx))

	var slow sync.WaitGroup
	slow.Go(func() { assert.True(t, manager.ForceRefresh(ctx)) })
	<-r.started
	require.True(t, manager.ForceRefresh(ctx))
	close(r.release)
	slow.Wait()

	got, err := manager.GetFlag("flag")
	require.NoError(t, err)
	internal, ok := got.(*flag.InternalFlag)
	require.True(t, ok)
	assert.Equal(t, "b", internal.DefaultRule.GetVariationResult())
}
