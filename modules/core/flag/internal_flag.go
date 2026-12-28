package flag

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/internalerror"
	"github.com/thomaspoignant/go-feature-flag/modules/core/utils"
)

const (
	PercentageMultiplier = float64(1000)
)

var _ Flag = &InternalFlag{}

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

	// DependsOn gates the flag on the state of other flags (its parents): the flag is disabled unless all of
	// them are in the expected state.
	DependsOn *[]FlagDependency `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty" toml:"dependsOn,omitempty" jsonschema:"-"` // nolint: lll
}

// ValueWithParents checks direct parents in declaration order using the flag's evaluation time.
// The first missing, disabled, errored or mismatched parent stops evaluation before the flag's
// own rules run. The result uses the SDK default, [ReasonDisabled] and [VariationSDKDefault],
// with no error code. The metadata identifies the parent in unmetDependsOnFlagName and
// the cause in unmetDependsOnReason.
//
// A flag with dependencies is never cacheable, even when all parents match.
func (f *InternalFlag) ValueWithParents(
	flagName string,
	evaluationCtx ffcontext.Context,
	flagContext Context,
	parentFlags ParentLookup,
) (any, ResolutionDetails) {
	evaluationCtx, evaluationDate := prepareEvaluation(evaluationCtx, flagContext.EvaluationContextEnrichment)

	// Direct callers such as WASM can evaluate a flag without validating it first.
	if err := f.validateScheduledDependencies(); err != nil {
		return constructEvaluationError(flagContext.DefaultSdkValue,
			evaluationCtx, ErrorFlagConfiguration, err.Error(), f.GetMetadata())
	}

	// A scheduled change can occur between lookups. Evaluate the child and all
	// of its parents at the same instant, including any progressive rollouts.
	if len(f.dependencies()) > 0 {
		result := f.checkParentDependency(evaluationCtx, flagContext, parentFlags, evaluationDate)
		if !result.met {
			return result.value, result.details
		}
	}

	flag, err := f.applyScheduledRolloutSteps(evaluationDate)
	if err != nil {
		return constructEvaluationError(flagContext.DefaultSdkValue,
			evaluationCtx, ErrorCodeGeneral, err.Error(), nil)
	}

	key, keyError := flag.GetBucketingKeyValue(evaluationCtx)
	if keyError != nil {
		return constructEvaluationError(flagContext.DefaultSdkValue,
			evaluationCtx, ErrorCodeTargetingKeyMissing, keyError.Error(), f.GetMetadata())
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

	queryCtx := &queryContext{ctx: evaluationCtx, evaluationDate: evaluationDate}
	variationSelection, err := flag.selectVariation(flagName, key, queryCtx)
	if err != nil {
		return constructEvaluationError(flagContext.DefaultSdkValue,
			evaluationCtx, ErrorFlagConfiguration, err.Error(), flag.GetMetadata())
	}

	// A flag can have a variation with value nil.
	// If the variation is not found, we return an error.
	value, exists := flag.lookupVariationValue(variationSelection.name)
	if !exists {
		return constructEvaluationError(flagContext.DefaultSdkValue, evaluationCtx, ErrorFlagConfiguration,
			fmt.Sprintf("invalid variation: %s does not exist", variationSelection.name), flag.GetMetadata())
	}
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
		Metadata:              constructMetadataRule(flag.GetMetadata(), variationSelection.ruleName),
		EvaluationContextUsed: evaluationCtx,
	}
}

// Value is returning the Value associate to the flag
func (f *InternalFlag) Value(
	flagName string,
	evaluationCtx ffcontext.Context,
	flagContext Context,
) (any, ResolutionDetails) {
	return f.ValueWithParents(flagName, evaluationCtx, flagContext, nil)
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
	// A parent's targeting or configuration can change the result of an otherwise static child.
	return !isDynamic && len(f.dependencies()) == 0
}

// selectVariation is doing the magic to select the variation that should be used for this specific user
// to always affect the user to the same segment we are using a hash of the flag name + key
func (f *InternalFlag) selectVariation(
	flagName, key string, queryCtx *queryContext) (variationSelection, error) {
	hasRule := len(f.GetRules()) != 0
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

// nolint: gocognit
// applyScheduledRolloutSteps is checking if the flag has a scheduled rollout configured.
// If yes we merge the changes to the current flag.
func (f *InternalFlag) applyScheduledRolloutSteps(evaluationDate time.Time) (*InternalFlag, error) {
	if f.Scheduled == nil {
		return f, nil
	}

	// We are doing a deep copy the flag to avoid modifying the original flag.
	// The deep copy is done to fix this issue https://github.com/thomaspoignant/go-feature-flag/issues/2256
	data, err := json.Marshal(f)
	if err != nil {
		return &InternalFlag{}, err
	}
	var flagCopy *InternalFlag
	if err := json.Unmarshal(data, &flagCopy); err != nil {
		return &InternalFlag{}, err
	}

	// JSON decodes numbers in variations as float64, which can round large integers.
	// Keep the private map and use the original typed values for it and each override.
	maps.Copy(flagCopy.GetVariations(), f.GetVariations())

	// A pointer to a nil slice is encoded as null and decodes to a nil pointer: no step to apply.
	if flagCopy.Scheduled == nil {
		return flagCopy, nil
	}

	// We only keep the steps that are already active (date in the past or now).
	// The steps are read from the copy, not from f: merging a step keeps references to its
	// percentages and progressive rollout, and a later step writes through them.
	dueSteps := make([]ScheduledStep, 0, len(*flagCopy.Scheduled))
	for i, step := range *flagCopy.Scheduled {
		if step.Date != nil &&
			(step.Date.Before(evaluationDate) || step.Date.Equal(evaluationDate)) {
			step.Variations = (*f.Scheduled)[i].Variations
			dueSteps = append(dueSteps, step)
		}
	}

	// We apply the steps in chronological order (oldest first) so that, when
	// several steps edit the same rule/field, the most recent step always wins
	// regardless of the order they are declared in the configuration.
	// The sort is stable so that steps sharing the exact same date keep their
	// declaration order (the last one declared is applied last, and wins).
	sort.SliceStable(dueSteps, func(i, j int) bool {
		return dueSteps[i].Date.Before(*dueSteps[j].Date)
	})

	// We apply the scheduled rollout
	for _, steps := range dueSteps {
		flagCopy.Rules = MergeSetOfRules(flagCopy.GetRules(), steps.GetRules())
		if steps.Disable != nil {
			flagCopy.Disable = steps.Disable
		}

		if steps.TrackEvents != nil {
			flagCopy.TrackEvents = steps.TrackEvents
		}

		if steps.DefaultRule != nil {
			flagCopy.DefaultRule.MergeRules(*steps.DefaultRule)
		}

		if steps.Variations != nil {
			maps.Copy(flagCopy.GetVariations(), steps.GetVariations())
		}

		if steps.Version != nil {
			flagCopy.Version = steps.Version
		}

		if steps.Experimentation != nil {
			if flagCopy.Experimentation == nil {
				flagCopy.Experimentation = &ExperimentationRollout{}
			}
			if steps.Experimentation.Start != nil {
				flagCopy.Experimentation.Start = steps.Experimentation.Start
			}
			if steps.Experimentation.End != nil {
				flagCopy.Experimentation.End = steps.Experimentation.End
			}
		}
	}
	return flagCopy, nil
}

// isExperimentationOver checks if we are in an experimentation or not
func (f *InternalFlag) isExperimentationOver(evaluationDate time.Time) bool {
	return f.Experimentation != nil &&
		((f.Experimentation.Start != nil && evaluationDate.Before(*f.Experimentation.Start)) ||
			(f.Experimentation.End != nil && evaluationDate.After(*f.Experimentation.End)))
}

// IsValid checks a single flag definition. Use IsValidWithParents when validating a flag configuration.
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

	return f.validateDependencies()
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

// GetVariationValue returns the value of the named variation or nil if it is missing.
func (f *InternalFlag) GetVariationValue(name string) any {
	value, _ := f.lookupVariationValue(name)
	return value
}

// lookupVariationValue distinguishes an explicitly nil value from an absent variation.
func (f *InternalFlag) lookupVariationValue(name string) (any, bool) {
	value, exists := f.GetVariations()[name]
	if value == nil {
		return nil, exists
	}
	return *value, true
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

// prepareEvaluation applies enrichment and resolves the clock once, before the first parent lookup.
func prepareEvaluation(ctx ffcontext.Context, enrichment map[string]any) (ffcontext.Context, time.Time) {
	if parent, ok := ctx.(*parentEvaluationContext); ok {
		// The child already applied enrichment and selected the evaluation time.
		return parent.Context, parent.date
	}
	if ctx == nil {
		ctx = ffcontext.NewEvaluationContext("")
	}
	if len(enrichment) > 0 {
		// The caller may share the context across goroutines. Enrich a copy.
		enriched := ffcontext.NewEvaluationContext(ctx.GetKey())
		maps.Copy(enriched.GetCustom(), ctx.GetCustom())
		maps.Copy(enriched.GetCustom(), enrichment)
		ctx = enriched
	}
	return ctx, DateFromContextOrDefault(ctx, time.Now())
}

func DateFromContextOrDefault(ctx ffcontext.Context, defaultDate time.Time) time.Time {
	if ctx != nil {
		if date := ctx.ExtractGOFFProtectedFields().CurrentDateTime; date != nil {
			return *date
		}
	}
	return defaultDate
}

// constructEvaluationError is returning the default value and a ResolutionDetails object with the error details.
// The flag is not evaluated and the metadata is enriched to explain why the error occurred.
// The flag is not cacheable because the error occurred.
func constructEvaluationError(
	defaultSdkValue any,
	evaluationCtx ffcontext.Context,
	errorCode ErrorCode,
	errorMessage string,
	metadata map[string]any) (any, ResolutionDetails) {
	return defaultSdkValue, ResolutionDetails{
		Variant:               VariationSDKDefault,
		Reason:                ReasonError,
		ErrorCode:             errorCode,
		ErrorMessage:          errorMessage,
		Metadata:              metadata,
		EvaluationContextUsed: evaluationCtx,
		Cacheable:             false,
	}
}
