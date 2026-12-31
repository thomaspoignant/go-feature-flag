package flagsmith

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

type condition struct {
	Operator string  `json:"operator"`
	Value    *string `json:"value"`
	Property string  `json:"property_"`
	list     []any   // the values of "IN", read once
}

// listIn reads the list of "IN", in JSON or with commas.
func listIn(text string) []any {
	var list []any
	if json.Unmarshal([]byte(text), &list) != nil {
		for s := range strings.SplitSeq(text, ",") {
			list = append(list, s)
		}
	}
	return list
}

// prepare reads the lists of the conditions.
func prepare(list []rule) {
	for i := range list {
		for j := range list[i].Conditions {
			if c := &list[i].Conditions[j]; c.Operator == "IN" && c.Value != nil {
				c.list = listIn(*c.Value)
			}
		}
		prepare(list[i].Rules)
	}
}

type rule struct {
	Type       string      `json:"type"`
	Rules      []rule      `json:"rules"`
	Conditions []condition `json:"conditions"`
}

type users struct {
	segments    [][]rule
	conditions  []condition
	identifiers []string
}

// Contexts implements prove.Reference.
func (Reference) Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error) {
	var env struct {
		Project struct {
			Segments []struct {
				Rules []rule `json:"rules"`
			} `json:"segments"`
		} `json:"project"`
		Identities []struct {
			Identifier string `json:"identifier"`
		} `json:"identity_overrides"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	u := &users{}
	for _, s := range env.Project.Segments {
		prepare(s.Rules)
		u.segments = append(u.segments, s.Rules)
		u.collect(s.Rules)
	}
	for _, i := range env.Identities {
		u.identifiers = append(u.identifiers, i.Identifier)
	}
	goSDK := python() == ""
	return func(r *rand.Rand) map[string]any { return u.user(&generator{r: r, goSDK: goSDK}) }, nil
}

func (u *users) collect(list []rule) {
	for _, r := range list {
		u.conditions = append(u.conditions, r.Conditions...)
		u.collect(r.Rules)
	}
}

func (u *users) user(g *generator) map[string]any {
	ctx := obj{}
	if g.goSDK {
		ctx["engine"] = "go"
	}
	if g.chance(20) {
		return ctx // the flags of the environment, without a user
	}
	ctx["identifier"] = "user-" + strconv.FormatUint(g.r.Uint64(), 36)
	if g.chance(12) && len(u.identifiers) > 0 {
		id := pick(g, u.identifiers...)
		if g.goSDK && g.chance(4) {
			id, _, _ = strings.Cut(id, ",")
		}
		ctx["identifier"] = id
	}
	traits := obj{}
	for _, c := range u.conditions {
		if g.chance(3) {
			u.set(g, ctx, traits, c, g.chance(2))
		}
	}
	for range 1 + g.r.IntN(2) {
		if len(u.segments) > 0 {
			u.satisfy(g, ctx, traits, u.segments[g.r.IntN(len(u.segments))])
		}
	}
	if g.chance(20) {
		traits[pick(g, traitNames...)] = pick(g, odd...)
	}
	ctx["traits"] = traits
	return ctx
}

// satisfy sets the traits that make the rules match.
func (u *users) satisfy(g *generator, ctx, traits obj, list []rule) {
	for _, r := range list {
		switch r.Type {
		case "ALL":
			for _, c := range r.Conditions {
				u.set(g, ctx, traits, c, true)
			}
			u.satisfy(g, ctx, traits, r.Rules)
		case "ANY":
			if len(r.Conditions) > 0 {
				u.set(g, ctx, traits, pick(g, r.Conditions...), true)
			}
			if len(r.Rules) > 0 {
				u.satisfy(g, ctx, traits, []rule{pick(g, r.Rules...)})
			}
		default:
			for _, c := range r.Conditions {
				u.set(g, ctx, traits, c, false)
			}
		}
	}
}

// set gives a value to the property of a condition: one that matches, or one close to it.
func (u *users) set(g *generator, ctx, traits obj, c condition, match bool) {
	name := c.Property
	if rest, ok := strings.CutPrefix(name, "$.identity.traits"); ok {
		name = strings.Trim(rest, ".[]'\"")
		if json.Unmarshal([]byte(`"`+strings.ReplaceAll(strings.ReplaceAll(name, `\'`, "'"), `\"`, `"`)+`"`), &name) != nil {
			name = strings.ReplaceAll(name, `\"`, `"`)
		}
	} else if name == "$.identity.identifier" && c.Value != nil && match && g.chance(3) {
		ctx["identifier"] = pick(g, strings.Split(*c.Value, ",")...)
		return
	} else if strings.HasPrefix(name, "$.") || name == "" {
		return
	}
	value := ""
	if c.Value != nil {
		value = *c.Value
	}
	if c.Operator == "IS_NOT_SET" == match && (c.Operator == "IS_NOT_SET" || c.Operator == "IS_SET") {
		delete(traits, name)
		return
	}
	if !match && g.chance(3) {
		delete(traits, name)
		return
	}
	traits[name] = g.close(c.Operator, value, c.list, match)
}

func (g *generator) close(operator, value string, list []any, match bool) any {
	if v, ok := strings.CutSuffix(value, ":semver"); ok {
		if match && g.chance(2) {
			return v
		}
		if near := prove.VersionsNear(v); len(near) > 0 && g.chance(2) {
			return pick(g, near...)
		}
		return pick(g, versions...)
	}
	switch operator {
	case "IN":
		if match && len(list) > 0 {
			return g.typed(fmt.Sprint(pick(g, list...)))
		}
	case "MODULO":
		return g.typed(strconv.Itoa(g.r.IntN(12) - 4))
	case "REGEX":
		return pick(g, texts...)
	case "CONTAINS", "NOT_CONTAINS":
		if match == (operator == "CONTAINS") {
			return "x" + value + "y"
		}
		return pick(g, texts...)
	case "PERCENTAGE_SPLIT", "IS_SET":
		return pick(g, odd...)
	}
	if f, err := strconv.ParseFloat(value, 64); err == nil && g.r.IntN(3) > 0 {
		delta := pick(g, 0, 1, -1, 0.5, 10, -10)
		return g.typed(strconv.FormatFloat(f+delta, 'f', -1, 64))
	}
	if match && g.chance(2) {
		return g.typed(value)
	}
	return pick(g, odd...)
}

// typed gives a number, a boolean or a text written the same way.
func (g *generator) typed(s string) any {
	if g.chance(3) {
		return s
	}
	switch s {
	case "true", "True":
		return true
	case "false", "False":
		return false
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f < 1e18 && f > -1e18 {
		return f
	}
	return s
}
