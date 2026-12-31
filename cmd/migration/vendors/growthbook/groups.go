package growthbook

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Fields of Segment.Extra and SegmentRule.Extra.
const (
	extraType         = "type"
	extraAttribute    = "attributeKey"  // remote saved group
	extraValuesFrom   = "valuesFrom"    // remote saved group
	extraVersion      = "banditVersion" // contextual bandit
	extraLeaf         = "leafId"        // rule of a contextual bandit
	extraWeights      = "weights"       // rule of a contextual bandit
	remoteIDs         = "__gb_remoteGroupIds"
	banditKeyPrefix   = "contextualBandit:"
	groupValues       = "values"           // first format: a list of values, for "inGroup" only
	groupList         = "list"             // values of an attribute
	groupCondition    = "condition"        // any condition
	groupRemote       = "remote"           // the application knows the members
	groupBandit       = "contextualBandit" // not a saved group: the rules give the weights of an experiment
	groupUnknownStart = "unknown:"
)

// fieldType is the field of a saved group in the document, whose values are groupList, groupCondition and groupRemote.
const fieldType = "type"

// group is a compiled saved group.
type group struct {
	kind string
	// in is set when the group is a list.
	in        func(any) bool
	path      []string
	attribute any
	test      test
}

func (d *dialect) group(id string, scope engine.Scope) (*group, error) {
	if g, ok := d.groups[id]; ok {
		return g, nil
	}
	def := scope.File.Segments[id]
	if def == nil || def.Extra[extraType] == groupBandit {
		return nil, nil //nolint:nilnil // a missing group is not an error
	}
	// Registered before its conditions are read, as they can use the same group.
	g := &group{kind: groupCondition}
	d.groups[id] = g
	if kind, ok := def.Extra[extraType].(string); ok {
		g.kind = kind
	}
	switch {
	case g.kind == groupValues || g.kind == groupList:
		c, err := listCondition(def)
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", id, err)
		}
		g.in, g.path = membership(c.Values, false), attributePath(c)
	case g.kind == groupCondition:
		c := segmentCondition(def)
		t, err := d.compile(&c, engine.Scope{File: scope.File, Segment: id})
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", id, err)
		}
		g.test = t
	case g.kind == groupRemote:
		g.attribute = def.Extra[extraAttribute]
	case !strings.HasPrefix(g.kind, groupUnknownStart):
		return nil, fmt.Errorf("segment %q: unknown type %q", id, g.kind)
	}
	return g, nil
}

func listCondition(def *flagfile.Segment) (*flagfile.Condition, error) {
	if len(def.Rules) == 1 && !def.Rules[0].Exclude {
		if c := def.Rules[0].If; c != nil && c.Op == "in" {
			return c, nil
		}
	}
	return nil, errors.New(`a list has exactly one rule, with the operator "in"`)
}

// segmentCondition writes the rules of a segment as one condition: the first rule that matches decides.
func segmentCondition(def *flagfile.Segment) flagfile.Condition {
	out := flagfile.Condition{Op: opNever}
	for i := len(def.Rules) - 1; i >= 0; i-- {
		var c flagfile.Condition
		if def.Rules[i].If != nil {
			c = *def.Rules[i].If
		}
		switch {
		case def.Rules[i].Exclude:
			out = flagfile.Condition{All: []flagfile.Condition{{Not: &c}, out}}
		case out.Op == opNever:
			out = c
		default:
			out = flagfile.Condition{Any: []flagfile.Condition{c, out}}
		}
	}
	return out
}

func (d *dialect) compileInGroup(c *flagfile.Condition, scope engine.Scope) (test, error) {
	id, err := oneText(c)
	if err != nil {
		return nil, err
	}
	g, err := d.group(id, scope)
	if err != nil {
		return nil, err
	}
	want := c.Op == opInGroup
	return func(_ *state, v any) result {
		switch {
		case g == nil:
			return resultOf(!want)
		case g.kind == groupRemote || strings.HasPrefix(g.kind, groupUnknownStart):
			return unknown
		case g.in == nil:
			return no
		}
		return resultOf(g.in(v) == want)
	}, nil
}

func (d *dialect) compileSavedGroup(c *flagfile.Condition, scope engine.Scope) (test, error) {
	id, err := oneText(c)
	if err != nil {
		return nil, fmt.Errorf("operator %q: %w", c.Op, err)
	}
	g, err := d.group(id, scope)
	if err != nil {
		return nil, err
	}
	path := attributePath(c)
	return func(s *state, v any) result {
		switch {
		case g == nil || g.kind == groupValues || slices.Contains(s.groups, id):
			return no
		case strings.HasPrefix(g.kind, groupUnknownStart):
			return unknown
		case g.kind == groupRemote:
			if path != nil && c.Attribute != g.attribute {
				return no
			}
			ids, _ := lookup(v, []string{remoteIDs}).([]any)
			return resultOf(slices.Contains(ids, any(id)))
		case g.kind == groupList:
			p := path
			if p == nil {
				p = g.path
			}
			return resultOf(p != nil && g.in(lookup(v, p)))
		}
		s.groups = append(s.groups, id)
		r := g.test(s, v)
		s.groups = s.groups[:len(s.groups)-1]
		return r
	}, nil
}

// bandit is a compiled contextual bandit: the first context of the user gives the weights of the variations.
type bandit struct {
	tests  []test
	values [][]float64
}

func findBandit(file *flagfile.File, name string) *flagfile.Segment {
	for _, s := range file.Segments {
		if s != nil && s.Name == name && s.Extra[extraType] == groupBandit {
			return s
		}
	}
	return nil
}

func (d *dialect) bandit(name string, scope engine.Scope) (*bandit, error) {
	if b, ok := d.bandits[name]; ok {
		return b, nil
	}
	def := findBandit(scope.File, name)
	if def == nil {
		return nil, nil //nolint:nilnil // the weights of the split are used
	}
	b := &bandit{}
	for i, r := range def.Rules {
		c := r.If
		if c == nil {
			c = &flagfile.Condition{}
		}
		t, err := d.compile(c, engine.Scope{File: scope.File, Segment: name})
		if err != nil {
			return nil, fmt.Errorf("contextual bandit %q, rule %d: %w", name, i+1, err)
		}
		b.tests = append(b.tests, t)
		b.values = append(b.values, leafWeights(r))
	}
	d.bandits[name] = b
	return b, nil
}

// leafWeights gives nil when the SDK would not use the weights of this context.
func leafWeights(r flagfile.SegmentRule) []float64 {
	if r.Extra[extraLeaf] == nil {
		return nil
	}
	list, _ := plain(r.Extra[extraWeights]).([]any)
	out := make([]float64, len(list))
	for i, v := range list {
		n, ok := v.(float64)
		if !ok {
			return nil
		}
		out[i] = n
	}
	return out
}

// weights gives nil when the weights of the split must be used.
func (b *bandit) weights(e *engine.Eval, count int) []float64 {
	for i, t := range b.tests {
		switch t(&state{eval: e}, e.Prepared) {
		case broken:
			return nil
		case yes:
			if validWeights(b.values[i], count) {
				return b.values[i]
			}
			return nil
		}
	}
	return nil
}
