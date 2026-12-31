package flagfile_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
)

// A release must not move the users who get something else than from, a rollback could not bring them back.
func TestAudienceConflict(t *testing.T) {
	const (
		progressive = "progressiveRollout: {initial: {variation: old, percentage: 0, date: 2020-01-01T00:00:00Z}, " +
			"end: {variation: new, percentage: 5, date: 2020-01-02T00:00:00Z}}"
		constant = "progressiveRollout: {initial: {variation: old, percentage: 5, date: 2020-01-01T00:00:00Z}, " +
			"end: {variation: new, percentage: 5, date: 2020-01-01T00:00:01Z}}"
		other = "progressiveRollout: {initial: {variation: old, percentage: 5, date: 2020-01-01T00:00:00Z}, " +
			"end: {variation: third, percentage: 5, date: 2020-01-01T00:00:01Z}}"
		ramp    = ", state: {status: ramping, step: 0, percentage: 5, since: 2020-01-01T00:00:00Z}"
		stopped = ", state: {status: rolledBack, step: 0, percentage: 0, since: 2020-01-01T00:00:00Z}"
	)
	for name, tt := range map[string]struct {
		serves, state string
		wantFind      string
		wantRamp      string
		wantRollback  string
	}{
		"other variation": {"percentage: {old: 80, third: 20}", "", `serves "third"`, "remove the percentage first",
			"remove the percentage first"},
		"already to":               {"percentage: {old: 90, new: 10}", "", `serves "new"`, `serves "new"`, `serves "new"`},
		"null share":               {"percentage: {old: 100, third: 0, new: 0}", "", "", "", ""},
		"progressive to new":       {progressive, "", "remove it first", "remove it first", "remove it first"},
		"progressive no step":      {"progressiveRollout: {}", "", "remove it first", "remove it first", "remove it first"},
		"state removed":            {constant, "", "", "", ""},
		"other release":            {other, "", "", "", ""},
		"variation is third":       {"variation: third", "", `serves "third"`, `serves "third"`, `serves "third"`},
		"variation is to":          {"variation: new", "", `serves "new"`, `serves "new"`, `serves "new"`},
		"own progressive":          {"variation: old\n    " + progressive, ramp, "", "", ""},
		"percentage is ignored":    {progressive + "\n    percentage: {third: 100}", ramp, "", "", ""},
		"split during the release": {"percentage: {old: 80, third: 20}", ramp, `serves "third"`, `serves "third"`, ""},
		"split after the release":  {"percentage: {old: 80, third: 20}", stopped, "", `serves "third"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			content := []byte("f:\n  variations: {old: 1, new: 2, third: 3}\n  defaultRule:\n    " + tt.serves +
				"\n    guardedRollout: {from: old, to: new, metrics: " + metrics + tt.state + "}\n")
			check := func(err error, want string) {
				t.Helper()
				if want == "" {
					require.NoError(t, err)
					return
				}
				require.ErrorContains(t, err, want)
			}
			check(find(t, content, "yaml", "f", "").Err, tt.wantFind)
			_, err := flagfile.Apply(content, "yaml", "f", "", ramping(5))
			check(err, tt.wantRamp)
			out, err := flagfile.Apply(content, "yaml", "f", "", state(engine.StatusRolledBack))
			check(err, tt.wantRollback)
			if err != nil {
				return
			}
			for _, variation := range serve(t, out, "yaml")["f"] {
				require.Equal(t, "old", variation)
			}
			assert.NoError(t, find(t, out, "yaml", "f", "").Err)
		})
	}
}
