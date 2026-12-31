package flagfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/internal/cache"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"gopkg.in/yaml.v3"
)

// verify reads the new file again, before anybody else does: the rule must serve the outcome, and nothing else can
// have changed. It protects from the YAML constructions that the editor does not know, like an anchor in the rule that
// is used in another flag.
func verify(before, after []byte, format string, target candidate, want outcome) error {
	if err := verifyRule(after, format, target, want); err != nil {
		return fmt.Errorf("the file can't be edited safely: %w", err)
	}
	unchanged, err := sameElsewhere(before, after, format, target)
	if err != nil {
		return err
	}
	if !unchanged {
		return errors.New("the file can't be edited safely: another part of it would change, is there a YAML anchor?")
	}
	return nil
}

// verifyRule decodes the file with the parser of the retrievers.
func verifyRule(content []byte, format string, target candidate, want outcome) error {
	flags, err := cache.ConvertToFlagStruct(content, format)
	if err != nil {
		return err
	}
	f := flags[target.flagKey]
	rule := f.DefaultRule
	if target.index != defaultRuleIndex {
		rule = &(*f.Rules)[target.index]
	}
	switch {
	case rule.Percentages != nil:
		return errors.New("the rule still has a percentage")
	case rule.GetVariationResult() != want.variation:
		return fmt.Errorf("the rule has the variation %q", rule.GetVariationResult())
	case want.ramping() != (rule.ProgressiveRollout != nil):
		return errors.New("the rule has an unexpected progressiveRollout")
	case want.ramping() && !want.sameProgressive(*rule.ProgressiveRollout):
		return errors.New("the progressiveRollout is not the expected one")
	}
	return verifyState(content, format, target, want)
}

func (o outcome) sameProgressive(p flag.ProgressiveRollout) bool {
	same := func(s *flag.ProgressiveRolloutStep, variation string, date time.Time) bool {
		return s != nil && s.Variation != nil && s.Percentage != nil && s.Date != nil &&
			*s.Variation == variation && *s.Percentage == o.state.Percentage && s.Date.Equal(date)
	}
	return same(p.Initial, o.from, o.state.Since) && same(p.End, o.to, o.state.Since.Add(time.Second))
}

func verifyState(content []byte, format string, target candidate, want outcome) error {
	flags, err := parseFlags(content, format)
	if err != nil {
		return err
	}
	for _, c := range flags[target.flagKey].candidates(target.flagKey) {
		if c.index != target.index || c.err != nil {
			continue
		}
		got := c.rule.Guarded.plan.State
		if got != nil && sameState(*got, want.state) && c.rule.Guarded.plan.From == want.from {
			return nil
		}
	}
	return errors.New("the state is not the expected one")
}

// sameState compares the fields that Apply writes. A field it does not know must not block a rollback, a test checks
// that it knows them all.
func sameState(a, b engine.State) bool {
	return a.Status == b.Status && a.Step == b.Step && a.Percentage == b.Percentage && a.Reason == b.Reason &&
		a.Resume == b.Resume && a.Started.Equal(b.Started) && a.Since.Equal(b.Since)
}

// sameElsewhere compares the files without the fields that Apply writes.
func sameElsewhere(before, after []byte, format string, target candidate) (bool, error) {
	a, err := withoutOutcome(before, format, target)
	if err != nil {
		return false, err
	}
	b, err := withoutOutcome(after, format, target)
	return reflect.DeepEqual(a, b), err
}

func withoutOutcome(content []byte, format string, target candidate) (map[string]any, error) {
	var file map[string]any
	var err error
	if format == formatJSON {
		err = json.Unmarshal(content, &file)
	} else {
		err = yaml.Unmarshal(content, &file)
	}
	if err != nil {
		return nil, err
	}
	f, _ := file[target.flagKey].(map[string]any)
	rule := f["defaultRule"]
	if target.index != defaultRuleIndex {
		if rules, ok := f["targeting"].([]any); ok && target.index < len(rules) {
			rule = rules[target.index]
		}
	}
	if fields, ok := rule.(map[string]any); ok {
		for _, name := range []string{fieldVariation, fieldPercentage, fieldProgressive} {
			delete(fields, name)
		}
		if guarded, ok := fields[fieldGuarded].(map[string]any); ok {
			delete(guarded, fieldFrom)
			delete(guarded, fieldState)
		}
	}
	return file, nil
}
