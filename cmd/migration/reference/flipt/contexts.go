//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package flipt

import (
	"encoding/json"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
)

type constraint struct {
	Type     string `json:"type"`
	Property string `json:"property"`
	Operator string `json:"operator"`
	Value    string `json:"value"`
	list     []any  // the values of "isoneof", read once
}

type segment struct {
	Match       string       `json:"matchType"`
	Constraints []constraint `json:"constraints"`
}

type users struct {
	audiences   [][]segment
	constraints []constraint
}

// Contexts implements prove.Reference.
func (Reference) Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error) {
	var doc struct {
		Flags []struct {
			Rules []struct {
				Segments []segment `json:"segments"`
			} `json:"rules"`
			Rollouts []struct {
				Segment struct {
					Segments []segment `json:"segments"`
				} `json:"segment"`
			} `json:"rollouts"`
		} `json:"flags"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	u := &users{}
	add := func(list []segment) {
		for i := range list {
			for j := range list[i].Constraints {
				c := &list[i].Constraints[j]
				dec := json.NewDecoder(strings.NewReader(c.Value))
				dec.UseNumber()
				if !strings.HasSuffix(c.Operator, "oneof") || dec.Decode(&c.list) != nil {
					c.list = nil
				}
			}
		}
		u.audiences = append(u.audiences, list)
		for _, s := range list {
			u.constraints = append(u.constraints, s.Constraints...)
		}
	}
	for _, f := range doc.Flags {
		for _, r := range f.Rules {
			add(r.Segments)
		}
		for _, r := range f.Rollouts {
			add(r.Segment.Segments)
		}
	}
	return func(r *rand.Rand) map[string]any { return u.user(&generator{r}) }, nil
}

type person struct {
	id         string
	attributes map[string]string
}

func (u *users) user(g *generator) map[string]any {
	p := &person{id: "user-" + strconv.FormatUint(g.r.Uint64(), 36), attributes: map[string]string{}}
	if g.chance(40) {
		p.id = pick(g, "", "0", "é", "user 1", strings.Repeat("long", 50))
	}
	for _, c := range u.constraints {
		if g.chance(6) {
			g.set(p, c, g.chance(2))
		}
	}
	for range 1 + g.r.IntN(2) {
		if len(u.audiences) > 0 {
			g.satisfy(p, pick(g, u.audiences...))
		}
	}
	if g.chance(20) {
		p.attributes[pick(g, properties...)] = pick(g, odd...)
	}
	return map[string]any{"entityId": p.id, "context": p.attributes, "engine": "client"}
}

// satisfy sets the attributes that make the segments match.
func (g *generator) satisfy(p *person, list []segment) {
	for _, s := range list {
		if s.Match == "ANY_SEGMENT_MATCH_TYPE" && len(s.Constraints) > 0 {
			g.set(p, pick(g, s.Constraints...), true)
			continue
		}
		for _, c := range s.Constraints {
			g.set(p, c, true)
		}
	}
}

// set gives a value to the property of a constraint: one that matches, or one close to it.
func (g *generator) set(p *person, c constraint, match bool) {
	v, ok := g.value(c, match)
	switch {
	case c.Type == "ENTITY_ID_CONSTRAINT_COMPARISON_TYPE":
		p.id = v
	case ok:
		p.attributes[c.Property] = v
	default:
		delete(p.attributes, c.Property)
	}
}

func (g *generator) value(c constraint, match bool) (string, bool) {
	if !match && g.chance(4) {
		return pick(g, odd...), !g.chance(3)
	}
	switch c.Operator {
	case "empty", "notpresent":
		return pick(g, "", "x"), !match || g.chance(3)
	case "notempty", "present":
		return pick(g, "x", " ", "1", "true"), match
	case "true", "false":
		if match {
			return c.Operator, true
		}
		return pick(g, "true", "false", "1", "0", "TRUE", "t"), true
	case "prefix":
		return c.Value + pick(g, "", "z"), true
	case "suffix":
		return pick(g, "", "z") + c.Value, true
	case "contains", "notcontains":
		if match == (c.Operator == "contains") {
			return "y" + c.Value + "z", true
		}
		return pick(g, odd...), true
	case "isoneof", "isnotoneof":
		if len(c.list) > 0 && (match == (c.Operator == "isoneof") || g.chance(3)) {
			switch v := pick(g, c.list...).(type) {
			case string:
				return v, true
			case json.Number:
				return v.String(), true
			}
		}
	}
	if n, err := strconv.ParseFloat(c.Value, 64); err == nil && strings.HasPrefix(c.Type, "NUMBER") {
		if match && strings.Contains(c.Operator, "eq") {
			return strconv.FormatFloat(n, 'f', -1, 64), true
		}
		return strconv.FormatFloat(n+pick(g, 0, 0, 1, -1, 5, -5, 0.5), 'f', -1, 64), true
	}
	if t, err := time.Parse(time.RFC3339, c.Value); err == nil {
		t = t.Add(pick(g, 0, 0, time.Second, -time.Second, 24*time.Hour, -24*time.Hour, 400*time.Millisecond))
		return t.In(pick(g, time.UTC, time.FixedZone("", 2*3600), time.FixedZone("", -5400))).
			Format(pick(g, time.RFC3339, time.RFC3339Nano)), true
	}
	if g.chance(4) {
		return pick(g, odd...), true
	}
	return c.Value, true
}
