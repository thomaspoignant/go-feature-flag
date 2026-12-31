package growthbook

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// check refuses what an editor can write in a flag file but the SDKs would read in another way, or not at all. The
// evaluation and the document sent to the SDKs both start with it.
func check(file *flagfile.File) error {
	if err := checkEnvelope(file); err != nil {
		return err
	}
	for id, s := range file.Segments {
		if s == nil {
			return fmt.Errorf("segment %q is empty", id)
		}
		if err := checkExtra(s.Extra); err != nil {
			return fmt.Errorf("segment %q: %w", id, err)
		}
		for i := range s.Rules {
			if err := errors.Join(checkExtra(s.Rules[i].Extra), checkCondition(s.Rules[i].If)); err != nil {
				return fmt.Errorf("segment %q, rule %d: %w", id, i+1, err)
			}
		}
	}
	for key, f := range file.Flags {
		if f == nil {
			return fmt.Errorf("flag %q is empty", key)
		}
		for i := range f.Targeting {
			if err := checkRule(&f.Targeting[i]); err != nil {
				return fmt.Errorf("flag %q, rule %d: %w", key, i+1, err)
			}
		}
		if r := f.DefaultRule; r != nil && (r.If != nil || r.Split != nil || r.Name != "" || r.Kind != "") {
			return fmt.Errorf("flag %q: the default rule only has a variation, write a last rule in \"targeting\"", key)
		}
	}
	return nil
}

func checkEnvelope(file *flagfile.File) error {
	if v, ok := file.Extra[extraEnvelope]; ok {
		list, ok := v.([]any)
		if !ok {
			return fmt.Errorf("extra.%s must be a list of names", extraEnvelope)
		}
		for _, v := range list {
			if _, ok := v.(string); !ok {
				return fmt.Errorf("extra.%s must be a list of names", extraEnvelope)
			}
		}
		if err := checkNames(slices.Values(envelopeNames(file))); err != nil {
			return fmt.Errorf("extra.%s: %w", extraEnvelope, err)
		}
	}
	if v, ok := file.Extra[extraDate]; ok {
		if _, isText := v.(string); !isText {
			return fmt.Errorf("extra.%s must be a text", extraDate)
		}
	}
	v, ok := file.Extra[extraOthers]
	if !ok {
		return nil
	}
	others, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("extra.%s must be an object", extraOthers)
	}
	for name, v := range others {
		// The import only leaves there the sections that have no content.
		_, isObject := v.(map[string]any)
		invalid := (name == fieldGroups || name == fieldBandits) && !isObject // the SDKs refuse or ignore it
		if known := encryptedSections[name] != "" || encryptedName(name) != ""; known && !invalid && v != nil && v != "" {
			return fmt.Errorf("extra.%s: %q cannot be there, write it as flags or segments", extraOthers, name)
		}
		if err := checkNames(slices.Values([]string{name})); err != nil {
			return fmt.Errorf("extra.%s: %w", extraOthers, err)
		}
	}
	return nil
}

// Types of the fields of "extra", as they are named in the errors.
const (
	wantText    = "text"
	wantWhole   = "whole number"
	wantBoolean = "boolean"
)

// extraTypes gives the type of the fields of "extra", except those checked where they are used.
var extraTypes = map[string]string{ //nolint:gochecknoglobals
	extraType: wantText, extraAttribute: wantText, extraValuesFrom: wantText, extraVersion: wantWhole,
	extraLeaf: wantWhole, extraWeights: "list of numbers", extraEmptyAttribute: wantBoolean, extraNoSeed: wantBoolean,
	extraKey: wantText, extraName: wantText, extraPhase: wantText, extraFallback: wantText, extraNoSticky: wantBoolean,
	extraBucketVersion: wantWhole, extraMinVersion: wantWhole, extraBandit: wantText, extraContextual: wantBoolean,
	extraDefaultHash: wantBoolean, extraPassthrough: wantBoolean,
}

// checkExtra refuses a field that would be ignored.
func checkExtra(extra map[string]any) error {
	for name, v := range extra {
		want := extraTypes[name]
		ok := want == ""
		switch v := plain(v).(type) {
		case string:
			ok = ok || want == wantText
		case bool:
			ok = ok || want == wantBoolean
		case float64:
			ok = ok || want == wantWhole && v == math.Trunc(v) && math.Abs(v) <= math.MaxInt32
		case []any:
			ok = ok || want == "list of numbers" && !slices.ContainsFunc(v, func(n any) bool {
				_, isNumber := n.(float64)
				return !isNumber
			})
		}
		if !ok {
			return fmt.Errorf("extra.%s must be a %s", name, want)
		}
	}
	return nil
}

//nolint:gocognit // a flat list of checks; the first error is the one reported
func checkRule(r *flagfile.Rule) error {
	if err := checkExtra(r.Extra); err != nil {
		return err
	}
	if r.OnMiss != "" || r.Flag != "" {
		return errors.New(`"onMiss" and "flag" do not exist in GrowthBook`)
	}
	if r.Variation != nil && r.Split != nil {
		return errors.New("a rule has a variation or a split, not both")
	}
	if err := checkCondition(r.If); err != nil {
		return err
	}
	if r.If != nil {
		// GrowthBook evaluates them first, and a circular reference is an error even when the rest does not match.
		others := false
		for _, c := range conjuncts(*r.If) {
			prerequisite := c.Op == opPrerequisite || c.Op == "" && c.Not != nil && c.Not.Op == opPrerequisite
			if prerequisite && others {
				return fmt.Errorf("operator %q: write it before the other conditions", opPrerequisite)
			}
			others = others || !prerequisite
		}
	}
	if r.Split != nil {
		if err := checkExtra(r.Split.Extra); err != nil {
			return err
		}
		served := map[string]bool{}
		for _, b := range r.Split.Buckets {
			if err := checkExtra(b.Extra); err != nil {
				return err
			}
			if b.Variation != "" && served[b.Variation] {
				return fmt.Errorf("the variation %q is twice in the split: give another name to the second one", b.Variation)
			}
			served[b.Variation] = true
		}
	}
	kind, why := "", ""
	switch {
	case r.Split != nil && len(r.Split.Buckets) > 1:
		kind, why = kindExperiment, "a split between several variations"
	case isGate(r):
		kind, why = kindGate, "a rule that stops when a prerequisite is not met"
	}
	if r.Kind != kind {
		if r.Kind == kindExperiment {
			return errors.New("an experiment needs a split between two variations")
		}
		if kind == "" {
			return fmt.Errorf("the kind %q does not suit this rule", r.Kind)
		}
		return fmt.Errorf("the kind %q does not suit this rule: %s needs %q", r.Kind, why, kind)
	}
	return nil
}

// isGate tells if the rule is a prerequisite that stops the evaluation, see renderParents.
func isGate(r *flagfile.Rule) bool {
	if r.If == nil || r.Variation != nil || r.Split != nil {
		return false
	}
	list := conjuncts(*r.If)
	if len(list) == 0 {
		return false
	}
	last := list[len(list)-1]
	return last.Op == "" && last.Not != nil && last.Not.Op == opPrerequisite
}

// growthBookOperators are the operators of GrowthBook that a flag file writes in another way.
var growthBookOperators = []string{ //nolint:gochecknoglobals
	operatorNot, operatorAnd, operatorOr, operatorNor, operatorAlli, operatorSavedGroup, operatorSavedGroups,
}

func checkCondition(c *flagfile.Condition) error {
	if c == nil {
		return nil
	}
	if err := checkExtra(c.Extra); err != nil {
		return err
	}
	if c.Split != nil {
		if err := checkExtra(c.Split.Extra); err != nil {
			return err
		}
	}
	forms := 0
	for _, used := range []bool{c.Op != "", c.Not != nil, len(c.Any) > 0, len(c.All) > 0 && c.Op == ""} {
		if used {
			forms++
		}
	}
	switch {
	case forms > 1:
		return errors.New(`a condition has one of "op", "all", "any" and "not"`)
	case c.Op == "" && (c.Attribute != "" || len(c.Values) > 0 || c.Split != nil || c.Negate):
		return errors.New(`a condition on an attribute needs "op"`)
	case c.Negate:
		return fmt.Errorf(`operator %q: use "not" instead of "negate"`, c.Op)
	case c.Kind != "":
		return errors.New(`"contextKind" does not exist in GrowthBook`)
	case c.Split != nil && c.Op != opInRange:
		return fmt.Errorf(`operator %q: "split" is only for %q`, c.Op, opInRange)
	}
	if c.Op == opType {
		if _, err := oneText(c); err != nil {
			return fmt.Errorf("operator %q: %w", c.Op, err)
		}
	}
	if name, ok := strings.CutPrefix(c.Op, "$"); ok {
		switch {
		case isOperator(name):
			return fmt.Errorf("operator %q: write %q", c.Op, name)
		case slices.Contains(growthBookOperators, c.Op):
			return fmt.Errorf(`operator %q: write it with "all", "any", "not" or the operator %q`, c.Op, opSavedGroup)
		}
	}
	if err := checkCondition(c.Not); err != nil {
		return err
	}
	for _, list := range [][]flagfile.Condition{c.Any, c.All} {
		for i := range list {
			if err := checkCondition(&list[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// isOperator tells if GrowthBook has the operator, with "$" before its name.
func isOperator(name string) bool {
	return slices.Contains([]string{
		"eq", "ne", "lt", "lte", "gt", "gte", "veq", "vne", "vgt", "vgte", "vlt", "vlte", opIn, opNin, opIni, opNini,
		"exists", opType, opInGroup, opNotInGroup, opRegex, opRegexIgnore, opSize, opElemMatch, opAll,
	}, name)
}
