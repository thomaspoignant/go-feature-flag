//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package configcat

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

type configJSON struct {
	Settings map[string]struct {
		Attribute string `json:"a"`
		Rules     []struct {
			Conditions []struct {
				User *condition `json:"u"`
			} `json:"c"`
		} `json:"r"`
	} `json:"f"`
	Segments []struct {
		Conditions []*condition `json:"r"`
	} `json:"s"`
}

type condition struct {
	Attribute  string   `json:"a"`
	Comparator int      `json:"c"`
	Text       *string  `json:"s"`
	Number     *float64 `json:"d"`
	List       []string `json:"l"`
}

// Contexts implements prove.Reference.
//
//nolint:funlen,gocognit,gocyclo // one step per part of a user; the order of the draws must not change
func (Reference) Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error) {
	var d configJSON
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	// The usual values come first, then the ones of the document.
	pool := map[string][]any{
		"Email": emails, "Country": countries, "Plan": plans, "Version": versions, "Age": slices.Concat(numbers, numberTexts),
		"Signup": dates, "Tags": tags, "Vip": {true, false, "true"},
	}
	arrays := map[string]bool{"Tags": true}
	add := func(c *condition) {
		if c == nil {
			return
		}
		var values []any
		if c.Text != nil {
			values = append(values, *c.Text, *c.Text+"x")
			for _, version := range prove.VersionsNear(*c.Text) {
				values = append(values, version)
			}
		}
		if n := c.Number; n != nil {
			values = append(values, *n, *n-1, *n+1, fmt.Sprint(*n))
		}
		for _, s := range c.List {
			values = append(values, s, "x"+s, s+"x")
			for _, version := range prove.VersionsNear(s) {
				values = append(values, version)
			}
		}
		pool[c.Attribute] = append(slices.Clone(pool[c.Attribute]), values...)
		if c.Comparator == 26 || c.Comparator == 27 || c.Comparator >= 34 {
			arrays[c.Attribute] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(d.Settings)) {
		s := d.Settings[key]
		if s.Attribute != "" && pool[s.Attribute] == nil {
			pool[s.Attribute] = []any{"a", "b", 3.0}
		}
		for _, r := range s.Rules {
			for _, c := range r.Conditions {
				add(c.User)
			}
		}
	}
	for _, s := range d.Segments {
		for _, c := range s.Conditions {
			add(c)
		}
	}
	fromRules := pool["Identifier"]
	delete(pool, "Identifier")
	delete(pool, "Missing")
	names := slices.Sorted(maps.Keys(pool))
	for _, name := range names {
		if len(pool[name]) == 0 { // only compared with empty lists
			pool[name] = []any{"a", ""}
		}
	}
	return func(r *rand.Rand) map[string]any {
		if r.IntN(200) == 0 {
			return nil // no User Object
		}
		out := map[string]any{"Identifier": identifier(r)}
		switch r.IntN(8) {
		case 0:
			if len(fromRules) > 0 {
				out["Identifier"] = fromRules[r.IntN(len(fromRules))]
			}
		case 1:
			out["Identifier"] = fmt.Sprintf("%x", r.Uint64())
		}
		switch r.IntN(150) {
		case 0:
			delete(out, "Identifier")
		case 1:
			out["Identifier"] = 42.0
		}
		for _, name := range names {
			switch {
			case r.IntN(8) == 0:
			case arrays[name] && r.IntN(4) != 0:
				out[name] = list(r, pool[name])
			case name != "Version" && r.IntN(3) == 0: // spread between the percentage options
				if out[name] = any(fmt.Sprintf("%x", r.Uint32())); name == "Age" || name == "Signup" {
					out[name] = float64(r.IntN(1e6)) / 8
				}
			default:
				out[name] = pool[name][r.IntN(len(pool[name]))]
			}
			if r.IntN(200) == 0 {
				out[name] = []any{nil, true, []any{1.0}, map[string]any{"a": 1.0}, 7.0, []any{"a", nil}}[r.IntN(6)]
			}
		}
		return out
	}, nil
}

func list(r *rand.Rand, values []any) []any {
	out := []any{}
	for range r.IntN(3) {
		if s, ok := values[r.IntN(len(values))].(string); ok {
			out = append(out, s)
		}
	}
	return out
}
