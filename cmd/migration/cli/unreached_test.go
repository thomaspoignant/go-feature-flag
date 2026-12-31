package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

func TestPrintUnreached(t *testing.T) {
	const exercised = "Every rule and every outcome that a user can reach was exercised at least once."
	tests := []struct {
		name          string
		parts         []prove.Unreached
		contains, not []string
	}{
		{"everything", nil, []string{exercised}, []string{"No user"}},
		{"only impossible ones", []prove.Unreached{{Part: "rule 1", Why: "its weight is 0", Certain: true}},
			[]string{exercised, "No user can reach these parts:\n  flag: rule 1, its weight is 0"}, []string{"limit"}},
		{"left out", []prove.Unreached{{Part: "rule 1 (left out)", Why: prove.NotFound}},
			[]string{"No user was found for these parts, so they are not proven:\n  flag: rule 1 (left out)"},
			[]string{exercised, "limit", "can reach"}},
		{"not searched", []prove.Unreached{{Part: "rule 1", Why: prove.NotSearched}, {Part: "rule 2", Why: prove.NotFound}},
			[]string{"  flag: rule 1, rule 2\n", "For 1 of these parts, the search for a reason stopped at its limit"},
			[]string{exercised, "can reach these parts"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			printUnreached(&out, &prove.Report{Flags: map[string]*prove.FlagReport{"flag": {Unreached: tt.parts}}})
			for _, text := range tt.contains {
				assert.Contains(t, out.String(), text)
			}
			for _, text := range tt.not {
				assert.NotContains(t, out.String(), text)
			}
		})
	}
}
