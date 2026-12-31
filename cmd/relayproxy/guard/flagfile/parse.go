package flagfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"gopkg.in/yaml.v3"
)

// flagEntry decodes a flag and keeps its error, so that a broken flag does not hide the others.
type flagEntry struct {
	def     flagDef
	err     error
	guarded bool // a flag that can't be decoded mentions a guardedRollout
}

// flagDef has the fields of a flag that matter to a guarded rollout.
type flagDef struct {
	Variations  map[string]any `json:"variations" yaml:"variations"`
	Targeting   []ruleDef      `json:"targeting" yaml:"targeting"`
	DefaultRule *ruleDef       `json:"defaultRule" yaml:"defaultRule"`
	Disable     bool           `json:"disable" yaml:"disable"`
	Scheduled   []stepDef      `json:"scheduledRollout" yaml:"scheduledRollout"`
}

type stepDef struct {
	Targeting   []ruleDef `json:"targeting" yaml:"targeting"`
	DefaultRule *ruleDef  `json:"defaultRule" yaml:"defaultRule"`
}

type ruleDef struct {
	Name        string                   `json:"name" yaml:"name"`
	Variation   string                   `json:"variation" yaml:"variation"`
	Percentage  map[string]float64       `json:"percentage" yaml:"percentage"`
	Progressive *flag.ProgressiveRollout `json:"progressiveRollout" yaml:"progressiveRollout"`
	Disable     bool                     `json:"disable" yaml:"disable"`
	Guarded     *guardedDef              `json:"guardedRollout" yaml:"guardedRollout"`
}

// serves is true when the rule says which variation to serve.
func (r ruleDef) serves() bool {
	return r.Variation != "" || r.Percentage != nil || r.Progressive != nil
}

// guardedDef decodes a guardedRollout and keeps its error.
type guardedDef struct {
	plan plan.GuardedRollout
	err  error
}

func parseFlags(content []byte, format string) (map[string]*flagEntry, error) {
	var flags map[string]*flagEntry
	var err error
	if format == formatJSON {
		err = json.Unmarshal(content, &flags)
	} else {
		err = yaml.Unmarshal(content, &flags)
	}
	if err != nil {
		return nil, fmt.Errorf("could not parse the flag file (%s): %w", format, err)
	}
	return flags, nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (e *flagEntry) UnmarshalJSON(b []byte) error {
	e.err = json.Unmarshal(b, &e.def)
	e.guarded = bytes.Contains(b, []byte(fieldGuarded))
	return nil
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (e *flagEntry) UnmarshalYAML(n *yaml.Node) error {
	e.err = n.Decode(&e.def)
	e.guarded = mentionsGuarded(n)
	return nil
}

func mentionsGuarded(n *yaml.Node) bool {
	if n.Value == fieldGuarded && n.Kind == yaml.ScalarNode {
		return true
	}
	for _, child := range n.Content {
		if mentionsGuarded(child) {
			return true
		}
	}
	return false
}

// UnmarshalJSON implements json.Unmarshaler.
func (g *guardedDef) UnmarshalJSON(b []byte) error {
	if g.err = json.Unmarshal(b, &g.plan); g.err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		g.err = dec.Decode(&plan.GuardedRollout{})
	}
	g.err = guardedError(g.err)
	return nil
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (g *guardedDef) UnmarshalYAML(n *yaml.Node) error {
	if g.err = n.Decode(&g.plan); g.err == nil {
		g.err = checkKnownFields(n)
	}
	g.err = guardedError(g.err)
	return nil
}

// checkKnownFields reports the misspelled fields, a typo in a safety setting must not be silent. Only a yaml.Decoder
// can do it, so the node is encoded again.
func checkKnownFields(n *yaml.Node) error {
	b, err := yaml.Marshal(withoutAliases(n))
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	return dec.Decode(&plan.GuardedRollout{})
}

// withoutAliases copies the node with the content of the aliases in place. The node has been decoded before, so there
// is no cycle.
func withoutAliases(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return withoutAliases(n.Alias)
	}
	out := *n
	out.Anchor = ""
	out.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		out.Content[i] = withoutAliases(child)
	}
	return &out
}

var unknownField = regexp.MustCompile(`(?:unknown field "|field )([^"\s]+)(?:"| not found)`)

func guardedError(err error) error {
	if err == nil {
		return nil
	}
	if m := unknownField.FindStringSubmatch(err.Error()); m != nil {
		return fmt.Errorf("invalid guardedRollout: unknown field %q", m[1])
	}
	return fmt.Errorf("invalid guardedRollout: %w", err)
}

// candidates returns the rules of the flag that have a guardedRollout, the default rule first.
func (e *flagEntry) candidates(key string) []candidate {
	if e == nil { // the value of the flag is null
		return nil
	}
	if e.err != nil {
		if !e.guarded {
			return nil
		}
		return []candidate{{flagKey: key, err: fmt.Errorf("invalid flag: %w", e.err)}}
	}
	var out []candidate
	if r := e.def.DefaultRule; r != nil && r.Guarded != nil {
		out = append(out, candidate{flagKey: key, flag: &e.def, rule: r, index: defaultRuleIndex})
	}
	for i := range e.def.Targeting {
		if r := &e.def.Targeting[i]; r.Guarded != nil {
			out = append(out, candidate{flagKey: key, flag: &e.def, rule: r, index: i})
		}
	}
	if e.def.guardedInSchedule() {
		out = append(out, candidate{flagKey: key, err: errors.New("guardedRollout is not supported in scheduledRollout")})
	}
	return out
}

func (f *flagDef) guardedInSchedule() bool {
	for _, step := range f.Scheduled {
		if step.DefaultRule != nil && step.DefaultRule.Guarded != nil {
			return true
		}
		for _, r := range step.Targeting {
			if r.Guarded != nil {
				return true
			}
		}
	}
	return false
}

func (f *flagDef) countRules(name string) int {
	count := 0
	for _, r := range f.Targeting {
		if r.Name == name {
			count++
		}
	}
	return count
}

func (f *flagDef) variationNames() map[string]bool {
	names := make(map[string]bool, len(f.Variations))
	for name := range f.Variations {
		names[name] = true
	}
	return names
}
