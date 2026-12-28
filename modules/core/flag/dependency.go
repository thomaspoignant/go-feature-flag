package flag

import (
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
)

var _ ffcontext.Context = (*parentEvaluationContext)(nil)

// FlagDependency is a struct that represents a dependency between two flags.
type FlagDependency struct {
	// Name of the flag that this flag depends on.
	Name string `json:"flag" yaml:"flag" toml:"flag" jsonschema:"minLength=1"`

	// Variation of the flag that this flag depends on.
	Variation string `json:"variation" yaml:"variation" toml:"variation" jsonschema:"minLength=1"`
}

// ParentDependencyCheckResult is the result of checking if the flag dependencies are met.
type ParentDependencyCheckResult struct {
	met     bool
	value   any
	details ResolutionDetails
}

// GetDependsOn returns a copy of the flag's direct dependencies.
func (f *InternalFlag) GetDependsOn() []FlagDependency {
	return slices.Clone(f.dependencies())
}

// dependencies returns the shared slice for read-only use during evaluation.
func (f *InternalFlag) dependencies() []FlagDependency {
	if f.DependsOn == nil {
		return []FlagDependency{}
	}
	return *f.DependsOn
}

// validateDependencies checks the flag's dependency declarations.
func (f *InternalFlag) validateDependencies() error {
	dependencies := f.dependencies()
	for i, dependency := range dependencies {
		if dependency.Name == "" || dependency.Variation == "" {
			return fmt.Errorf("invalid dependsOn entry %d: flag and variation are required", i+1)
		}
		// A parent serves one variation at a time, so requiring two of them can never match.
		if slices.ContainsFunc(dependencies[:i], func(previous FlagDependency) bool {
			return previous.Name == dependency.Name
		}) {
			return fmt.Errorf("invalid dependsOn entry %d: flag %q is already listed", i+1, dependency.Name)
		}
	}
	return f.validateScheduledDependencies()
}

// Scheduled steps embed InternalFlag, but only the flag itself can declare dependencies.
func (f *InternalFlag) validateScheduledDependencies() error {
	if f.Scheduled == nil {
		return nil
	}
	for i := range *f.Scheduled {
		if (*f.Scheduled)[i].DependsOn != nil {
			return fmt.Errorf("invalid scheduledRollout step %d: dependsOn must be defined at the flag level", i+1)
		}
	}
	return nil
}

// definesVariation reports whether the flag or one of its scheduled steps defines the variation.
func (f *InternalFlag) definesVariation(name string) bool {
	if _, ok := f.GetVariations()[name]; ok {
		return true
	}
	return f.Scheduled != nil && slices.ContainsFunc(*f.Scheduled, func(step ScheduledStep) bool {
		_, ok := step.GetVariations()[name]
		return ok
	})
}

// IsValidWithParents checks the flag and its dependencies against the parent definitions.
// It rejects parents with dependencies of their own. For *InternalFlag parents, the required
// variation must be defined on the parent or one of its scheduled steps.
// Missing parents are handled at evaluation time.
func (f *InternalFlag) IsValidWithParents(parents ParentLookup) error {
	if err := f.IsValid(); err != nil || parents == nil {
		return err
	}
	for _, dependency := range f.dependencies() {
		parent := parents.Lookup(dependency.Name)
		if isNilParent(parent) {
			continue
		}
		if nested := parent.GetDependsOn(); len(nested) > 0 {
			return fmt.Errorf("cannot depend on flag %q because it depends on %q", dependency.Name, nested[0].Name)
		}
		if internal, ok := parent.(*InternalFlag); ok && !internal.definesVariation(dependency.Variation) {
			return fmt.Errorf("cannot depend on variation %q because flag %q does not define it",
				dependency.Variation, dependency.Name)
		}
	}
	return nil
}

// parentEvaluationContext supplies the child's evaluation time to Flag.Value
// without adding a timestamp to targeting attributes or exported events.
type parentEvaluationContext struct {
	// Context is the evaluation context for the parent flag.
	ffcontext.Context

	// date is the evaluation date for the parent flag.
	// It is used to ensure that the parent flag is evaluated at the same time as the child flag.
	// This is important to avoid race conditions when the parent flag is evaluated at a different time
	// than the child flag.
	date time.Time
}

func (c *parentEvaluationContext) ExtractGOFFProtectedFields() ffcontext.GoffContextSpecifics {
	fields := c.Context.ExtractGOFFProtectedFields()
	date := c.date
	fields.CurrentDateTime = &date
	return fields
}

// checkParentDependency stops at the first unmet dependency and records its cause.
func (f *InternalFlag) checkParentDependency(
	evaluationCtx ffcontext.Context,
	flagContext Context,
	parentFlags ParentLookup,
	evaluationDate time.Time,
) ParentDependencyCheckResult {
	parentCtx := &parentEvaluationContext{Context: evaluationCtx, date: evaluationDate}
	for _, dependsOn := range f.dependencies() {
		var parent Flag
		if parentFlags != nil {
			parent = parentFlags.Lookup(dependsOn.Name)
		}
		if isNilParent(parent) {
			val, details := f.unmetParentDependency(
				evaluationCtx, flagContext.DefaultSdkValue, DependencyReasonParentNotFound, dependsOn.Name)
			return ParentDependencyCheckResult{met: false, value: val, details: details}
		}

		// we are calling Value and not ValueWithParents to guarantee only 1 parent level evaluation
		_, parentDetails := parent.Value(dependsOn.Name, parentCtx, flagContext)
		// Custom flags can report an error code without setting the ERROR reason.
		if parentDetails.ErrorCode != "" || parentDetails.Reason == ReasonError {
			val, details := f.unmetParentDependency(
				evaluationCtx, flagContext.DefaultSdkValue, DependencyReasonParentErrored, dependsOn.Name)
			return ParentDependencyCheckResult{met: false, value: val, details: details}
		}
		if parentDetails.Reason == ReasonDisabled {
			val, details := f.unmetParentDependency(
				evaluationCtx, flagContext.DefaultSdkValue, DependencyReasonParentDisabled, dependsOn.Name)
			return ParentDependencyCheckResult{met: false, value: val, details: details}
		}

		if parentDetails.Variant != dependsOn.Variation {
			val, details := f.unmetParentDependency(
				evaluationCtx, flagContext.DefaultSdkValue, DependencyReasonVariationNotMet, dependsOn.Name)
			return ParentDependencyCheckResult{met: false, value: val, details: details}
		}
	}

	return ParentDependencyCheckResult{met: true}
}

// isNilParent detects typed nil pointers without using reflection for *InternalFlag.
func isNilParent(parent Flag) bool {
	switch p := parent.(type) {
	case *InternalFlag:
		return p == nil
	case nil:
		return true
	default:
		v := reflect.ValueOf(p)
		return v.Kind() == reflect.Pointer && v.IsNil()
	}
}

// unmetParentDependency returns the SDK default and records the first unmet dependency in the metadata.
func (f *InternalFlag) unmetParentDependency(
	evaluationCtx ffcontext.Context,
	defaultSdkValue any,
	unmetDependencyReason UnmetDependencyReason,
	unmetDependsOnFlagName string,
) (any, ResolutionDetails) {
	return defaultSdkValue, ResolutionDetails{
		Variant:               VariationSDKDefault,
		Reason:                ReasonDisabled,
		EvaluationContextUsed: evaluationCtx,
		Cacheable:             false,
		Metadata: constructMetadata(f.GetMetadata(), map[string]any{
			unmetDependsOnReasonKey:   unmetDependencyReason,
			unmetDependsOnFlagNameKey: unmetDependsOnFlagName,
		}),
	}
}
