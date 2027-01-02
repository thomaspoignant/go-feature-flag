package stream_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
	"github.com/thomaspoignant/go-feature-flag/notifier"
)

type mockConn struct {
	writeJSONFunc func(v any) error
	throwError    bool
}

func (m *mockConn) WriteJSON(v any) error {
	if m.throwError {
		return fmt.Errorf("error websocket connection")
	}
	if m.writeJSONFunc != nil {
		return m.writeJSONFunc(v)
	}
	return nil
}

func sensitiveDiffCache() notifier.DiffCache {
	beforeQuery := `user.email eq "before@example.com"`
	afterQuery := `user.email eq "after@example.com"`
	enabled := "enabled"
	return notifier.DiffCache{
		Deleted: map[string]flag.Flag{
			"deleted-flag": &flag.InternalFlag{
				Variations: &map[string]*any{"enabled": testconvert.Interface(true)},
				Rules: &[]flag.Rule{
					{Query: &beforeQuery, VariationResult: &enabled},
				},
			},
		},
		Added: map[string]flag.Flag{
			"added-flag": &flag.InternalFlag{
				Variations: &map[string]*any{"enabled": testconvert.Interface(true)},
				Rules: &[]flag.Rule{
					{Query: &afterQuery, VariationResult: &enabled},
				},
			},
		},
		Updated: map[string]notifier.DiffUpdated{
			"updated-flag": {
				Before: &flag.InternalFlag{Rules: &[]flag.Rule{{Query: &beforeQuery}}},
				After:  &flag.InternalFlag{Rules: &[]flag.Rule{{Query: &afterQuery}}},
			},
		},
	}
}

func TestBroadcastFlagChangesPayload(t *testing.T) {
	diff := sensitiveDiffCache()
	tests := []struct {
		name     string
		options  []stream.Option
		expected any
	}{
		{
			name:     "includes flag details by default",
			expected: diff,
		},
		{
			name:    "omits flag details when disabled",
			options: []stream.Option{stream.WithFlagDetails(false)},
			expected: map[string]map[string]struct{}{
				"deleted": {"deleted-flag": {}},
				"added":   {"added-flag": {}},
				"updated": {"updated-flag": {}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			websocketService := stream.NewWebsocketService(tt.options...)
			conn := &mockConn{}
			var received any
			conn.writeJSONFunc = func(v any) error {
				received = v
				return nil
			}
			websocketService.Register(conn, "default")

			websocketService.BroadcastFlagChanges("default", diff)

			actualJSON, err := json.Marshal(received)
			require.NoError(t, err)
			expectedJSON, err := json.Marshal(tt.expected)
			require.NoError(t, err)
			assert.JSONEq(t, string(expectedJSON), string(actualJSON))
		})
	}
}

func TestBroadcastFlagChangesPayload_Dependents(t *testing.T) {
	child := &flag.InternalFlag{DependsOn: &[]flag.FlagDependency{{Name: "parent", Variation: "on"}}}
	childJSON := `{"dependsOn": [{"flag": "parent", "variation": "on"}]}`
	tests := []struct {
		name    string
		options []stream.Option
		diff    notifier.DiffCache
		want    string
	}{
		{
			name: "dependents are sent as updated with their definition",
			diff: notifier.DiffCache{
				Updated:    map[string]notifier.DiffUpdated{"parent": {}},
				Dependents: map[string]flag.Flag{"child": child},
			},
			want: `{"deleted": null, "added": null, "updated": {
				"parent": {"old_value": null, "new_value": null},
				"child": {"old_value": ` + childJSON + `, "new_value": ` + childJSON + `}}}`,
		},
		{
			name:    "only the names of the dependents are sent without flag details",
			options: []stream.Option{stream.WithFlagDetails(false)},
			diff: notifier.DiffCache{
				Deleted:    map[string]flag.Flag{"parent": child},
				Dependents: map[string]flag.Flag{"child": child},
			},
			want: `{"deleted": {"parent": {}}, "added": {}, "updated": {"child": {}}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			updatedBefore := len(tt.diff.Updated)
			var received []byte
			websocketService := stream.NewWebsocketService(tt.options...)
			websocketService.Register(&mockConn{writeJSONFunc: func(v any) (err error) {
				received, err = json.Marshal(v)
				return err
			}}, "default")

			websocketService.BroadcastFlagChanges("default", tt.diff)

			assert.JSONEq(t, tt.want, string(received))
			assert.Len(t, tt.diff.Updated, updatedBefore, "the diff is shared with the other notifiers")
		})
	}
}

func TestBroadcastFlagChanges(t *testing.T) {
	// Create the websocketService instance
	websocketService := stream.NewWebsocketService()

	// Prepare the input data
	diff := notifier.DiffCache{} // You need to define an appropriate DiffCache

	// Create mock connections
	conn1 := &mockConn{}
	conn2 := &mockConn{}

	// Register the mock connections
	websocketService.Register(conn1, "default")
	websocketService.Register(conn2, "default")

	// Set up a flag to track if the WriteJSON function is called on the connections
	conn1WriteJSONCalled := false
	conn2WriteJSONCalled := false

	// Set the function to be executed when WriteJSON is called on the connections
	conn1.writeJSONFunc = func(v any) error {
		conn1WriteJSONCalled = true
		return nil
	}

	conn2.writeJSONFunc = func(v any) error {
		conn2WriteJSONCalled = true
		return nil
	}

	// Call the BroadcastFlagChanges function
	websocketService.BroadcastFlagChanges("default", diff)

	// Allow some time for the WriteJSON functions to be executed
	time.Sleep(time.Millisecond)

	// Assertions
	assert.True(t, conn1WriteJSONCalled, "WriteJSON should be called on conn1")
	assert.True(t, conn2WriteJSONCalled, "WriteJSON should be called on conn2")
}

func TestBroadcastFlagChangesPerFlagset(t *testing.T) {
	tests := []struct {
		name             string
		broadcastFlagset string
		want             map[string]bool
	}{
		{
			name:             "broadcast on flagset-a only reaches flagset-a clients",
			broadcastFlagset: "flagset-a",
			want:             map[string]bool{"a1": true, "a2": true, "b1": false},
		},
		{
			name:             "broadcast on flagset-b only reaches flagset-b clients",
			broadcastFlagset: "flagset-b",
			want:             map[string]bool{"a1": false, "a2": false, "b1": true},
		},
		{
			name:             "broadcast on a flagset without client reaches nobody",
			broadcastFlagset: "flagset-c",
			want:             map[string]bool{"a1": false, "a2": false, "b1": false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			websocketService := stream.NewWebsocketService()
			clients := map[string]string{"a1": "flagset-a", "a2": "flagset-a", "b1": "flagset-b"}
			got := map[string]bool{}
			// the clients of a flagset are written from several goroutines
			var mu sync.Mutex
			for name, flagsetName := range clients {
				got[name] = false
				websocketService.Register(&mockConn{writeJSONFunc: func(_ any) error {
					mu.Lock()
					defer mu.Unlock()
					got[name] = true
					return nil
				}}, flagsetName)
			}

			websocketService.BroadcastFlagChanges(tt.broadcastFlagset, notifier.DiffCache{})

			assert.Equal(t, tt.want, got)
		})
	}
}

// blockedClientFixture is a websocket service with a broadcast on flagset-a stuck on a client
// that does not read: its WriteJSON blocks until release is called, then fails.
type blockedClientFixture struct {
	service stream.WebsocketService
	// received has one channel per healthy client (a1 on flagset-a, b1 on flagset-b).
	received             map[string]chan struct{}
	release              func()
	stalledBroadcastDone chan struct{}
	stalledWrites        *atomic.Int32
}

func newBlockedClientFixture(t *testing.T) *blockedClientFixture {
	t.Helper()
	f := &blockedClientFixture{
		service:              stream.NewWebsocketService(),
		received:             map[string]chan struct{}{"a1": make(chan struct{}, 10), "b1": make(chan struct{}, 10)},
		stalledBroadcastDone: make(chan struct{}),
		stalledWrites:        &atomic.Int32{},
	}
	unblock := make(chan struct{})
	var once sync.Once
	f.release = func() { once.Do(func() { close(unblock) }) }
	t.Cleanup(f.release)

	blocked := make(chan struct{})
	f.service.Register(&mockConn{writeJSONFunc: func(_ any) error {
		if f.stalledWrites.Add(1) == 1 {
			close(blocked)
		}
		<-unblock
		return fmt.Errorf("write timeout")
	}}, "flagset-a")
	f.service.Register(&mockConn{writeJSONFunc: func(_ any) error {
		f.received["a1"] <- struct{}{}
		return nil
	}}, "flagset-a")
	f.service.Register(&mockConn{writeJSONFunc: func(_ any) error {
		f.received["b1"] <- struct{}{}
		return nil
	}}, "flagset-b")

	go func() {
		defer close(f.stalledBroadcastDone)
		f.service.BroadcastFlagChanges("flagset-a", notifier.DiffCache{})
	}()
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("the broadcast never reached the stalled client")
	}
	return f
}

// A client whose WriteJSON blocks, as it does for a client that never reads its socket, must not
// hold back the other clients, the other flagsets, or the registration of connections.
func TestBroadcastFlagChangesBlockedClient(t *testing.T) {
	tests := []struct {
		name string
		// action runs while the broadcast on flagset-a is stuck, it must end in time.
		action func(t *testing.T, f *blockedClientFixture)
	}{
		{
			name: "the other clients of the flagset get the change",
			action: func(_ *testing.T, f *blockedClientFixture) {
				<-f.received["a1"]
			},
		},
		{
			name: "registering and deregistering a connection does not wait",
			action: func(_ *testing.T, f *blockedClientFixture) {
				c := &mockConn{}
				f.service.Register(c, "flagset-b")
				f.service.Deregister(c)
			},
		},
		{
			name: "another flagset can broadcast while a registration is pending",
			action: func(_ *testing.T, f *blockedClientFixture) {
				go f.service.Register(&mockConn{}, "flagset-c")
				time.Sleep(100 * time.Millisecond) // let the registration queue on the lock
				f.service.BroadcastFlagChanges("flagset-b", notifier.DiffCache{})
				<-f.received["b1"]
			},
		},
		{
			name: "the failing client is deregistered once its write ends",
			action: func(t *testing.T, f *blockedClientFixture) {
				f.release()
				<-f.stalledBroadcastDone
				f.service.BroadcastFlagChanges("flagset-a", notifier.DiffCache{})
				assert.Equal(t, int32(1), f.stalledWrites.Load())
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newBlockedClientFixture(t)
			done := make(chan struct{})
			go func() {
				defer close(done)
				tt.action(t, f)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("a client that does not read is blocking the websocket service")
			}
		})
	}
}

func TestWebsocketServiceWriteTimeout(t *testing.T) {
	tests := []struct {
		name string
		opts []stream.Option
		want time.Duration
	}{
		{name: "default", want: 10 * time.Second},
		{name: "set", opts: []stream.Option{stream.WithWriteTimeout(3 * time.Second)}, want: 3 * time.Second},
		{name: "zero keeps the default", opts: []stream.Option{stream.WithWriteTimeout(0)}, want: 10 * time.Second},
		{name: "negative keeps the default", opts: []stream.Option{stream.WithWriteTimeout(-1)}, want: 10 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, stream.NewWebsocketService(tt.opts...).WriteTimeout())
		})
	}
}

func TestDeregister(t *testing.T) {
	// Create the websocketService instance
	websocketService := stream.NewWebsocketService()

	// Create a mock connection
	conn := &mockConn{}

	// Set the function to be executed when WriteJSON is called on the connections
	conn1WriteJSONCalled := false
	conn.writeJSONFunc = func(v any) error {
		conn1WriteJSONCalled = true
		return nil
	}

	// Register the mock connection
	websocketService.Register(conn, "default")

	// Call the Deregister function
	websocketService.Deregister(conn)

	// Call the BroadcastFlagChanges function after deregistering the connection
	diff := notifier.DiffCache{} // You need to define an appropriate DiffCache
	websocketService.BroadcastFlagChanges("default", diff)

	// Allow some time for the WriteJSON function to be executed
	time.Sleep(time.Millisecond)

	// Assertions
	assert.False(t, conn1WriteJSONCalled, "WriteJSON should not be called after deregistering")
}

func TestClose(t *testing.T) {
	// Create the websocketService instance
	websocketService := stream.NewWebsocketService()

	// Create mock connections
	conn1 := &mockConn{}
	conn2 := &mockConn{}

	// Set up a flag to track if the WriteJSON function is called on the connections
	conn1WriteJSONCalled := false
	conn2WriteJSONCalled := false

	// Set the function to be executed when WriteJSON is called on the connections
	conn1.writeJSONFunc = func(v any) error {
		conn1WriteJSONCalled = true
		return nil
	}

	conn2.writeJSONFunc = func(v any) error {
		conn2WriteJSONCalled = true
		return nil
	}

	// Register the mock connections
	websocketService.Register(conn1, "default")
	websocketService.Register(conn2, "default")

	// Call the Close function
	websocketService.Close()

	// Call the BroadcastFlagChanges function after closing the connections
	diff := notifier.DiffCache{} // You need to define an appropriate DiffCache
	websocketService.BroadcastFlagChanges("default", diff)

	// Allow some time for the WriteJSON functions to be executed
	time.Sleep(time.Millisecond)

	// Assertions
	assert.False(t, conn1WriteJSONCalled, "WriteJSON should not be called after closing")
	assert.False(t, conn2WriteJSONCalled, "WriteJSON should not be called after closing")
}

func TestBroadcastFlagChangesDeadLock(t *testing.T) {
	// Create the websocketService instance
	websocketService := stream.NewWebsocketService()
	diff := notifier.DiffCache{} // You need to define an appropriate DiffCache
	conn1 := &mockConn{}

	// the mock will return an error when WriteJSON is called
	// this will trigger the deregister of the connection, and the BroadcastFlagChanges will try to lock the mutex
	// in the past we had a deadlock here (see: https://github.com/thomaspoignant/go-feature-flag/issues/3144)
	conn2 := &mockConn{throwError: true}
	websocketService.Register(conn1, "default")
	websocketService.Register(conn2, "default")
	conn1WriteJSONCalled := false
	conn1.writeJSONFunc = func(v any) error {
		conn1WriteJSONCalled = true
		return nil
	}
	websocketService.BroadcastFlagChanges("default", diff)
	assert.True(t, conn1WriteJSONCalled, "WriteJSON should be called on conn1")

	// We are not testing the error here, we are testing that the function does not deadlock
}
