//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package statsig

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"slices"
	"strings"

	sdk "github.com/statsig-io/go-sdk"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// Some answers cannot be compared: the groups that an autotune draws at random.

// loadedDocument is what the reasons not to compare need to know of a document.
type loadedDocument struct {
	autotunes map[string]*loadedAutotune // by kind and name, like "autotune:new"
}

type loadedAutotune struct {
	Enabled    bool          `json:"enabled"`
	Salt       string        `json:"salt"`
	IDType     string        `json:"idType"`
	SampleRate float64       `json:"sampleRate"`
	Gate       string        `json:"targetingGateName"`
	Groups     []loadedGroup `json:"groups"`
	Config     map[string]struct {
		Records     int64          `json:"records"`
		Numerical   map[string]any `json:"weightsNumerical"`
		Categorical map[string]any `json:"weightsCategorical"`
	} `json:"config"`
}

type loadedGroup struct {
	ID string `json:"id"`
}

// parseDocument returns nil for a document that it cannot read.
func parseDocument(raw []byte) *loadedDocument {
	var d struct {
		Autotunes map[string]*loadedAutotune `json:"cmab_configs"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return nil
	}
	out := &loadedDocument{autotunes: map[string]*loadedAutotune{}}
	for name, a := range d.Autotunes {
		if a != nil {
			if a.Salt == "" {
				a.Salt = name
			}
			out.autotunes["autotune:"+name] = a
		}
	}
	return out
}

// Skip implements prove.Skipper.
func (e *evaluator) Skip(flag string, user map[string]any) (why string, sdk bool) {
	if e.doc == nil {
		return "", false
	}
	a := e.doc.autotunes[flag]
	if a == nil || !a.Enabled || a.Config == nil || !a.draws(user) {
		return "", false
	}
	if a.Gate != "" && !e.clientFor(flag, user).GetGateWithExposureLoggingDisabled(ParseUser(user), a.Gate).Value {
		return "", false // the default value
	}
	return prove.Drawn, false
}

// draws tells if the group of a user can be another one at the next evaluation, once trained: the user explores, or no
// group has a score. It has the sums of the SDK, which can give all the places to one group, or leave some to no group.
func (a *loadedAutotune) draws(user map[string]any) bool {
	u := ParseUser(user)
	if u.UserID == "" && len(u.CustomIDs) == 0 {
		return false // the SDK refuses this user
	}
	possible := 0
	if a.explores(u) {
		total, sum, taken := 0.0, 0.0, 0.0
		for _, g := range a.Groups {
			total += 1 / a.count(g.ID)
		}
		for _, g := range a.Groups {
			sum += 1 / (a.count(g.ID) / total)
			if taken < 1 && sum > taken {
				possible, taken = possible+1, sum
			}
		}
		if taken >= 1 {
			return possible > 1
		}
	}
	hasScore := slices.ContainsFunc(a.Groups, func(g loadedGroup) bool {
		c := a.Config[g.ID]
		return len(c.Numerical)+len(c.Categorical) > 0
	})
	return possible > 0 || !hasScore && len(a.Groups) > 1
}

// count is how many times a group was tried, and one more.
func (a *loadedAutotune) count(group string) float64 { return 1 + float64(a.Config[group].Records) }

func (a *loadedAutotune) explores(u sdk.User) bool {
	const places = 10_000
	id := u.UserID
	if a.IDType != "" && !strings.EqualFold(a.IDType, "userid") {
		var ok bool
		if id, ok = u.CustomIDs[a.IDType]; !ok {
			id = u.CustomIDs[strings.ToLower(a.IDType)]
		}
	}
	sum := sha256.Sum256([]byte(a.Salt + "." + id))
	return float64(binary.BigEndian.Uint64(sum[:8])%places) < a.SampleRate*places
}
