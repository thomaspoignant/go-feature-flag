// Package flagfile finds the guarded rollouts of a flag file, and writes their progress in it without touching the rest
// of the file: comments, order of the keys, quotes and blank lines stay as people wrote them.
package flagfile

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
)

// Release is a rule with a guardedRollout.
type Release struct {
	FlagKey string
	// Rule is the name of the targeting rule, or empty for the default rule. When a targeting rule has no name, Err is
	// set and Rule is its position, like "targeting[1]".
	Rule string
	// Disabled is true when the flag or the rule is disabled: nobody gets the new variation.
	Disabled bool
	// Plan is only complete when Err is nil. Plan.From has its default value.
	Plan plan.GuardedRollout
	// Err explains why this release can't run. The other releases of the file are not affected.
	Err error
}

// ErrNotFound is returned by Apply when the rule has no guardedRollout (anymore).
var ErrNotFound = errors.New("guarded rollout not found")

// ErrTakenOver is in the Err of a release whose rule serves something that the release did not write. Somebody decided
// what the users get: the guard must not touch it.
var ErrTakenOver = errors.New("the rule does not serve what the release needs")

const (
	formatJSON = "json"
	formatYAML = "yaml"

	fieldGuarded = "guardedRollout"
)

// Find returns every rule with a guardedRollout, ordered by flag. The error is only about the file as a whole: a
// release that can't run is returned with its own Err.
func Find(content []byte, format string) ([]Release, error) {
	format, err := normalizeFormat(format)
	if err != nil {
		return nil, err
	}
	flags, err := parseFlags(content, format)
	if err != nil {
		return nil, err
	}
	releases := []Release{}
	for _, key := range slices.Sorted(maps.Keys(flags)) {
		for _, c := range flags[key].candidates(key) {
			releases = append(releases, c.release())
		}
	}
	return releases, nil
}

// normalizeFormat reads the format like the retrievers do: what is neither JSON nor TOML is YAML.
func normalizeFormat(format string) (string, error) {
	switch strings.ToLower(format) {
	case formatJSON:
		return formatJSON, nil
	case "toml":
		return "", errors.New("guarded rollouts are not supported in TOML files, use YAML or JSON")
	default:
		return formatYAML, nil
	}
}

// candidate is a rule with a guardedRollout, before any validation.
type candidate struct {
	flagKey string
	flag    *flagDef
	rule    *ruleDef
	index   int // position in targeting, or defaultRuleIndex
	err     error
}

const defaultRuleIndex = -1

func (c candidate) release() Release {
	r := Release{FlagKey: c.flagKey, Err: c.err}
	if c.err != nil {
		return r
	}
	r.Plan = c.plan()
	r.Rule = c.name()
	r.Disabled = c.flag.Disable || (c.index != defaultRuleIndex && c.rule.Disable)
	r.Err = c.validate(r.Plan)
	return r
}

// plan is the plan with the default value of from, which is what the rule serves without the release.
func (c candidate) plan() plan.GuardedRollout {
	p := c.rule.Guarded.plan
	if p.From == "" {
		p.From = c.rule.Variation
	}
	return p
}

func (c candidate) name() string {
	switch {
	case c.index == defaultRuleIndex:
		return ""
	case c.rule.Name == "":
		return fmt.Sprintf("targeting[%d]", c.index)
	default:
		return c.rule.Name
	}
}

func (c candidate) validate(p plan.GuardedRollout) error {
	if err := c.rule.Guarded.err; err != nil {
		return err
	}
	if c.index != defaultRuleIndex {
		if c.rule.Name == "" {
			return errors.New("invalid guardedRollout: the targeting rule needs a name")
		}
		if c.flag.countRules(c.rule.Name) > 1 {
			return fmt.Errorf("invalid guardedRollout: several targeting rules are named %q", c.rule.Name)
		}
	}
	if p.From == "" {
		return errors.New("invalid guardedRollout: from is required when the rule has no variation")
	}
	if err := p.Validate(c.flag.variationNames()); err != nil {
		return err
	}
	if state := p.State; state == nil || !state.Status.Final() {
		if err := c.audienceConflict(p); err != nil {
			return takenOverError{err}
		}
	}
	return c.scheduleConflict()
}

// takenOverError is an ErrTakenOver with its own message.
type takenOverError struct{ error }

func (takenOverError) Is(target error) bool { return target == ErrTakenOver }

// audienceConflict reports a rule that serves something else than from to a part of its users: the release would move
// them, and a rollback would not give them back what they had. Next to a state, a progressiveRollout is the one of the
// release and the variation is written by it.
func (c candidate) audienceConflict(p plan.GuardedRollout) error {
	started := p.State != nil
	switch r := c.rule; {
	case r.Progressive != nil:
		if started || onlyServes(r.Progressive, p.From) || leftBehind(r.Progressive, p.From) {
			return nil
		}
		return errors.New("invalid guardedRollout: the rule already has a progressiveRollout, remove it first")
	case r.Percentage != nil:
		for _, name := range slices.Sorted(maps.Keys(r.Percentage)) {
			if share := r.Percentage[name]; share != 0 && name != p.From {
				return fmt.Errorf("invalid guardedRollout: the rule already serves %q with a percentage of %v, and the "+
					"release would move these users: remove the percentage first", name, share)
			}
		}
	case !started && r.Variation != "" && r.Variation != p.From:
		return fmt.Errorf("invalid guardedRollout: the rule serves %q and not from (%q), and the release would move "+
			"these users: change one of them first", r.Variation, p.From)
	}
	return nil
}

// leftBehind recognizes the constant percentage that a release writes. It stays in the rule when somebody removes the
// state to start again: these users got the new variation from the release, which can take it back. The next
// release may be for another variation: refusing it would leave the previous one served and not watched.
func leftBehind(p *flag.ProgressiveRollout, origin string) bool {
	from, to := p.Initial, p.End
	if from == nil || to == nil || from.Variation == nil || to.Variation == nil || from.Percentage == nil ||
		to.Percentage == nil || from.Date == nil || to.Date == nil {
		return false
	}
	return *from.Variation == origin && *from.Percentage == *to.Percentage &&
		to.Date.Sub(*from.Date) == rampDuration
}

func onlyServes(p *flag.ProgressiveRollout, variation string) bool {
	for _, step := range []*flag.ProgressiveRolloutStep{p.Initial, p.End} {
		if step == nil || step.Variation == nil || *step.Variation != variation {
			return false
		}
	}
	return true
}

// scheduleConflict reports the scheduled steps that would change what the release serves behind its back.
func (c candidate) scheduleConflict() error {
	for i, step := range c.flag.Scheduled {
		rules := step.Targeting
		if c.index == defaultRuleIndex {
			rules = nil
			if step.DefaultRule != nil {
				rules = []ruleDef{*step.DefaultRule}
			}
		}
		for _, r := range rules {
			if (c.index == defaultRuleIndex || r.Name == c.rule.Name) && r.serves() {
				return fmt.Errorf("invalid guardedRollout: scheduledRollout[%d] changes the variation of the same rule", i)
			}
		}
	}
	return nil
}
