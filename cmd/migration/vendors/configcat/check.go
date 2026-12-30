package configcat

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// check refuses what an editor can write in a flag file but the SDKs would read in another way. The evaluation and the
// document sent to the SDKs both start with it.
func check(file *flagfile.File) error {
	if err := checkExtra(file.Extra); err != nil {
		return err
	}
	for key, s := range file.Segments {
		if s == nil {
			return fmt.Errorf("segment %q is empty", key)
		}
		for i := range s.Rules {
			if err := checkCondition(s.Rules[i].If); err != nil {
				return fmt.Errorf("segment %q, rule %d: %w", key, i+1, err)
			}
		}
	}
	for key, f := range file.Flags {
		if f == nil {
			return fmt.Errorf("flag %q is empty", key)
		}
		if err := checkFlag(f); err != nil {
			return fmt.Errorf("flag %q: %w", key, err)
		}
		// ConfigCat never serves a flag with a cycle, but nothing would look for it before a rule for everybody.
		if first := f.Targeting; len(first) > 0 && isEverybody(first[0].If) && hasCycle(file, key) {
			return fmt.Errorf("flag %q: %w", key, engine.ErrCycle)
		}
	}
	return nil
}

// isEverybody tells if a condition is empty. The import writes the operator "always" instead.
func isEverybody(c *flagfile.Condition) bool {
	return c == nil || c.Op == "" && len(c.All) == 0
}

// checkExtra refuses a field that would be ignored.
func checkExtra(extra map[string]any) error {
	for name, v := range extra {
		ok, want := true, ""
		switch name {
		case extraSalt, extraExact, extraValue, extraPercentages, extraType:
			_, ok = v.(string)
			want = "a text"
		case extraNoValue, extraEmptyAttribute:
			_, ok = v.(bool)
			want = "true or false"
		case extraEnvelope, extraPreferences:
			list, isList := v.([]any)
			ok = isList && allTexts(slices.Values(list))
			want = "a list of names"
		case extraVariationIDs, extraValueTypes, extraValues:
			texts, isObject := v.(map[string]any)
			ok = isObject && allTexts(maps.Values(texts))
			want = "an object with texts"
		case extraOthers:
			_, ok = v.(map[string]any)
			want = "an object"
		case extraComparator:
			_, ok = flagfile.Rounded(v).(float64)
			want = "a number"
		}
		if !ok {
			return fmt.Errorf("extra.%s must be %s", name, want)
		}
	}
	return nil
}

func allTexts(values iter.Seq[any]) bool {
	for v := range values {
		if _, ok := v.(string); !ok {
			return false
		}
	}
	return true
}

func checkFlag(f *flagfile.Flag) error {
	if err := checkExtra(f.Extra); err != nil {
		return err
	}
	types, _ := f.Extra[extraValueTypes].(map[string]any)
	for name, kind := range types {
		if err := checkNumberType(kind); err != nil {
			return fmt.Errorf("extra.%s, variation %q: %w", extraValueTypes, name, err)
		}
	}
	for i := range f.Targeting {
		if err := errors.Join(checkExtra(f.Targeting[i].Extra), checkCondition(f.Targeting[i].If)); err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	return nil
}

func checkNumberType(kind any) error {
	if kind != typeInt && kind != typeDouble {
		return fmt.Errorf("unknown type of number %v, expected %q or %q", kind, typeInt, typeDouble)
	}
	return nil
}

func checkCondition(c *flagfile.Condition) error {
	if c == nil {
		return nil
	}
	if err := checkExtra(c.Extra); err != nil {
		return err
	}
	forms := 0
	for _, used := range []bool{c.Op != "", c.Not != nil, len(c.Any) > 0, len(c.All) > 0} {
		if used {
			forms++
		}
	}
	switch {
	case forms > 1:
		return errors.New(`a condition has "op" or "all", not both`)
	case c.Op == "" && (c.Attribute != "" || len(c.Values) > 0 || c.Split != nil || c.Negate):
		return errors.New(`a condition on an attribute needs "op"`)
	case c.Kind != "":
		return errors.New(`"contextKind" does not exist in ConfigCat`)
	}
	if kind, ok := c.Extra[extraType]; ok {
		if err := checkNumberType(kind); err != nil {
			return fmt.Errorf("condition %q on %q: extra.%s: %w", c.Op, c.Attribute, extraType, err)
		}
	}
	for i := range c.All {
		if err := checkCondition(&c.All[i]); err != nil {
			return err
		}
	}
	return nil
}
