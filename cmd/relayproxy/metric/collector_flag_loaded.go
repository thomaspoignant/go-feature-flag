package metric

import (
	"strconv"
	"strings"

	prom "github.com/prometheus/client_golang/prometheus"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
)

const flagLoadedEvaluationKey = "gofeatureflag-flag-loaded-metric"

// FlagsetSource gives access to the flagsets currently loaded by the relay proxy.
type FlagsetSource interface {
	AllFlagSets() (map[string]*ffclient.GoFeatureFlag, error)
}

type flagLoadedCollector struct {
	source FlagsetSource
	desc   *prom.Desc
}

func newFlagLoadedCollector(source FlagsetSource) *flagLoadedCollector {
	return &flagLoadedCollector{
		source: source,
		desc: prom.NewDesc(
			prom.BuildFQName("", GOFFSubSystem, "flag_loaded"),
			"Flags currently loaded in the relay proxy cache, one series per flag with value 1.",
			[]string{"flagset", flagNameLabel, "disabled"},
			nil,
		),
	}
}

func (c *flagLoadedCollector) Describe(ch chan<- *prom.Desc) {
	ch <- c.desc
}

func (c *flagLoadedCollector) Collect(ch chan<- prom.Metric) {
	flagsets, err := c.source.AllFlagSets()
	if err != nil {
		return
	}
	for flagsetName, flagset := range flagsets {
		if flagset == nil {
			continue
		}
		flags, err := flagset.GetAllFlagsForEvaluation()
		if err != nil {
			continue
		}
		for flagName, currentFlag := range flags {
			metric, err := prom.NewConstMetric(
				c.desc,
				prom.GaugeValue,
				1,
				flagsetName,
				flagName,
				strconv.FormatBool(isEffectivelyDisabled(flagName, currentFlag)),
			)
			if err != nil {
				continue
			}
			ch <- metric
		}
	}
}

// isEffectivelyDisabled reports whether the flag is off for every user.
// A parent whose variation depends on the user does not disable the flag, it can still be on for some of them.
func isEffectivelyDisabled(flagName string, currentFlag flag.FlagWithParents) bool {
	for _, dependency := range currentFlag.Flag.GetDependsOn() {
		parent, ok := currentFlag.Parents[dependency.Name]
		if !ok {
			return true
		}
		details := evaluateForMetric(dependency.Name, parent)
		if isDisabled(parent, details) {
			return true
		}
		// A static evaluation returns the same variation to every user.
		if details.Reason == flag.ReasonStatic && details.Variant != dependency.Variation {
			return true
		}
	}

	f := currentFlag.Flag
	if internal, ok := f.(*flag.InternalFlag); ok {
		// The parents are already checked, evaluate the flag without them.
		withoutParents := *internal
		withoutParents.DependsOn = nil
		f = &withoutParents
	}
	return isDisabled(f, evaluateForMetric(flagName, f))
}

func isDisabled(f flag.Flag, details flag.ResolutionDetails) bool {
	if details.Reason == flag.ReasonError {
		return f.IsDisable()
	}
	return details.Reason == flag.ReasonDisabled
}

// evaluateForMetric evaluates the flag so scheduled steps and experimentation windows are taken into account.
func evaluateForMetric(flagName string, f flag.Flag) flag.ResolutionDetails {
	ctx := ffcontext.NewEvaluationContext(flagLoadedEvaluationKey)
	if internal, ok := f.(*flag.InternalFlag); ok && internal.GetBucketingKey() != "" {
		addNestedAttribute(ctx, internal.GetBucketingKey(), flagLoadedEvaluationKey)
	}
	_, details := f.Value(flagName, ctx, flag.Context{})
	return details
}

// addNestedAttribute sets a dotted key such as "company.id" as nested maps, the shape GetNestedFieldValue reads.
func addNestedAttribute(ctx ffcontext.EvaluationContext, dottedKey string, value any) {
	parts := strings.Split(dottedKey, ".")
	current := ctx.GetCustom()
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[part] = next
		}
		current = next
	}
	current[parts[len(parts)-1]] = value
}

// RegisterFlagLoaded exposes gofeatureflag_flag_loaded, computed from the flag cache on every scrape.
func (m *Metrics) RegisterFlagLoaded(source FlagsetSource) error {
	if m.Registry == nil || source == nil {
		return nil
	}
	return m.Registry.Register(newFlagLoadedCollector(source))
}
