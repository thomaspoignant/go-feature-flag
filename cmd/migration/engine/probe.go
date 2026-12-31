package engine

import (
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// What follows evaluates the parts of a flag one by one, to know how far a user is from a rule. Evaluate does not use
// it: the normal path pays nothing for it.

// Matcher compiles a condition alone: the one of a rule, or any part of it.
func (en *Engine) Matcher(c *flagfile.Condition, scope Scope) (Matcher, error) {
	scope.File = en.File
	return en.condition(c, scope)
}

// Splitter compiles a split alone.
func (en *Engine) Splitter(s *flagfile.Split, scope Scope) (Splitter, error) {
	scope.File = en.File
	return en.dialect.CompileSplit(s, scope)
}

// Start gives the state in which the parts of a flag are evaluated. An error means that every flag fails for this
// context.
func (en *Engine) Start(key string, ctx map[string]any, now time.Time) (*Eval, error) {
	prepared, err := en.dialect.Prepare(ctx)
	if err != nil {
		return nil, err
	}
	return &Eval{Engine: en, FlagKey: key, Context: ctx, Prepared: prepared, Now: now, flags: []string{key}}, nil
}

// Requirement tells if a requirement of the flag being evaluated is met.
func (e *Eval) Requirement(r *flagfile.Requirement) (bool, error) {
	return e.Engine.dialect.CheckRequirement(e, r)
}
