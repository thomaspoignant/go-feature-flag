package controller

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"go.uber.org/zap"
)

const flagChangeTestdataDir = "../../testdata/goff"

// newFlagChangeCtrl returns a flag change controller on a default flag set that reads a copy of
// flagFile, with the path of the copy. The flags are only refreshed by the test.
func newFlagChangeCtrl(t *testing.T, flagFile string) (*FlagChangeAPICtrl, *ffclient.GoFeatureFlag, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "flags.yaml")
	copyFlagFile(t, flagFile, path)
	flagsetManager, err := service.NewFlagsetManager(&config.Config{
		CommonFlagSet: config.CommonFlagSet{
			PollingInterval: int(time.Hour.Milliseconds()),
			Retrievers:      &[]retrieverconf.RetrieverConf{{Kind: "file", Path: path}},
		},
	}, zap.NewNop(), []notifier.Notifier{}, nil, nil)
	require.NoError(t, err)
	t.Cleanup(flagsetManager.Close)

	ctrl, ok := NewAPIFlagChange(flagsetManager, metric.Metrics{}).(*FlagChangeAPICtrl)
	require.True(t, ok)
	return ctrl, flagsetManager.Default(), path
}

func copyFlagFile(t *testing.T, from, to string) {
	t.Helper()
	content, err := os.ReadFile(from)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(to, content, 0o600))
}

// refreshFlags refreshes the flags until the refresh date changes: on a coarse clock, two
// refreshes can get the same date.
func refreshFlags(t *testing.T, flagset *ffclient.GoFeatureFlag) {
	t.Helper()
	previous := flagset.GetCacheRefreshDate()
	require.Eventually(t, func() bool {
		return flagset.ForceRefresh() && !flagset.GetCacheRefreshDate().Equal(previous)
	}, 5*time.Second, time.Millisecond)
}

func TestFlagChangeAPICtrl_flagChange(t *testing.T) {
	tests := []struct {
		name    string
		offline bool
		// keptDate returns the refresh date of the response already kept, nil when none is kept.
		keptDate func(refreshDate time.Time) time.Time
		// wantKept is true when the response already kept is returned.
		wantKept bool
		// wantStored is true when the response returned is kept for the current refresh date.
		wantStored bool
	}{
		{name: "nothing kept: computed and kept", wantStored: true},
		{
			name:       "kept for the current refresh date: reused",
			keptDate:   func(refreshDate time.Time) time.Time { return refreshDate },
			wantKept:   true,
			wantStored: true,
		},
		{
			name:       "kept for another refresh date: computed again",
			keptDate:   func(refreshDate time.Time) time.Time { return refreshDate.Add(-time.Second) },
			wantStored: true,
		},
		{
			name:     "offline, no refresh date: computed and not kept",
			offline:  true,
			keptDate: func(time.Time) time.Time { return time.Time{} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl, flagset, _ := newFlagChangeCtrl(t, flagChangeTestdataDir+"/config_flags.yaml")
			flagset.SetOffline(tt.offline)
			name, err := ctrl.flagsetManager.FlagSetName("")
			require.NoError(t, err)

			computed, err := (&FlagChangeAPICtrl{responses: map[string]cachedFlagChange{}}).flagChange(name, flagset)
			require.NoError(t, err)
			require.NotEmpty(t, computed.Flags)
			// The response kept has another hash, to tell it apart from a computed one.
			kept := FlagChangeResponse{Hash: computed.Hash + 1, Flags: computed.Flags}
			if tt.keptDate != nil {
				ctrl.responses[name] = cachedFlagChange{
					refreshDate: tt.keptDate(flagset.GetCacheRefreshDate()),
					response:    kept,
				}
			}

			got, err := ctrl.flagChange(name, flagset)
			require.NoError(t, err)
			if tt.wantKept {
				assert.Equal(t, kept, got)
			} else {
				assert.Equal(t, computed, got)
			}
			stored, ok := ctrl.responses[name]
			if tt.wantStored {
				require.True(t, ok)
				assert.Equal(t, got, stored.response)
				assert.True(t, stored.refreshDate.Equal(flagset.GetCacheRefreshDate()))
			} else {
				assert.Equal(t, cachedFlagChange{response: kept}, stored, "a response without refresh date is not stored")
			}
		})
	}
}

// TestFlagChangeAPICtrl_flagChange_refresh checks that the hashes follow the flags when they are
// refreshed.
func TestFlagChangeAPICtrl_flagChange_refresh(t *testing.T) {
	ctrl, flagset, path := newFlagChangeCtrl(t, flagChangeTestdataDir+"/config_flags.yaml")
	name, err := ctrl.flagsetManager.FlagSetName("")
	require.NoError(t, err)

	first, err := ctrl.flagChange(name, flagset)
	require.NoError(t, err)

	refreshFlags(t, flagset)
	sameFlags, err := ctrl.flagChange(name, flagset)
	require.NoError(t, err)
	assert.Equal(t, first, sameFlags, "same flags, same hashes")

	copyFlagFile(t, flagChangeTestdataDir+"/config_flags_v2.yaml", path)
	refreshFlags(t, flagset)
	otherFlags, err := ctrl.flagChange(name, flagset)
	require.NoError(t, err)
	assert.NotEqual(t, first.Hash, otherFlags.Hash, "other flags, other hash")
}

// TestFlagChangeAPICtrl_flagChange_concurrent checks that concurrent requests, with a refresh in
// the middle, all get the same response.
func TestFlagChangeAPICtrl_flagChange_concurrent(t *testing.T) {
	ctrl, flagset, _ := newFlagChangeCtrl(t, flagChangeTestdataDir+"/config_flags.yaml")
	name, err := ctrl.flagsetManager.FlagSetName("")
	require.NoError(t, err)
	want, err := ctrl.flagChange(name, flagset)
	require.NoError(t, err)

	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			got, err := ctrl.flagChange(name, flagset)
			if assert.NoError(t, err) {
				assert.Equal(t, want, got)
			}
		})
	}
	assert.True(t, flagset.ForceRefresh())
	wg.Wait()
}
