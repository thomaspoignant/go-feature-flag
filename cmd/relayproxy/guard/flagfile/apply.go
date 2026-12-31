package flagfile

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
)

// minPercentage is the smallest share that the evaluation can serve.
const minPercentage = 1 / flag.PercentageMultiplier

// rampDuration is the time between the two steps of the progressiveRollout of a release.
const rampDuration = time.Second

// Apply returns the file with the state of a release, and with the fields of its rule that serve this state. rule is
// empty for the default rule. Everything else in the file is unchanged.
//
// The dates are written in UTC with a precision of a second, truncated, so that they are never in the future.
func Apply(content []byte, format, flagKey, rule string, next engine.State) ([]byte, error) {
	out, err := apply(content, format, flagKey, rule, normalizeState(next))
	if err != nil {
		return nil, fmt.Errorf("could not write the guarded rollout of flag %q: %w", flagKey, err)
	}
	return out, nil
}

func apply(content []byte, format, flagKey, rule string, next engine.State) ([]byte, error) {
	format, err := normalizeFormat(format)
	if err != nil {
		return nil, err
	}
	if err := checkState(next); err != nil {
		return nil, err
	}
	target, err := findTarget(content, format, flagKey, rule)
	if err != nil {
		return nil, err
	}
	want, err := target.outcome(next)
	if err != nil {
		return nil, err
	}
	ed := &editor{text: content, format: format, flagKey: flagKey, ruleIndex: target.index}
	if err := ed.write(want); err != nil {
		return nil, err
	}
	if err := verify(content, ed.text, format, target, want); err != nil {
		return nil, err
	}
	return ed.text, nil
}

// normalizeState returns the state as it is read back from the file.
func normalizeState(s engine.State) engine.State {
	s.Started = s.Started.UTC().Truncate(time.Second)
	s.Since = s.Since.UTC().Truncate(time.Second)
	if withdrawn(s.Status) {
		s.Percentage = 0
	}
	if s.Status != engine.StatusProbing || !(s.Resume > 0 && s.Resume <= 100) { // also drops NaN
		s.Resume = 0
	}
	// One printable line: control characters are not allowed in a YAML file.
	s.Reason = strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s.Reason, "?")))
	return s
}

// withdrawn is true when nobody gets the new variation.
func withdrawn(s engine.Status) bool {
	return s == engine.StatusWatching || s == engine.StatusProbing || s == engine.StatusRolledBack
}

// checkState refuses what the evaluation can't serve. In particular an end percentage of 0 means 100 in a
// progressiveRollout: it would release the new variation to everybody.
func checkState(s engine.State) error {
	switch {
	case withdrawn(s.Status):
		return nil
	case s.Status == engine.StatusCompleted:
		if s.Percentage != 100 {
			return fmt.Errorf("impossible state: completed at %v%%", s.Percentage)
		}
		return nil
	case s.Status != engine.StatusRamping:
		return fmt.Errorf("impossible state: unknown status %q", s.Status)
	case !(s.Percentage >= minPercentage && s.Percentage <= 100): // also refuses NaN
		return fmt.Errorf("impossible state: ramping at %v%%", s.Percentage)
	case s.Since.IsZero():
		return errors.New("impossible state: ramping without a date")
	}
	return nil
}

func findTarget(content []byte, format, flagKey, rule string) (candidate, error) {
	flags, err := parseFlags(content, format)
	if err != nil {
		return candidate{}, err
	}
	entry := flags[flagKey]
	if entry == nil {
		return candidate{}, ErrNotFound
	}
	if entry.err != nil {
		return candidate{}, entry.err
	}
	if rule != "" && entry.def.countRules(rule) > 1 {
		return candidate{}, fmt.Errorf("several targeting rules are named %q", rule)
	}
	for _, c := range entry.candidates(flagKey) {
		if c.err == nil && (c.index == defaultRuleIndex) == (rule == "") && c.rule.Name == ruleName(c, rule) {
			return c, nil
		}
	}
	return candidate{}, ErrNotFound
}

// ruleName is the name expected for the candidate. A default rule can have one, it is ignored.
func ruleName(c candidate, rule string) string {
	if c.index == defaultRuleIndex {
		return c.rule.Name
	}
	return rule
}

// outcome is what the rule must contain.
type outcome struct {
	state     engine.State
	from, to  string
	variation string
}

func (o outcome) ramping() bool { return o.state.Status == engine.StatusRamping }

// outcome checks what is needed to serve the state. Once the release has started, going back to the old variation is
// never refused because the rest of the plan or of the rule is broken.
func (c candidate) outcome(next engine.State) (outcome, error) {
	p := c.plan()
	out := outcome{state: next, from: p.From, to: p.To, variation: p.From}
	variations := c.flag.variationNames()
	if !variations[p.From] {
		return out, fmt.Errorf("variation %q does not exist", p.From)
	}
	// Only a release that started is rolled back, even if somebody removed its state. For the rest, when in doubt, it has.
	started := p.State != nil || c.rule.Guarded.err != nil || next.Status == engine.StatusRolledBack
	if withdrawn(next.Status) && started {
		return out, nil
	}
	if err := c.audienceConflict(p); err != nil {
		return out, err
	}
	if withdrawn(next.Status) {
		return out, nil
	}
	if !variations[p.To] {
		return out, fmt.Errorf("variation %q does not exist", p.To)
	}
	if next.Status == engine.StatusCompleted {
		out.variation = p.To
	}
	return out, c.scheduleConflict()
}

// progressive is the field that serves a constant percentage. A percentage field would not do: its buckets depend on
// the names of the variations, while here a user who got the new variation keeps it when the percentage increases.
func (o outcome) progressive() pairs {
	step := func(variation string, date time.Time) pairs {
		return pairs{{"variation", variation}, {"percentage", o.state.Percentage}, {"date", date}}
	}
	return pairs{
		{"initial", step(o.from, o.state.Since)},
		{"end", step(o.to, o.state.Since.Add(rampDuration))},
	}
}

func (o outcome) stateFields() pairs {
	s := o.state
	out := pairs{{"status", string(s.Status)}, {"step", s.Step}, {"percentage", s.Percentage}}
	if !s.Started.IsZero() {
		out = append(out, pair{"started", s.Started})
	}
	if !s.Since.IsZero() {
		out = append(out, pair{"since", s.Since})
	}
	if s.Reason != "" {
		out = append(out, pair{"reason", s.Reason})
	}
	if s.Resume > 0 {
		out = append(out, pair{"resume", s.Resume})
	}
	return out
}
