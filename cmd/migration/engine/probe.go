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

// Remembers tells if some answers are kept during an evaluation. See Rememberer.
func (en *Engine) Remembers() bool { return en.keepFlags || en.keepSegments }

// WithoutMemory gives an engine that computes everything each time, to compare both.
func (en *Engine) WithoutMemory() *Engine {
	out := *en
	out.keepFlags, out.keepSegments = false, false
	return &out
}

// ForUser evaluates several flags for the same context. The answers are the ones of Evaluate, but what the flags have
// in common is evaluated once when the dialect is a Rememberer. nested counts the required flags and the segments that
// an evaluator without memory, like the ones of the vendors, evaluates for this answer, each time that they are needed.
func (en *Engine) ForUser(ctx map[string]any, now time.Time) func(key string) (a Answer, nested float64) {
	if !en.keepFlags {
		return func(key string) (Answer, float64) { return en.EvaluateAt(key, ctx, now), 0 }
	}
	var e *Eval
	var broken error
	return func(key string) (Answer, float64) {
		if en.flags[key] == nil {
			return Answer{Reason: ReasonNotFound, Rule: -1}, 0
		}
		if e == nil && broken == nil {
			var prepared any
			if prepared, broken = en.dialect.Prepare(ctx); broken == nil {
				e = &Eval{Engine: en, Context: ctx, Prepared: prepared, Now: now}
			}
		}
		if broken != nil {
			return failed(broken), 0
		}
		e.visits = 0
		a, _ := e.Flag(key)
		return a, max(0, e.visits-1)
	}
}

// EvaluateCounting is EvaluateAt, and counts the flags and segments that were evaluated for it.
func (en *Engine) EvaluateCounting(key string, ctx map[string]any, now time.Time) (a Answer, evaluated int) {
	prepared, err := en.dialect.Prepare(ctx)
	if en.flags[key] == nil || err != nil {
		return en.EvaluateAt(key, ctx, now), 1
	}
	e := &Eval{Engine: en, Context: ctx, Prepared: prepared, Now: now}
	a, _ = e.Flag(key)
	return a, e.Evaluated()
}

// Evaluated counts the flags and segments that were evaluated until now.
func (e *Eval) Evaluated() int { return e.evaluated }

// Requirement tells if a requirement of the flag being evaluated is met.
func (e *Eval) Requirement(r *flagfile.Requirement) (bool, error) {
	return e.Engine.dialect.CheckRequirement(e, r)
}
