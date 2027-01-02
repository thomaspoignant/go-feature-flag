package flag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/internalerror"
	"github.com/thomaspoignant/go-feature-flag/modules/core/utils"
)

type QueryFormat = string

const (
	NikunjyQueryFormat   QueryFormat = "nikunjy"
	JSONLogicQueryFormat QueryFormat = "jsonlogic"
)

// Rule represents a rule applied by the flag.
type Rule struct {
	// Name is the name of the rule, this field is mandatory if you want
	// to update the rule during scheduled rollout
	Name *string `json:"name,omitempty" yaml:"name,omitempty" toml:"name,omitempty" jsonschema:"title=name,description=Name is the name of the rule. This field is mandatory if you want to update the rule during scheduled rollout."` // nolint: lll

	// Query represents the query used to target the audience of the flag.
	Query *string `json:"query,omitempty" yaml:"query,omitempty" toml:"query,omitempty" jsonschema:"title=query,description=The query that allow to check in the evaluation context match. Note: in the defaultRule field query is ignored."` // nolint: lll

	// VariationResult represents the variation name to use if the rule apply for the user.
	// In case we have a percentage field in the config VariationResult is ignored
	VariationResult *string `json:"variation,omitempty" yaml:"variation,omitempty" toml:"variation,omitempty" jsonschema:"title=variation,description=The variation name to use if the rule apply for the user. In case we have a percentage field in the config this field is ignored"` // nolint: lll

	// Percentages represents the percentage we should give to each variation.
	// example: variationA = 10%, variationB = 80%, variationC = 10%
	Percentages *map[string]float64 `json:"percentage,omitempty" yaml:"percentage,omitempty" toml:"percentage,omitempty" jsonschema:"title=percentage,description=Represents the percentage we should give to each variation."` // nolint: lll

	// ProgressiveRollout is your struct to configure a progressive rollout deployment of your flag.
	// It will allow you to ramp up the percentage of your flag over time.
	// You can decide at which percentage you starts with and at what percentage you ends with in your release ramp.
	// Before the start date we will serve the initial percentage and, after we will serve the end percentage.
	ProgressiveRollout *ProgressiveRollout `json:"progressiveRollout,omitempty" yaml:"progressiveRollout,omitempty" toml:"progressiveRollout,omitempty" jsonschema:"title=progressiveRollout,description=Configure a progressive rollout deployment of your flag."` // nolint: lll

	// Disable indicates that this rule is disabled.
	Disable *bool `json:"disable,omitempty" yaml:"disable,omitempty" toml:"disable,omitempty" jsonschema:"title=disable,description=Indicates that this rule is disabled."` // nolint: lll
}

// RequiresBucketing checks if this rule requires a bucketing key for evaluation
func (r *Rule) RequiresBucketing() bool {
	// Rules with percentages need bucketing for distribution
	if r.Percentages != nil && len(r.GetPercentages()) > 0 {
		return true
	}

	// Rules with progressive rollout need bucketing
	if r.ProgressiveRollout != nil {
		return true
	}

	return false
}

// Evaluate is checking if the rule applies to for the user.
// If yes, it returns the variation you should use for this rule.
func (r *Rule) Evaluate(key string, ctx ffcontext.Context, flagName string, isDefault bool,
) (string, error) {
	queryCtx := &queryContext{ctx: ctx, evaluationDate: DateFromContextOrDefault(ctx, time.Now())}
	v, err := r.evaluate(key, queryCtx, flagName, isDefault)
	if errors.Is(err, errRuleNotApply) {
		return "", &internalerror.RuleNotApplyError{Context: ctx}
	}
	return v, err
}

// errRuleNotApply is returned by evaluate when the rule does not apply to the context.
// It is a sentinel to avoid allocating a RuleNotApplyError for every non-matching rule.
var errRuleNotApply = errors.New("rule does not apply")

// evaluate is Evaluate reading the context through queryCtx, which the caller can share
// across the rules of a flag.
func (r *Rule) evaluate(key string, queryCtx *queryContext, flagName string, isDefault bool,
) (string, error) {
	ctx := queryCtx.ctx
	// Only require key if this rule needs bucketing
	if key == "" && r.RequiresBucketing() {
		return "", fmt.Errorf("evaluate Rule: no key for bucketing-required rule")
	}

	// check that we have an evaluation context
	if ctx == nil {
		return "", fmt.Errorf("evaluate Rule: no evaluation context")
	}

	// Check if the rule applies for this user
	ruleApply := isDefault
	if !ruleApply {
		ruleApply = evaluateRule(getCompiledQuery(r.GetQuery()), queryCtx)
	}
	if !ruleApply || (!isDefault && r.IsDisable()) {
		return "", errRuleNotApply
	}
	if r.ProgressiveRollout != nil {
		if key == "" {
			return "", fmt.Errorf("progressive rollout requires a bucketing key")
		}
		return r.EvaluateProgressiveRollout(key, flagName, queryCtx.evaluationDate)
	}
	if r.Percentages != nil && len(r.GetPercentages()) > 0 {
		if key == "" {
			return "", fmt.Errorf("percentage rollout requires a bucketing key")
		}
		return r.EvaluatePercentageRollout(key, flagName)
	}
	if r.VariationResult != nil {
		return r.GetVariationResult(), nil
	}
	return "", fmt.Errorf("error in the configuration, no variation available for this rule")
}

// queryContext is the evaluation context as targeting queries read it. The map is built on
// first use and shared by every rule of a flag, so a flag with several targeting rules
// converts the context once per evaluation instead of once per rule. Because it is shared,
// the query engines must only read the map, never modify it. The JSON form JsonLogic reads
// is shared the same way.
type queryContext struct {
	ctx                  ffcontext.Context
	evaluationDate       time.Time
	parsedEvalCtxAsMap   map[string]any
	parsedEvalCtxAsBytes []byte
	parsedEvalCtxAsData  any
}

func (q *queryContext) mapOnce() map[string]any {
	if q.parsedEvalCtxAsMap == nil {
		q.parsedEvalCtxAsMap = utils.ContextToMap(q.ctx)
	}
	return q.parsedEvalCtxAsMap
}

func (q *queryContext) jsonOnce() ([]byte, error) {
	if q.parsedEvalCtxAsBytes == nil {
		var err error
		if q.parsedEvalCtxAsBytes, err = json.Marshal(q.mapOnce()); err != nil {
			return nil, err
		}
	}
	return q.parsedEvalCtxAsBytes, nil
}

// dataOnce is the context decoded from its JSON form, which is the only shape JsonLogic accepts.
func (q *queryContext) dataOnce() (any, error) {
	if q.parsedEvalCtxAsData == nil {
		if data, ok := asJSONData(q.mapOnce(), 0); ok {
			q.parsedEvalCtxAsData = data
			return data, nil
		}
		raw, err := q.jsonOnce()
		if err != nil {
			return nil, err
		}
		var data any
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, err
		}
		q.parsedEvalCtxAsData = data
	}
	return q.parsedEvalCtxAsData, nil
}

func evaluateRule(compiled *compiledQuery, queryCtx *queryContext) (success bool) {
	query := compiled.trimmed
	if query == "" {
		return true
	}
	mapCtx := queryCtx.mapOnce()

	// Catch any panics that may occur during evaluation
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(context.Background(), "panic recovered while evaluating query",
				slog.Any("panic", r),
				slog.String("query", query),
			)
			success = false
		}
	}()

	// mapCtx is shared by every rule of the flag: a query engine must not modify it.
	switch compiled.format {
	case JSONLogicQueryFormat:
		if compiled.jsonLogic == nil {
			return false
		}
		data, err := queryCtx.dataOnce()
		if err != nil {
			slog.ErrorContext(context.Background(), "error while marshalling the context for the jsonlogic query",
				slog.Any("mapCtx", mapCtx), slog.Any("error", err.Error()))
			return false
		}
		result, err := compiled.jsonLogic.Apply(data)
		if err != nil {
			slog.ErrorContext(context.Background(), "error while evaluating the jsonlogic query",
				slog.String("query", query), slog.Any("error", err.Error()))
			return false
		}
		return isJSONLogicTruthy(result)
	default:
		ev, err := getNikunjyEvaluator(query)
		if err != nil {
			slog.Error("error while parsing the nikunjy query",
				slog.String("query", query), slog.Any("error", err))
			return false
		}
		ok, err := ev.process(mapCtx)
		if err != nil {
			slog.Error("error while evaluating the nikunjy query",
				slog.String("query", query), slog.Any("error", err))
			return false
		}
		return ok
	}
}

// EvaluateProgressiveRollout is evaluating the progressive rollout for the rule.
func (r *Rule) EvaluateProgressiveRollout(
	key, flagName string,
	evaluationDate time.Time,
) (string, error) {
	progressiveRolloutMaxPercentage := uint32(100 * PercentageMultiplier)
	hashID := utils.BuildHash(flagName, key, progressiveRolloutMaxPercentage)
	variation, err := r.getVariationFromProgressiveRollout(hashID, evaluationDate)
	if err != nil {
		return variation, err
	}
	return variation, nil
}

// EvaluatePercentageRollout is evaluating the percentage rollout for the rule.
func (r *Rule) EvaluatePercentageRollout(key, flagName string) (string, error) {
	percentages := r.GetPercentages()

	// we need to sort the names to be sure we are constantly affecting the users to the same bucket.
	// Map are not ordered in GO, so we have to order the variationNames to be able to compute the same numbers for the
	// buckets every time we are in this function.
	var buf [16]string
	names := buf[:0]
	for k := range percentages {
		names = append(names, k)
	}
	slices.Sort(names)

	// The sum is computed in the order of the sorted names and not in the order of the map, because adding the same
	// floats in another order can give another result (33.3 + 33.3 + 33.4 is 100 or 99.99999999999999), and the
	// size of the hash space must be the same every time a user is evaluated.
	m := 0.0
	for _, name := range names {
		m += percentages[name]
	}
	maxPercentage := uint32(m * PercentageMultiplier)
	hashID := utils.BuildHash(flagName, key, maxPercentage)
	variationName, err := getVariationFromPercentage(percentages, names, hashID)
	if err != nil {
		return "", err
	}
	return variationName, nil
}

// IsDynamic reports whether the rule can return different variations across users or over time.
func (r *Rule) IsDynamic() bool {
	if r.ProgressiveRollout != nil {
		return true
	}

	// Percentages are relative weights, so a weight of 100 can still be part of a split.
	positiveWeights := 0
	for _, weight := range r.GetPercentages() {
		if weight > 0 {
			positiveWeights++
			if positiveWeights == 2 {
				return true
			}
		}
	}
	return false
}

func (r *Rule) getVariationFromProgressiveRollout(
	hash uint32,
	evaluationDate time.Time,
) (string, error) {
	isRolloutValid := r.ProgressiveRollout != nil &&
		r.ProgressiveRollout.Initial != nil &&
		r.ProgressiveRollout.Initial.Date != nil &&
		r.ProgressiveRollout.Initial.Variation != nil &&
		r.ProgressiveRollout.End != nil &&
		r.ProgressiveRollout.End.Date != nil &&
		r.ProgressiveRollout.End.Variation != nil &&
		r.ProgressiveRollout.End.Date.After(*r.ProgressiveRollout.Initial.Date)

	if isRolloutValid {
		if evaluationDate.Before(*r.ProgressiveRollout.Initial.Date) {
			return *r.ProgressiveRollout.Initial.Variation, nil
		}

		// We are between initial and end
		initialPercentage := r.ProgressiveRollout.Initial.getPercentage() * PercentageMultiplier
		// Default the end percentage to 100% when it is unset or out of range.
		// This is computed locally, without writing it back into the rule, to
		// avoid mutating the shared flag configuration that is evaluated
		// concurrently for every user (data race).
		endPct := r.ProgressiveRollout.End.getPercentage()
		if endPct == 0 || endPct > 100 {
			endPct = 100
		}
		endPercentage := endPct * PercentageMultiplier
		nbSec := r.ProgressiveRollout.End.Date.Unix() - r.ProgressiveRollout.Initial.Date.Unix()
		percentage := endPercentage - initialPercentage
		percentPerSec := percentage / float64(nbSec)

		var currentPercentage float64
		// Cap the percentage at endPercentage if evaluation date is at or after end date
		if !evaluationDate.Before(*r.ProgressiveRollout.End.Date) {
			currentPercentage = endPercentage
		} else {
			c := evaluationDate.Unix() - r.ProgressiveRollout.Initial.Date.Unix()
			currentPercentage = float64(c)*percentPerSec + initialPercentage
		}

		// The percentage represents how many users get the END variation
		// Users with hash < currentPercentage get END variation
		// Users with hash >= currentPercentage get INITIAL variation
		if hash < uint32(currentPercentage) {
			return r.ProgressiveRollout.End.getVariation(), nil
		}
		return r.ProgressiveRollout.Initial.getVariation(), nil
	}
	return "", fmt.Errorf("error in the progressive rollout, missing params")
}

// getVariationFromPercentage returns the variation of the bucket that contains the hash.
// names are the names of the variations in percentages, sorted.
func getVariationFromPercentage(percentages map[string]float64, names []string, hash uint32) (string, error) {
	// HACK: we are iterating in reverse order to support the legacy format of the flags (before 1.0.0) and to be sure
	// to always have "True" before "False"
	start := float64(0)
	last := -1
	for i := len(names) - 1; i >= 0; i-- {
		end := start + (percentages[names[i]] * PercentageMultiplier)
		if uint32(start) <= hash && uint32(end) > hash {
			return names[i], nil
		}
		if uint32(end) > uint32(start) {
			last = i
		}
		start = end
	}
	// The hash is lower than the sum of the percentages, but the buckets are added one by one and the float precision
	// can make the last one end just below this sum (2.6 + 32.3 + 65.1 is 100, but the 3 buckets end at 99999 and
	// not at 100000). A hash above all the buckets is in this gap, so it belongs to the last bucket.
	if last >= 0 && hash >= uint32(start) {
		return names[last], nil
	}
	return "", fmt.Errorf("impossible to find the variation")
}

// MergeRules is merging 2 rules.
// It is used when we have to update a rule in a scheduled rollout.
func (r *Rule) MergeRules(updatedRule Rule) {
	if updatedRule.Disable != nil {
		r.Disable = updatedRule.Disable
	}

	if updatedRule.Query != nil {
		r.Query = updatedRule.Query
	}

	if updatedRule.VariationResult != nil {
		r.VariationResult = updatedRule.VariationResult
	}

	if updatedRule.ProgressiveRollout != nil {
		c := r.GetProgressiveRollout()
		if updatedRule.ProgressiveRollout.Initial != nil {
			c.Initial.mergeStep(updatedRule.ProgressiveRollout.Initial)
		}

		if updatedRule.ProgressiveRollout.End != nil {
			c.End.mergeStep(updatedRule.ProgressiveRollout.End)
		}
		r.ProgressiveRollout = &c
	}

	if updatedRule.Percentages != nil {
		updatedPercentages := updatedRule.GetPercentages()
		mergedPercentages := r.GetPercentages()
		for key, percentage := range updatedPercentages {
			// When you set a negative percentage we are not taking it in consideration.
			if percentage < 0 {
				delete(mergedPercentages, key)
				continue
			}
			mergedPercentages[key] = percentage
		}
		r.Percentages = &mergedPercentages
	}
}

// GetTrimmedQuery is removing the break lines and return
func (r *Rule) GetTrimmedQuery() string {
	return utils.StrTrim(r.GetQuery())
}

// GetQueryFormat is returning the format used for the query
func (r *Rule) GetQueryFormat() QueryFormat {
	return queryFormatOf(r.GetTrimmedQuery())
}

// queryFormatOf returns the format of an already trimmed query.
func queryFormatOf(trimmedQuery string) QueryFormat {
	if utils.IsJSONObject(trimmedQuery) {
		return JSONLogicQueryFormat
	}
	return NikunjyQueryFormat
}

func (r *Rule) GetQuery() string {
	if r.Query == nil {
		return ""
	}

	return *r.Query
}

func (r *Rule) GetVariationResult() string {
	if r.VariationResult == nil {
		return ""
	}
	return *r.VariationResult
}

func (r *Rule) GetName() string {
	if r.Name == nil {
		return ""
	}
	return *r.Name
}

func (r *Rule) GetPercentages() map[string]float64 {
	if r.Percentages == nil {
		return map[string]float64{}
	}
	return *r.Percentages
}

func (r *Rule) IsDisable() bool {
	if r.Disable == nil {
		return false
	}
	return *r.Disable
}

func (r *Rule) GetProgressiveRollout() ProgressiveRollout {
	if r.ProgressiveRollout == nil {
		return ProgressiveRollout{
			Initial: &ProgressiveRolloutStep{},
			End:     &ProgressiveRolloutStep{},
		}
	}
	return *r.ProgressiveRollout
}

// MergeSetOfRules is taking a collection of rules and merge it with the updates
// from a schedule steps.
// If you want to edit a rule this rule should have a name already to be able to
// target the updates to the right place.
func MergeSetOfRules(initialRules, updates []Rule) *[]Rule {
	collection := initialRules
	modified := make(map[string]Rule, 0)
	for _, update := range updates {
		ruleName := update.Name
		if ruleName != nil {
			modified[update.GetName()] = update
		}
	}

	mergedUpdates := make([]string, 0)
	for index, rule := range collection {
		if _, ok := modified[rule.GetName()]; ok {
			rule.MergeRules(modified[rule.GetName()])
			collection[index] = rule
			mergedUpdates = append(mergedUpdates, rule.GetName())
		}
	}

	for _, update := range updates {
		if !utils.Contains(mergedUpdates, update.GetName()) {
			collection = append(collection, update)
		}
	}

	return &collection
}
