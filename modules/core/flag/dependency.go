package flag

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
)

// FlagDependency is a struct that represents a dependency between two flags.
type FlagDependency struct {
	// Name of the flag that this flag depends on.
	Name string `json:"flag" yaml:"flag" toml:"flag"`

	// Variation of the flag that this flag depends on.
	Variation string `json:"variation" yaml:"variation" toml:"variation"`
}

// ParentDependencyCheckResult is the result of checking if the flag dependencies are met.
type ParentDependencyCheckResult struct {
	met       bool
	cacheable bool
	value     any
	details   ResolutionDetails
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

// validateDependencies rejects incomplete entries, they can never be met.
func (f *InternalFlag) validateDependencies() error {
	for i, dependency := range f.dependencies() {
		if dependency.Name == "" || dependency.Variation == "" {
			return fmt.Errorf("invalid dependsOn entry %d: flag and variation are required", i+1)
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
// It rejects dependencies deeper than one level and variations that the parent does not define.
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

// checkParentDependency is checking if the flag dependencies are met.
// If not, it returns the default value and a ResolutionDetails object with the error details.
// The flag is not evaluated and the metadata is enriched to explain why the dependency is not met.
// The flag is not cacheable because the dependency is not met.
func (f *InternalFlag) checkParentDependency(
	evaluationCtx ffcontext.Context,
	flagContext Context,
	parentFlags ParentLookup,
) ParentDependencyCheckResult {
	cacheable := true

	for _, dependsOn := range f.dependencies() {
		var parent Flag
		if parentFlags != nil {
			parent = parentFlags.Lookup(dependsOn.Name)
		}
		if isNilParent(parent) {
			val, details := f.unmetParentDependency(
				evaluationCtx, flagContext.DefaultSdkValue, DependencyReasonParentNotFound, dependsOn.Name)
			return ParentDependencyCheckResult{met: false, cacheable: false, value: val, details: details}
		}

		// we are calling Value and not ValueWithParents to guarantee only 1 parent level evaluation
		_, parentDetails := parent.Value(dependsOn.Name, evaluationCtx, flagContext)
		if parentDetails.Reason == ReasonDisabled {
			val, details := f.unmetParentDependency(
				evaluationCtx, flagContext.DefaultSdkValue, DependencyReasonParentDisabled, dependsOn.Name)
			return ParentDependencyCheckResult{met: false, cacheable: false, value: val, details: details}
		}
		if parentDetails.Reason == ReasonError {
			val, details := f.unmetParentDependency(
				evaluationCtx, flagContext.DefaultSdkValue, DependencyReasonParentErrored, dependsOn.Name)
			return ParentDependencyCheckResult{met: false, cacheable: false, value: val, details: details}
		}

		if parentDetails.Variant != dependsOn.Variation {
			val, details := f.unmetParentDependency(
				evaluationCtx, flagContext.DefaultSdkValue, DependencyReasonVariationNotMet, dependsOn.Name)
			return ParentDependencyCheckResult{met: false, cacheable: false, value: val, details: details}
		}

		// if any parent is not cacheable, the flag is not cacheable
		cacheable = cacheable && parentDetails.Cacheable
	}

	return ParentDependencyCheckResult{
		met:       true,
		cacheable: cacheable,
	}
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

// unmetParentDependency is returning the default value and a ResolutionDetails object with the error details.
// The flag is not evaluated and the metadata is enriched to explain why the dependency is not met.
// The flag is not cacheable because the dependency is not met.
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
