package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
)

// The reload applies every API-key change, so a reconciled config should never hold a key twice;
// resolveNamedAPIKeyRouting still fails closed if it does, and skips flagsets without a client.
func TestResolveNamedAPIKeyRouting(t *testing.T) {
	running := map[string]*ffclient.GoFeatureFlag{"fs-a": nil, "fs-b": nil}
	tests := []struct {
		name           string
		reconciled     map[string]config.FlagSet
		wantAssigned   map[string]string
		wantCollisions []string
	}{
		{
			name: "every key routes to its flagset",
			reconciled: map[string]config.FlagSet{
				"fs-a": {Name: "fs-a", APIKeys: []string{"k-a"}},
				"fs-b": {Name: "fs-b", APIKeys: []string{"k-b"}},
			},
			wantAssigned: map[string]string{"k-a": "fs-a", "k-b": "fs-b"},
		},
		{
			name: "a key on two flagsets routes nowhere",
			reconciled: map[string]config.FlagSet{
				"fs-a": {Name: "fs-a", APIKeys: []string{"k-a", "k-shared"}},
				"fs-b": {Name: "fs-b", APIKeys: []string{"k-b", "k-shared"}},
			},
			wantAssigned:   map[string]string{"k-a": "fs-a", "k-b": "fs-b"},
			wantCollisions: []string{"k-shared"},
		},
		{
			name: "a flagset without a running client gets no route",
			reconciled: map[string]config.FlagSet{
				"fs-a":     {Name: "fs-a", APIKeys: []string{"k-a"}},
				"fs-stale": {Name: "fs-stale", APIKeys: []string{"k-stale"}},
			},
			wantAssigned: map[string]string{"k-a": "fs-a"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assigned, collisions := resolveNamedAPIKeyRouting(tt.reconciled, running)
			assert.Equal(t, tt.wantAssigned, assigned)
			keys := make([]string, 0, len(collisions))
			for k := range collisions {
				keys = append(keys, k)
			}
			assert.ElementsMatch(t, tt.wantCollisions, keys)
		})
	}
}
