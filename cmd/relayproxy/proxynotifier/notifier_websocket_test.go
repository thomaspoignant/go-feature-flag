package proxynotifier_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/proxynotifier"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
	"github.com/thomaspoignant/go-feature-flag/notifier"
)

type mockWebsocketService struct {
	internalDiff notifier.DiffCache
	flagsetName  string
	nbConnection int
}

func (m *mockWebsocketService) Register(_ stream.WebsocketConnector, _ string) {
	m.nbConnection++
}

func (m *mockWebsocketService) Deregister(_ stream.WebsocketConnector) {
	m.nbConnection--
}

func (m *mockWebsocketService) Close() {
	m.nbConnection = 0
}

func (m *mockWebsocketService) WaitForCleanup(_ time.Duration) error {
	// Mock implementation - just return nil immediately
	return nil
}

func (m *mockWebsocketService) WriteTimeout() time.Duration {
	return 0
}

func (m *mockWebsocketService) BroadcastFlagChanges(flagsetName string, diff notifier.DiffCache) {
	m.flagsetName = flagsetName
	m.internalDiff = diff
}

func TestNotify(t *testing.T) {
	// Create a mock WebsocketService
	mockService := &mockWebsocketService{}

	// Create the notifierWebsocket instance with the mock service
	n := proxynotifier.NewNotifierWebsocket(mockService, "my-flagset")

	// Prepare the input data
	diff := notifier.DiffCache{
		Deleted: map[string]flag.Flag{
			"flag-1": &flag.InternalFlag{
				Variations: &map[string]*any{
					"A": testconvert.Interface(true),
					"B": testconvert.Interface(false),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
			},
		},
		Added: map[string]flag.Flag{
			"flag-2": &flag.InternalFlag{
				Variations: &map[string]*any{
					"A": testconvert.Interface(true),
					"B": testconvert.Interface(false),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
			},
		},
		Updated: map[string]notifier.DiffUpdated{
			"my-flag": {
				Before: &flag.InternalFlag{
					Variations: &map[string]*any{
						"A": testconvert.Interface(true),
						"B": testconvert.Interface(false),
					},
					DefaultRule: &flag.Rule{
						VariationResult: testconvert.String("A"),
					},
				},
				After: &flag.InternalFlag{
					Variations: &map[string]*any{
						"A": testconvert.Interface(true),
						"B": testconvert.Interface(false),
					},
					DefaultRule: &flag.Rule{
						VariationResult: testconvert.String("B"),
					},
				},
			},
		},
	}

	// Call the Notify function
	err := n.Notify(diff)

	// Assertions
	assert.NoError(t, err)
	assert.Equal(t, diff, mockService.internalDiff)
	assert.Equal(t, "my-flagset", mockService.flagsetName)
}
