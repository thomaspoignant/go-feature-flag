//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package growthbook

import (
	"encoding/json"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// Contexts implements prove.Reference. The values of each attribute come from the conditions of the document.
func (Reference) Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error) {
	var doc struct {
		Features map[string]*struct {
			Rules []map[string]any `json:"rules"`
		} `json:"features"`
		SavedGroups map[string]any `json:"savedGroups"`
		Bandits     map[string]any `json:"contextualBandits"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	c := &collector{groups: doc.SavedGroups, values: map[string][]any{}, hashes: map[string]bool{"id": true}}
	for _, k := range sortedKeys(doc.Features) {
		f := doc.Features[k]
		if f == nil {
			continue
		}
		for _, r := range f.Rules {
			c.condition("", r["condition"])
			c.hash(r["hashAttribute"])
			filters, _ := r["filters"].([]any)
			for _, x := range filters {
				filter, _ := x.(map[string]any)
				c.hash(filter["attribute"])
			}
		}
	}
	for _, id := range sortedKeys(doc.SavedGroups) {
		if entry, ok := doc.SavedGroups[id].(map[string]any); ok {
			c.condition("", entry["condition"])
			if name, ok := entry["attributeKey"].(string); ok {
				list, _ := entry["values"].([]any)
				c.add(name, list...)
			}
		}
	}
	for _, name := range sortedKeys(doc.Bandits) {
		definition, _ := doc.Bandits[name].(map[string]any)
		contexts, _ := definition["contexts"].([]any)
		for _, x := range contexts {
			context, _ := x.(map[string]any)
			c.condition("", context["condition"])
		}
	}
	return c.user, nil
}

type collector struct {
	groups map[string]any
	values map[string][]any
	names  []string
	hashes map[string]bool
}

func (c *collector) hash(name any) {
	if s, ok := name.(string); ok && s != "" {
		c.hashes[s] = true
	}
}

func (c *collector) add(name string, values ...any) {
	if _, known := c.values[name]; !known {
		c.names = append(c.names, name)
		slices.Sort(c.names)
	}
	c.values[name] = append(c.values[name], values...)
}

// condition collects the values compared with each attribute. at is the attribute whose value is tested, if any.
//
//nolint:gocognit // a recursive walk with one case per operator
func (c *collector) condition(at string, v any) {
	object, ok := v.(map[string]any)
	if !ok {
		if at != "" && v != nil {
			c.add(at, near(v)...)
		}
		return
	}
	for _, k := range sortedKeys(object) {
		arg := object[k]
		list, _ := arg.([]any)
		switch k {
		case "$and", "$or", "$nor":
			for _, x := range list {
				c.condition(at, x)
			}
		case "$all", "$alli":
			c.add(at, any(append([]any{}, list...)))
			for _, x := range list {
				c.condition(at, x)
			}
		case "$in", "$nin", "$ini", "$nini":
			for _, x := range list {
				c.add(at, near(x)...)
			}
		case "$inGroup", "$notInGroup":
			if id, ok := arg.(string); ok {
				entry := c.groups[id]
				if m, ok := entry.(map[string]any); ok {
					entry = m["values"]
				}
				values, _ := entry.([]any)
				c.add(at, values...)
			}
		case "$not":
			c.condition(at, arg)
		case "$size", "$elemMatch", "$exists", "$type", "$savedGroup", "$savedGroups":
		default:
			if strings.HasPrefix(k, "$") {
				if at != "" {
					c.add(at, near(arg)...)
				}
			} else {
				c.condition(k, arg)
			}
		}
	}
}

// near gives a value and others just around it.
func near(v any) []any {
	switch v := v.(type) {
	case float64:
		return []any{v, v - 1, v + 1}
	case string:
		out := []any{v, v, v + "x", strings.ToUpper(v)}
		for _, version := range prove.VersionsNear(v) {
			out = append(out, version)
		}
		return out
	}
	return []any{v}
}

//nolint:gocognit // one step per part of a user; the order of the draws must not change
func (c *collector) user(r *rand.Rand) map[string]any {
	out := map[string]any{}
	for _, name := range []string{"country", "plan", "age", "version", "email", "beta"} {
		if chance(r, 80) {
			out[name] = pick(r, pool(name))
		}
	}
	if chance(r, 80) {
		out["tags"] = some(r, tags, 0, 4)
	}
	if chance(r, 60) {
		nested := object{"age": pick(r, numbers), "id": strconv.Itoa(r.IntN(1000))}
		if chance(r, 60) {
			nested["list"] = some(r, tags, 0, 3)
		}
		out["nested"] = nested
	}
	if chance(r, 60) {
		items := make([]any, r.IntN(4))
		for i := range items {
			items[i] = object{"name": pick(r, tags), "count": r.IntN(4), "list": []any{r.IntN(3)}}
			if chance(r, 10) {
				items[i] = pick(r, tags)
			}
		}
		out["items"] = normal(items)
	}
	if chance(r, 20) {
		out[""] = pick(r, countries)
	}
	if chance(r, 15) {
		list := make([]any, 0, len(c.groups))
		for _, id := range sortedKeys(c.groups) {
			if chance(r, 50) {
				list = append(list, id)
			}
		}
		out["__gb_remoteGroupIds"] = list
	}
	for _, name := range c.names {
		values := c.values[name]
		if len(values) == 0 || !chance(r, 70) {
			continue
		}
		v := pick(r, values)
		first, rest, nested := strings.Cut(name, ".")
		if !nested {
			if _, isList := out[name].([]any); isList && chance(r, 70) {
				if _, ok := v.([]any); !ok {
					v = []any{v, pick(r, values)}
				}
			}
			out[name] = v
		} else if parent, ok := out[first].(map[string]any); ok && !strings.Contains(rest, ".") {
			parent = maps.Clone(parent) // it can come from the document
			parent[rest] = v
			out[first] = parent
		}
	}
	for _, name := range sortedKeys(c.hashes) {
		if _, set := out[name]; set && len(c.values[name]) > 0 && chance(r, 20) {
			continue // a value of the conditions, for the rules that list identifiers
		}
		if chance(r, 93) {
			out[name] = "user-" + strconv.FormatUint(r.Uint64()>>20, 36)
			if chance(r, 20) {
				out[name] = float64(r.IntN(1_000_000))
			}
		} else {
			out[name] = pick(r, nastyIDs)
		}
	}
	return out
}

// normal gives the values the types of encoding/json.
func normal(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

func sortedKeys[T any](m map[string]T) []string { return slices.Sorted(maps.Keys(m)) }
