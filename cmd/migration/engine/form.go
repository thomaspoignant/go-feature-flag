package engine

import (
	"errors"
	"slices"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Nester is implemented by the dialects that have operators with conditions of their own in "all", for example on the
// elements of a list.
type Nester interface {
	Nested(op string) bool
}

var (
	errForms       = errors.New(`a condition has only one of "op", "all", "any" and "not": put the others inside "all"`)
	errNoOp        = errors.New(`a condition on an attribute needs "op"`)
	errEmptyAny    = errors.New(`"any" has no condition: remove the rule, or "if" when it is for everybody`)
	errTwoAnswers  = errors.New(`a rule has "variation" or "split", not both`)
	errDefaultRule = errors.New(`"defaultRule" is for everybody: a rule with "if" goes in "targeting"`)
)

// checkRule refuses what a person can write and that would be ignored: users would get the flag without the limit that
// the file seems to have.
func (en *Engine) checkRule(r *flagfile.Rule) error {
	if r.Variation != nil && r.Split != nil {
		return errTwoAnswers
	}
	return nil
}

func (en *Engine) checkForm(c *flagfile.Condition) error {
	if c == nil {
		return nil
	}
	nester, _ := en.dialect.(Nester)
	nested := c.Op != "" && nester != nil && nester.Nested(c.Op)
	forms := 0
	for _, used := range []bool{c.Op != "", c.Not != nil, len(c.Any) > 0, len(c.All) > 0 && !nested} {
		if used {
			forms++
		}
	}
	if forms > 1 {
		return errForms
	}
	if c.Any != nil && len(c.Any) == 0 {
		return errEmptyAny
	}
	if c.Op == "" && (c.Attribute != "" || c.Kind != "" || len(c.Values) > 0 || c.Negate || c.Split != nil) {
		return errNoOp
	}
	if err := en.checkForm(c.Not); err != nil {
		return err
	}
	for _, child := range slices.Concat(c.All, c.Any) {
		if err := en.checkForm(&child); err != nil {
			return err
		}
	}
	return nil
}
