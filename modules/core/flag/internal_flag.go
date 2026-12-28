package flag

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/internalerror"
	"github.com/thomaspoignant/go-feature-flag/modules/core/utils"
)

const (
	PercentageMultiplier = float64(1000)
)

// InternalFlag is the internal representation of a flag when using go-feature-flag.
// All the flags in your configuration files can have different format but will be
// converted into an InternalFlag to be used in the library.
type InternalFlag struct {
	// Variations are all the variations available for this flag. You can have as many variation as needed.
	Variations *map[string]*any `json:"variations,omitempty" yaml:"variations,omitempty" toml:"variations,omitempty"` // nolint:lll

	// Rules is the list of Rule for this flag.
	// This an optional field.
	Rules *[]Rule `json:"targeting,omitempty" yaml:"targeting,omitempty" toml:"targeting,omitempty"`

	// BucketingKey defines a source for a dynamic targeting key
	BucketingKey *string `json:"bucketingKey,omitempty" yaml:"bucketingKey,omitempty" toml:"bucketingKey,omitempty"`

	// DefaultRule is the originalRule applied after checking that any other rules
	// matched the user.
	DefaultRule *Rule `json:"defaultRule,omitempty" yaml:"defaultRule,omitempty" toml:"defaultRule,omitempty"`

	// Experimentation is your struct to configure an experimentation, it will allow you to configure a start date and
	// an end date for your flag.
	// When the experimentation is not running, the flag will serve the default value.
	Experimentation *ExperimentationRollout `json:"experimentation,omitempty" yaml:"experimentation,omitempty" toml:"experimentation,omitempty"` // nolint: lll

	// Scheduled is your struct to configure an update on some fields of your flag over time.
	// You can add several steps that updates the flag, this is typically used if you want to gradually add more user
	// in your flag.
	Scheduled *[]ScheduledStep `json:"scheduledRollout,omitempty" yaml:"scheduledRollout,omitempty" toml:"scheduledRollout,omitempty"` // nolint: lll

	// TrackEvents is false if you don't want to export the data in your data exporter.
	// Default value is true
	TrackEvents *bool `json:"trackEvents,omitempty" yaml:"trackEvents,omitempty" toml:"trackEvents,omitempty"`

	// Disable is true if the flag is disabled.
	Disable *bool `json:"disable,omitempty" yaml:"disable,omitempty" toml:"disable,omitempty"`

	// Version (optional) This field contains the version of the flag.
	// The version is manually managed when you configure your flags, and it is used to display the information
	// in the notifications and data collection.
	Version *string `json:"version,omitempty" yaml:"version,omitempty" toml:"version,omitempty"`

	// Metadata is a field containing information about your flag such as an issue tracker link, a description, etc ...
	Metadata *map[string]any `json:"metadata,omitempty" yaml:"metadata,omitempty" toml:"metadata,omitempty"`
}

// Value is returning the Value associate to the flag
func (f *InternalFlag) Value(
	flagName string,
	evaluationCtx ffcontext.Context,
	flagContext Context,
) (any, ResolutionDetails) {
	// if the evaluation context is nil, we create a new one with an empty key
	// this is to avoid any nil pointer exception.
	if evaluationCtx == nil {
		evaluationCtx = ffcontext.NewEvaluationContext("")
	}

	if len(flagContext.EvaluationContextEnrichment) > 0 {
		// The enrichment is merged into a copy: the caller owns evaluationCtx and may share it
		// across goroutines, so the evaluation must never write into it.
		enrichedCtx := ffcontext.NewEvaluationContext(evaluationCtx.GetKey())
		maps.Copy(enrichedCtx.GetCustom(), evaluationCtx.GetCustom())
		maps.Copy(enrichedCtx.GetCustom(), flagContext.EvaluationContextEnrichment)
		evaluationCtx = enrichedCtx
	}

	evaluationDate := DateFromContextOrDefault(evaluationCtx, time.Now())
	flag := f.applyScheduledRolloutSteps(evaluationDate)

	key, keyError := flag.GetBucketingKeyValue(evaluationCtx)
	if keyError != nil {
		return flagContext.DefaultSdkValue, ResolutionDetails{
			Variant:               VariationSDKDefault,
			Reason:                ReasonError,
			ErrorCode:             ErrorCodeTargetingKeyMissing,
			ErrorMessage:          keyError.Error(),
			Metadata:              f.GetMetadata(),
			EvaluationContextUsed: evaluationCtx,
		}
	}

	if flag.IsDisable() || flag.isExperimentationOver(evaluationDate) {
		return flagContext.DefaultSdkValue, ResolutionDetails{
			Variant:               VariationSDKDefault,
			Reason:                ReasonDisabled,
			Cacheable:             f.isCacheable(),
			Metadata:              f.GetMetadata(),
			EvaluationContextUsed: evaluationCtx,
		}
	}

	variationSelection, err := flag.selectVariation(flagName, key, evaluationCtx)
	if err != nil {
		return flagContext.DefaultSdkValue,
			ResolutionDetails{
				Variant:               VariationSDKDefault,
				Reason:                ReasonError,
				ErrorCode:             ErrorFlagConfiguration,
				ErrorMessage:          err.Error(),
				Metadata:              flag.GetMetadata(),
				EvaluationContextUsed: evaluationCtx,
			}
	}

	value := flag.GetVariationValue(variationSelection.name)
	if f.Scheduled != nil {
		// The rollout reads the original typed values. Isolate only the value we return.
		value = cloneScheduledValue(value)
	}
	return value, ResolutionDetails{
		Variant:               variationSelection.name,
		Reason:                variationSelection.reason,
		RuleIndex:             variationSelection.ruleIndex,
		RuleName:              variationSelection.ruleName,
		Cacheable:             variationSelection.cacheable,
		Metadata:              constructMetadata(flag.GetMetadata(), variationSelection.ruleName),
		EvaluationContextUsed: evaluationCtx,
	}
}

// selectEvaluationReason is choosing which reason has been chosen for the evaluation.
func selectEvaluationReason(
	hasRule, targetingMatch, isDynamic, isDefaultRule bool,
) ResolutionReason {
	if hasRule && targetingMatch {
		if isDynamic {
			return ReasonTargetingMatchSplit
		}
		return ReasonTargetingMatch
	}

	if isDefaultRule {
		if isDynamic {
			return ReasonSplit
		}
		if hasRule {
			return ReasonDefault
		}
		return ReasonStatic
	}
	return ReasonUnknown
}

func (f *InternalFlag) isCacheable() bool {
	isDynamic := (f.Scheduled != nil && len(*f.Scheduled) > 0) || f.Experimentation != nil
	return !isDynamic
}

// selectVariation is doing the magic to select the variation that should be used for this specific user
// to always affect the user to the same segment we are using a hash of the flag name + key
func (f *InternalFlag) selectVariation(
	flagName, key string, ctx ffcontext.Context) (variationSelection, error) {
	hasRule := len(f.GetRules()) != 0
	// Shared by all the rules below: the context is converted to a map at most once.
	queryCtx := &queryContext{ctx: ctx}
	// Check all targeting in order, the first to match will be the one used.
	if hasRule {
		for ruleIndex, target := range f.GetRules() {
			variationName, err := target.evaluate(key, queryCtx, flagName, false)
			if err != nil {
				// the targeting does not apply
				if errors.Is(err, errRuleNotApply) {
					continue
				}
				return variationSelection{}, err
			}
			matchedIndex := ruleIndex
			reason := selectEvaluationReason(hasRule, true, target.IsDynamic(), false)
			return variationSelection{
				name:      variationName,
				reason:    reason,
				ruleIndex: &matchedIndex,
				ruleName:  f.GetRules()[matchedIndex].Name,
				cacheable: f.isCacheable() && target.ProgressiveRollout == nil,
			}, err
		}
	}

	if f.DefaultRule == nil {
		return variationSelection{}, fmt.Errorf("no default targeting for the flag")
	}

	variationName, err := f.GetDefaultRule().evaluate(key, queryCtx, flagName, true)
	if err != nil {
		return variationSelection{}, err
	}

	reason := selectEvaluationReason(hasRule, false, f.GetDefaultRule().IsDynamic(), true)
	return variationSelection{
		name:      variationName,
		reason:    reason,
		cacheable: f.isCacheable() && f.GetDefaultRule().ProgressiveRollout == nil,
	}, nil
}

// applyScheduledRolloutSteps is checking if the flag has a scheduled rollout configured.
// If yes we merge the changes to the current flag.
func (f *InternalFlag) applyScheduledRolloutSteps(evaluationDate time.Time) *InternalFlag {
	if f.Scheduled == nil || len(*f.Scheduled) == 0 {
		return f
	}

	scheduled := *f.Scheduled
	var dueBuf [16]int
	dueIndices := dueBuf[:0]
	for i := range scheduled {
		if scheduled[i].Date != nil && !scheduled[i].Date.After(evaluationDate) {
			dueIndices = append(dueIndices, i)
		}
	}
	if len(dueIndices) == 0 {
		return f
	}

	// We apply the steps in chronological order (oldest first) so that, when
	// several steps edit the same rule/field, the most recent step always wins
	// regardless of the order they are declared in the configuration.
	// The sort is stable so that steps sharing the exact same date keep their
	// declaration order (the last one declared is applied last, and wins).
	if len(dueIndices) > 1 {
		slices.SortStableFunc(dueIndices, func(a, b int) int {
			return scheduled[a].Date.Compare(*scheduled[b].Date)
		})
	}

	// Copy only the fields that merging due steps writes to, so the shared flag and its
	// scheduled steps are never modified during evaluation (see #2256) and metadata keeps
	// its original Go types instead of going through JSON.
	merger := scheduledRolloutMerger{flag: *f}
	for _, idx := range dueIndices {
		merger.applyStep(&scheduled[idx])
	}
	return &merger.flag
}

// scheduledRolloutMerger applies due scheduled steps into a shallow copy of an InternalFlag,
// lazily cloning each mutable field on its first write so the shared flag is never modified.
type scheduledRolloutMerger struct {
	flag                  InternalFlag
	defaultRuleCloned     bool
	variationsCloned      bool
	experimentationCloned bool
}

func (m *scheduledRolloutMerger) applyStep(step *ScheduledStep) {
	if step.Rules != nil && len(*step.Rules) > 0 {
		m.flag.Rules = MergeSetOfRules(m.flag.GetRules(), *step.Rules)
	}
	if step.Disable != nil {
		m.flag.Disable = step.Disable
	}
	if step.TrackEvents != nil {
		m.flag.TrackEvents = step.TrackEvents
	}
	if step.DefaultRule != nil {
		m.mergeDefaultRule(*step.DefaultRule)
	}
	if step.Variations != nil {
		m.mergeVariations(*step.Variations)
	}
	if step.Version != nil {
		m.flag.Version = step.Version
	}
	if step.Experimentation != nil {
		m.mergeExperimentation(step.Experimentation)
	}
}

func (m *scheduledRolloutMerger) mergeDefaultRule(updated Rule) {
	if !m.defaultRuleCloned {
		var rule Rule
		if m.flag.DefaultRule != nil {
			rule = *m.flag.DefaultRule
		}
		m.flag.DefaultRule = &rule
		m.defaultRuleCloned = true
	}
	m.flag.DefaultRule.MergeRules(updated)
}

func (m *scheduledRolloutMerger) mergeVariations(updated map[string]*any) {
	if !m.variationsCloned {
		existing := m.flag.GetVariations()
		cloned := make(map[string]*any, len(existing)+len(updated))
		maps.Copy(cloned, existing)
		m.flag.Variations = &cloned
		m.variationsCloned = true
	}
	maps.Copy(*m.flag.Variations, updated)
}

func (m *scheduledRolloutMerger) mergeExperimentation(updated *ExperimentationRollout) {
	if !m.experimentationCloned {
		var exp ExperimentationRollout
		if m.flag.Experimentation != nil {
			exp = *m.flag.Experimentation
		}
		m.flag.Experimentation = &exp
		m.experimentationCloned = true
	}
	if updated.Start != nil {
		m.flag.Experimentation.Start = updated.Start
	}
	if updated.End != nil {
		m.flag.Experimentation.End = updated.End
	}
}

// isExperimentationOver checks if we are in an experimentation or not
func (f *InternalFlag) isExperimentationOver(evaluationDate time.Time) bool {
	return f.Experimentation != nil &&
		((f.Experimentation.Start != nil && evaluationDate.Before(*f.Experimentation.Start)) ||
			(f.Experimentation.End != nil && evaluationDate.After(*f.Experimentation.End)))
}

// IsValid is checking if the current flag is valid.
func (f *InternalFlag) IsValid() error {
	if len(f.GetVariations()) == 0 {
		return fmt.Errorf("no variation available")
	}

	// Check that all variation has the same types
	expectedVarType := ""
	variations := f.GetVariations()
	for _, name := range slices.Sorted(maps.Keys(variations)) {
		value := variations[name]
		if value == nil {
			return fmt.Errorf("nil value for variation: %s", name)
		}
		if expectedVarType != "" {
			currentType, err := utils.JSONTypeExtractor(*value)
			if err != nil {
				return err
			}
			if currentType != expectedVarType {
				return fmt.Errorf("all variations should have the same type")
			}
		} else {
			var err error
			expectedVarType, err = utils.JSONTypeExtractor(*value)
			if err != nil {
				return err
			}
		}
	}

	// Validate that we have a default Rule
	if f.GetDefaultRule() == nil {
		return fmt.Errorf("missing default rule")
	}

	const isDefaultRule = true
	// Validate rules
	if err := f.GetDefaultRule().IsValid(isDefaultRule, f.GetVariations()); err != nil {
		return err
	}

	ruleNames := map[string]any{}
	for _, rule := range f.GetRules() {
		if err := rule.IsValid(!isDefaultRule, f.GetVariations()); err != nil {
			return err
		}

		// Check if we have duplicated rule name
		if _, ok := ruleNames[rule.GetName()]; ok && rule.GetName() != "" {
			return fmt.Errorf("duplicated rule name: %s", rule.GetName())
		} else if rule.GetName() != "" {
			ruleNames[rule.GetName()] = nil
		}
	}

	return nil
}

// GetVariations is the getter of the field Variations
func (f *InternalFlag) GetVariations() map[string]*any {
	if f.Variations == nil {
		return map[string]*any{}
	}
	return *f.Variations
}

func (f *InternalFlag) GetRules() []Rule {
	if f.Rules == nil {
		return []Rule{}
	}
	return *f.Rules
}

func (f *InternalFlag) GetRuleIndexByName(name string) *int {
	for index, rule := range f.GetRules() {
		if rule.GetName() == name {
			return &index
		}
	}
	return nil
}

// GetDefaultRule is the getter of the field DefaultRule
func (f *InternalFlag) GetDefaultRule() *Rule {
	return f.DefaultRule
}

// IsTrackEvents is the getter of the field TrackEvents
func (f *InternalFlag) IsTrackEvents() bool {
	if f.TrackEvents == nil {
		return true
	}
	return *f.TrackEvents
}

// IsDisable is the getter for the field Disable
func (f *InternalFlag) IsDisable() bool {
	if f.Disable == nil {
		return false
	}
	return *f.Disable
}

// GetVersion is the getter for the field Version
func (f *InternalFlag) GetVersion() string {
	if f.Version == nil {
		return ""
	}
	return *f.Version
}

// GetVariationValue return the value of variation from his name
func (f *InternalFlag) GetVariationValue(name string) any {
	if v, exists := f.GetVariations()[name]; exists && v != nil {
		return *v
	}
	return nil
}

// GetBucketingKey return the name of the custom bucketing key if we are using one.
func (f *InternalFlag) GetBucketingKey() string {
	if f.BucketingKey == nil {
		return ""
	}
	return *f.BucketingKey
}

// RequiresBucketing checks if the flag requires a bucketing key for evaluation
// A flag requires bucketing if it has percentage-based rules or progressive rollouts,
// including those introduced by scheduled rollout steps
func (f *InternalFlag) RequiresBucketing() bool {
	// Check if default rule requires bucketing and if any targeting rule requires bucketing
	if f.defaultRuleRequiresBucketing() || f.rulesRequireBucketing(f.GetRules()) {
		return true
	}

	// Check if any scheduled rollout steps introduce bucketing requirements
	if f.Scheduled != nil {
		for _, step := range *f.Scheduled {
			if step.defaultRuleRequiresBucketing() || step.rulesRequireBucketing(step.GetRules()) {
				return true
			}
		}
	}
	return false
}

// rulesRequireBucketing checks if any of the rules require bucketing
func (f *InternalFlag) rulesRequireBucketing(rules []Rule) bool {
	for _, rule := range rules {
		if rule.RequiresBucketing() {
			return true
		}
	}
	return false
}

// defaultRuleRequiresBucketing checks if the default rule requires bucketing
func (f *InternalFlag) defaultRuleRequiresBucketing() bool {
	return f.DefaultRule != nil && f.DefaultRule.RequiresBucketing()
}

// GetBucketingKeyValue return the value of the bucketing key from the context
// If requiresBucketing is false, it allows empty keys for flags that don't need them
func (f *InternalFlag) GetBucketingKeyValue(ctx ffcontext.Context) (string, error) {
	// Cache the bucketing requirement check to avoid multiple calls
	requiresBucketing := f.RequiresBucketing()

	// Check if custom bucketing key is provided
	if f.BucketingKey != nil {
		key := f.GetBucketingKey()
		if key == "" {
			return ctx.GetKey(), nil
		}

		value, err := utils.GetNestedFieldValue(ctx.GetCustom(), key)
		if err != nil {
			return "", fmt.Errorf("impossible to find bucketingKey in context: %w", err)
		}

		switch v := value.(type) {
		case string:
			if v == "" {
				return f.requiresBucketingCheck(requiresBucketing, "bucketing")
			}
			return v, nil
		default:
			return "", fmt.Errorf("invalid bucketing key")
		}
	}

	// Check if targeting key is required for this flag
	if ctx.GetKey() == "" {
		return f.requiresBucketingCheck(requiresBucketing, "targeting")
	}

	return ctx.GetKey(), nil
}

// requiresBucketingCheck checks if the bucketing is required and returns the appropriate error
func (f *InternalFlag) requiresBucketingCheck(requiresBucketing bool, key string) (string, error) {
	if requiresBucketing {
		return "", &internalerror.EmptyBucketingKeyError{Message: fmt.Sprintf("Empty %s key", key)}
	}
	return "", nil
}

// GetMetadata returns a copy of the metadata associated to the flag.
// The flag is shared by every evaluation, so callers get their own map and may modify it.
func (f *InternalFlag) GetMetadata() map[string]any {
	if f.Metadata == nil {
		return nil
	}
	return maps.Clone(*f.Metadata)
}

func DateFromContextOrDefault(ctx ffcontext.Context, defaultDate time.Time) time.Time {
	if ctx == nil || ctx.ExtractGOFFProtectedFields().CurrentDateTime == nil {
		return defaultDate
	}
	return *ctx.ExtractGOFFProtectedFields().CurrentDateTime
}
