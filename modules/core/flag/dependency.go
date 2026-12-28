package flag

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
)

// FlagDependency binds a flag to the state of another flag (the parent).
type FlagDependency struct {
	// Flag is the name of the parent flag.
	Flag string `json:"flag" yaml:"flag" toml:"flag" jsonschema:"title=flag,description=Name of the parent flag.,minLength=1"` // nolint: lll

	// Variation is the variation the parent flag must resolve to for the dependency to be satisfied.
	// Exactly one of Variation and NotVariation must be set.
	Variation *string `json:"variation,omitempty" yaml:"variation,omitempty" toml:"variation,omitempty" jsonschema:"title=variation,description=Variation the parent flag must resolve to. Exactly one of variation and notVariation is required."` // nolint: lll

	// NotVariation is a variation the parent flag must not resolve to for the dependency to be satisfied.
	NotVariation *string `json:"notVariation,omitempty" yaml:"notVariation,omitempty" toml:"notVariation,omitempty" jsonschema:"title=notVariation,description=Variation the parent flag must not resolve to. Exactly one of variation and notVariation is required."` // nolint: lll
}

const (
	circularDependencyMessage = "circular dependency between flags"
	maxDepthMessage           = "dependency chain too deep"

	// MaxDependencyDepth is the maximum number of parent levels followed when resolving the dependencies
	// of a flag. Real flag hierarchies are shallow, so a small value is enough: it keeps the evaluation cheap,
	// protects it (and the 1 MB stack of the WASM module) against very long chains, and flags a runaway
	// chain as a mistake. A flag with a chain of MaxDependencyDepth parents is evaluated, one more is a
	// configuration error. This is the only place where the limit is defined.
	MaxDependencyDepth = 2
)

// dependencyMemo keeps the state shared by the evaluations of one flag, or of one pass over a fixed set of flags.
// It is not safe for concurrent use.
type dependencyMemo struct {
	// parents are the parents already resolved. Only results that do not depend on the chain they were
	// resolved from are stored.
	parents map[string]memoizedParent
	// chain is the set of flags being resolved (add on entry, remove on exit), used to stop on cycles.
	chain map[string]struct{}
	// deepest is the longest chain reached since it was last reset, used to apply the depth cap to a
	// memoized parent exactly as if it was resolved again.
	deepest int
	// root is the flag at the top of the chain being resolved: it names the depth errors, so the message does
	// not depend on what was evaluated before.
	root string
}

type memoizedParent struct {
	details ResolutionDetails
	// reach is how many levels of chain the resolution of the parent added below the flag depending on it.
	reach int
	// missing is true when the parent does not exist: it is looked up once per memo, and never extends the chain.
	missing bool
}

func (d FlagDependency) isSatisfiedBy(parentVariation string) bool {
	switch {
	case d.Variation != nil:
		return parentVariation == *d.Variation
	case d.NotVariation != nil:
		return parentVariation != *d.NotVariation
	}
	return false
}

func (d FlagDependency) validate() error {
	if d.Flag == "" {
		return fmt.Errorf("dependsOn: missing flag name")
	}
	if (d.Variation == nil) == (d.NotVariation == nil) {
		return fmt.Errorf("dependsOn %q: exactly one of variation and notVariation is required", d.Flag)
	}
	return nil
}

// isChainError reports if the error comes from the shape of the chain (cycle or depth) and not from the parent
// itself: such a result depends on where the parent is resolved from, it must not be memoized.
func isChainError(details ResolutionDetails) bool {
	return details.ErrorCode == ErrorFlagConfiguration &&
		(strings.HasPrefix(details.ErrorMessage, circularDependencyMessage) ||
			strings.HasPrefix(details.ErrorMessage, maxDepthMessage))
}

// depthMessage is the error of a chain that goes over the cap. A circular dependency is cut by the cap, and
// reported the same way, when the cap is reached before the cycle is closed: that is the case when the distance
// from the evaluated flag to the cycle, plus the length of the cycle, is more than MaxDependencyDepth+1. Otherwise
// the cycle is closed first and reported as circular, whether it is entered from outside or not.
func depthMessage(flagName string) string {
	return fmt.Sprintf(
		"%s: more than %d levels of dependencies from flag %q "+
			"(a circular dependency reached past this depth is reported the same way)",
		maxDepthMessage, MaxDependencyDepth, flagName)
}

// Reasons given in the metadata of a flag disabled because one of its dependencies is unmet.
const (
	// MetadataDependency is the metadata key holding the name of the parent flag whose dependency is unmet.
	MetadataDependency = "dependency"
	// MetadataDependencyReason is the metadata key holding why the dependency is unmet.
	MetadataDependencyReason = "dependencyReason"

	DependencyReasonParentNotFound  = "parent_not_found"
	DependencyReasonParentDisabled  = "parent_disabled"
	DependencyReasonVariationNotMet = "variation_not_met"
)

// DependencyCause returns the dependency that disabled a flag, and why, when the metadata of an evaluation give it.
// The two metadata keys are reserved: metadata written on a flag with the same keys are not a cause unless the reason
// is one of the known ones, so the caller can trust the result.
func DependencyCause(metadata map[string]any) (parent, reason string, ok bool) {
	parent, _ = metadata[MetadataDependency].(string)
	reason, _ = metadata[MetadataDependencyReason].(string)
	switch reason {
	case DependencyReasonParentNotFound, DependencyReasonParentDisabled, DependencyReasonVariationNotMet:
		if parent != "" {
			return parent, reason, true
		}
	}
	return "", "", false
}

// unmetCause tells which dependency disabled a flag, and why.
type unmetCause struct {
	flag   string
	reason string
}

// metadataWith returns a copy of the metadata with the cause of the unmet dependency, so that the history of
// the evaluations can tell a flag disabled by its parent from a flag disabled by its own configuration.
func (c unmetCause) metadataWith(metadata map[string]any) map[string]any {
	out := maps.Clone(metadata)
	if out == nil {
		out = make(map[string]any, 2)
	}
	out[MetadataDependency] = c.flag
	out[MetadataDependencyReason] = c.reason
	return out
}

// resolveParent returns the resolution details of the parent of a dependency, resolved once per memo, or the
// error code and message when the chain is invalid (depth cap). A missing parent is reported as a disabled one,
// with missing set to true.
func resolveParent(
	dep FlagDependency,
	evaluationCtx ffcontext.Context,
	flagContext Context,
) (details ResolutionDetails, missing bool, code ErrorCode, message string) {
	memo := flagContext.memo
	depth := len(memo.chain)
	entry, resolved := memo.parents[dep.Flag]
	if resolved && entry.missing {
		return ResolutionDetails{Reason: ReasonDisabled}, true, "", ""
	}
	if resolved {
		// same cap as a fresh resolution, so the result does not depend on what was evaluated before.
		if depth+entry.reach > MaxDependencyDepth {
			return ResolutionDetails{}, false, ErrorFlagConfiguration, depthMessage(memo.root)
		}
		memo.deepest = max(memo.deepest, depth+entry.reach)
		return entry.details, false, "", ""
	}

	var parent Flag
	found := false
	if flagContext.GetFlag != nil {
		parent, found = flagContext.GetFlag(dep.Flag)
	}
	if p, isInternal := parent.(*InternalFlag); isInternal && p == nil {
		parent = nil // a typed nil would panic in Value
	}
	if !found || parent == nil {
		// a missing parent is an unmet dependency, not an error (a resolver giving a nil flag is a missing flag).
		memo.remember(dep.Flag, memoizedParent{missing: true})
		return ResolutionDetails{Reason: ReasonDisabled}, true, "", ""
	}
	// only a parent that exists extends the chain: a missing one must not change the result of other flags.
	memo.deepest = max(memo.deepest, depth)
	if depth > MaxDependencyDepth {
		return ResolutionDetails{}, false, ErrorFlagConfiguration, depthMessage(memo.root)
	}
	outer := memo.deepest
	memo.deepest = 0
	_, entry.details = parent.Value(dep.Flag, evaluationCtx, flagContext)
	entry.reach = max(memo.deepest-depth, 0)
	memo.deepest = max(outer, memo.deepest)
	if !isChainError(entry.details) {
		memo.remember(dep.Flag, entry)
	}
	return entry.details, false, "", ""
}

// remember keeps the resolution of a parent for the rest of the pass.
func (m *dependencyMemo) remember(parent string, entry memoizedParent) {
	if m.parents == nil {
		m.parents = map[string]memoizedParent{}
	}
	m.parents[parent] = entry
}

// unmetDependency checks the dependencies of the flag, all of them must be met.
// It returns the cause when one is unmet (missing parent, parent disabled, variation condition not satisfied): the
// flag is then disabled, and the cause is the first unmet dependency of the list.
// A parent that cannot be evaluated, a cycle or a chain too deep are errors, returned as a non-empty error code
// and message.
// Every dependency is checked, so the result does not depend on the order of the list: an error is reported
// even if another dependency is unmet, and when several are in error the first one of the list is reported.
func (f *InternalFlag) unmetDependency(
	flagName string,
	evaluationCtx ffcontext.Context,
	flagContext Context,
) (*unmetCause, ErrorCode, string) {
	deps := f.GetDependsOn()
	if len(deps) == 0 {
		return nil, "", ""
	}
	flagContext = flagContext.WithMemo()
	defer flagContext.memo.enter(flagName)()

	var unmet *unmetCause
	for _, dep := range deps {
		cause, code, message := checkDependency(flagName, dep, evaluationCtx, flagContext)
		if code != "" {
			return nil, code, message
		}
		if unmet == nil {
			// keep checking: a cycle, a chain too deep or a parent in error further in the list is reported
			// whatever its position.
			unmet = cause
		}
	}
	return unmet, "", ""
}

// enter adds flagName to the chain being resolved and returns the function that removes it.
func (m *dependencyMemo) enter(flagName string) func() {
	if m.chain == nil {
		m.chain = map[string]struct{}{}
	}
	if len(m.chain) == 0 {
		m.root = flagName
	}
	m.chain[flagName] = struct{}{}
	return func() { delete(m.chain, flagName) }
}

// checkDependency resolves the parent of one dependency of the flag flagName. It returns the cause when the
// dependency is unmet, or the error code and message when it cannot be checked (cycle, chain too deep, parent
// that cannot be evaluated).
func checkDependency(
	flagName string,
	dep FlagDependency,
	evaluationCtx ffcontext.Context,
	flagContext Context,
) (*unmetCause, ErrorCode, string) {
	if _, inChain := flagContext.memo.chain[dep.Flag]; inChain {
		return nil, ErrorFlagConfiguration, circularMessage(flagName, dep.Flag)
	}
	details, missing, code, message := resolveParent(dep, evaluationCtx, flagContext)
	if code != "" {
		return nil, code, message
	}
	if isChainError(details) {
		return nil, details.ErrorCode, details.ErrorMessage
	}
	if details.Reason == ReasonError {
		// a parent that cannot be evaluated is not an unmet dependency: hiding its error behind a disabled
		// flag would make the misconfiguration invisible, so the error is surfaced on the child.
		// a Flag that reports an error without a code must not be read as a met dependency.
		code := details.ErrorCode
		if code == "" {
			code = ErrorCodeGeneral
		}
		return nil, code, fmt.Sprintf("dependency %q cannot be evaluated: %s", dep.Flag, details.ErrorMessage)
	}
	if reason := unmetReason(dep, details, missing); reason != "" {
		return &unmetCause{flag: dep.Flag, reason: reason}, "", ""
	}
	return nil, "", ""
}

// circularMessage is the error of a flag that is its own ancestor, found when flagName depends on parent.
func circularMessage(flagName, parent string) string {
	if flagName == parent {
		return fmt.Sprintf("%s: %q depends on itself", circularDependencyMessage, flagName)
	}
	return fmt.Sprintf("%s %q and %q", circularDependencyMessage, flagName, parent)
}

// DependencyDiagnostics inspects the dependencies of a set of flags and returns one message per problem that
// makes a dependency never (or wrongly) satisfied: unknown parent, variation or notVariation that the parent does
// not define (a typo in notVariation is always satisfied), circular dependency and chain deeper than
// MaxDependencyDepth (a flag is reported when its own evaluation would fail if every flag of its chain
// was enabled, so every flag of a long chain that goes over the cap is). The edge that closes a cycle is ignored
// for the depth, so a flag whose chain runs into a cycle may be covered only by the cycle message, or by none
// that names it. Messages are sorted, the flags are never rejected: a parent may legitimately be absent.
func DependencyDiagnostics(flags map[string]InternalFlag) []string {
	names := slices.Sorted(maps.Keys(flags))
	var out []string
	for _, name := range names {
		f := flags[name]
		for _, dep := range f.GetDependsOn() {
			out = append(out, dependencyDiagnostics(name, dep, flags)...)
		}
	}

	// Cycles and depth are checked on all the declared dependencies. The edge that closes a cycle is reported as
	// a cycle and ignored for the depth, so the depth of the flags of a cycle is a lower bound.
	walk := &dependencyWalk{flags: flags, state: map[string]int{}, depth: map[string]int{}}
	for _, name := range names {
		if walk.state[name] == walkNew {
			walk.visit(name)
		}
	}
	out = append(out, walk.cycles...)
	for _, name := range names {
		if walk.depth[name] > MaxDependencyDepth {
			out = append(out, fmt.Sprintf("flag %q: %s, %d levels of dependencies (maximum %d)",
				name, maxDepthMessage, walk.depth[name], MaxDependencyDepth))
		}
	}
	slices.Sort(out)
	return slices.Compact(out) // the same parent listed twice must not repeat a message
}

// dependencyDiagnostics reports the problems of one dependency of the flag name.
func dependencyDiagnostics(name string, dep FlagDependency, flags map[string]InternalFlag) []string {
	parent, ok := flags[dep.Flag]
	if !ok {
		return []string{fmt.Sprintf("flag %q depends on flag %q which does not exist", name, dep.Flag)}
	}
	var out []string
	known := knownVariations(&parent)
	for _, v := range []*string{dep.Variation, dep.NotVariation} {
		if v != nil && !known[*v] {
			out = append(out, fmt.Sprintf(
				"flag %q: dependency on flag %q uses variation %q which the parent does not define",
				name, dep.Flag, *v))
		}
	}
	return out
}

const (
	walkNew        = 0
	walkInProgress = 1
	walkDone       = 2
)

// dependencyWalk is a depth first walk of the declared dependencies, which finds the cycles and the depth of
// the chain of every flag.
type dependencyWalk struct {
	flags  map[string]InternalFlag
	state  map[string]int
	depth  map[string]int
	stack  []string
	cycles []string
}

func (w *dependencyWalk) visit(name string) {
	w.state[name] = walkInProgress
	w.stack = append(w.stack, name)
	f := w.flags[name]
	for _, dep := range f.GetDependsOn() {
		w.follow(name, dep.Flag)
	}
	w.stack = w.stack[:len(w.stack)-1]
	w.state[name] = walkDone
}

// follow walks the dependency of the flag name on parent, and raises the depth of name accordingly.
func (w *dependencyWalk) follow(name, parent string) {
	if _, ok := w.flags[parent]; !ok {
		return
	}
	if w.state[parent] == walkInProgress {
		start := slices.Index(w.stack, parent)
		cycle := append(slices.Clone(w.stack[start:]), parent)
		w.cycles = append(w.cycles, fmt.Sprintf("%s: %s", circularDependencyMessage, strings.Join(cycle, " -> ")))
		return
	}
	if w.state[parent] == walkNew {
		w.visit(parent)
	}
	w.depth[name] = max(w.depth[name], w.depth[parent]+1)
}

// knownVariations returns the variations of the flag, including the ones added by its scheduled steps.
func knownVariations(f *InternalFlag) map[string]bool {
	known := map[string]bool{}
	for name := range f.GetVariations() {
		known[name] = true
	}
	if f.Scheduled != nil {
		for _, step := range *f.Scheduled {
			for name := range step.GetVariations() {
				known[name] = true
			}
		}
	}
	return known
}

// unmetReason returns why a dependency is not met by its resolved parent, or an empty string when it is met.
func unmetReason(dep FlagDependency, parent ResolutionDetails, missing bool) string {
	switch {
	case missing:
		return DependencyReasonParentNotFound
	case parent.Reason == ReasonDisabled:
		return DependencyReasonParentDisabled
	case !dep.isSatisfiedBy(parent.Variant):
		return DependencyReasonVariationNotMet
	}
	return ""
}
