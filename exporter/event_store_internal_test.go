package exporter

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/testutils"
)

func Test_lowestOffset(t *testing.T) {
	notExported := &consumer{Offset: minOffset}
	exported := &consumer{Offset: 5}
	tests := []struct {
		name      string
		consumers []*consumer
		want      int64
		wantFound bool
	}{
		{
			name:      "consumer that has not exported yet comes first",
			consumers: []*consumer{notExported, exported},
			want:      minOffset,
			wantFound: true,
		},
		{
			name:      "consumer that has not exported yet comes last",
			consumers: []*consumer{exported, notExported},
			want:      minOffset,
			wantFound: true,
		},
		{
			name:      "all consumers have exported",
			consumers: []*consumer{exported, {Offset: 7}},
			want:      5,
			wantFound: true,
		},
		{
			name:      "no consumer",
			consumers: nil,
			wantFound: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found := lowestOffset(slices.Values(tt.consumers))
			assert.Equal(t, tt.wantFound, found)
			if tt.wantFound {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func Test_cleanQueueKeepsEventsOfConsumerThatNeverExported(t *testing.T) {
	store, ok := NewEventStore[testutils.ExportableMockEvent](time.Hour).(*eventStoreImpl[testutils.ExportableMockEvent])
	require.True(t, ok)
	defer store.Stop()

	fastConsumers := []string{"fast1", "fast2", "fast3", "fast4", "fast5", "fast6", "fast7", "fast8", "fast9"}
	store.AddConsumer("not-exported")
	for _, name := range fastConsumers {
		store.AddConsumer(name)
	}
	for range 5 {
		store.Add(testutils.NewExportableMockEvent("Hello"))
	}
	for _, name := range fastConsumers {
		err := store.ProcessPendingEvents(name,
			func(context.Context, []testutils.ExportableMockEvent) error { return nil })
		require.NoError(t, err)
	}

	// Map iteration order is unspecified; repeated passes sample several
	// orders. Test_lowestOffset covers both orders deterministically.
	for range 20 {
		store.cleanQueue()
	}

	received := 0
	err := store.ProcessPendingEvents("not-exported",
		func(_ context.Context, events []testutils.ExportableMockEvent) error {
			received = len(events)
			return nil
		})
	require.NoError(t, err)
	assert.Equal(t, 5, received, "events were removed before every consumer exported them")

	store.cleanQueue()
	assert.Equal(t, int64(0), store.GetTotalEventCount())
}
