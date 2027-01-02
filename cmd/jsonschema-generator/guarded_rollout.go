package main

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/invopop/jsonschema"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
)

// guardedFields describes the fields of a guarded rollout, by the name of their definition.
// nolint: lll
var guardedFields = map[string]map[string]string{
	"GuardedRollout": {
		"from":              "Name of the variation served today. Default: the variation of the rule.",
		"to":                "Name of the variation to release.",
		"steps":             "Percentages of the audience, in increasing order. The last one is 100. Default: [1, 5, 25, 50, 100].",
		"stepDuration":      "Shortest time spent on each step, like 5m. Default: 5m.",
		"maxStepDuration":   "Longest time a step waits for minSamples or for a doubt to disappear. Default: 4 times stepDuration.",
		"minSamples":        "Number of outcomes of the new variation needed to leave a step. Default: 100.",
		"baseline":          "How long the telemetry is watched before anybody gets the new variation. Default: stepDuration, at most 30s.",
		"settle":            "Time a new percentage needs to reach every evaluation. Default: 5s.",
		"holdback":          "Percentage kept on the old variation while the last step is observed. Default: 5.",
		"falseRollback":     "Accepted probability to roll back a harmless release. Default: 0.0005.",
		"blindAfter":        "How long the telemetry can be silent before the percentage is held. Default: 30s.",
		"rollbackWhenBlind": "Roll back when the telemetry has been silent for that long. Default: never.",
		"metrics":           "Outcomes compared between the two variations.",
		"exposures":         "PromQL selector of a counter of the evaluations of this flag, with the label variation.",
		"state":             "Written by the relay proxy. Remove it to start the release again.",
	},
	"GuardedMetric": {
		"name":      "Unique name of the metric, used to explain the decisions.",
		"type":      "What is compared: the share of errors, the latency or the share of conversions.",
		"total":     "PromQL selector of the counter of all the outcomes, for errors and conversion.",
		"bad":       "PromQL selector of the counter of the failed outcomes, for errors.",
		"converted": "PromQL selector of the counter of the conversions, for conversion.",
		"histogram": "PromQL selector of the _bucket series of a histogram, for latency.",
		"label":     "Label holding the name of the variation. Default: variation.",
		"traces":    "Read the metric from the OpenTelemetry traces received by the relay proxy instead of Prometheus.",
		"tolerance": "Relative degradation accepted, 0.5 accepts 50% more. Default: 0.5 for errors, 0.2 for latency, 0.15 for conversion.",
		"minChange": "Smallest absolute change of the rate worth a rollback. Default: 0.005 for errors, 0.02 for latency. Ignored for conversion.",
		"delay": "Time in which at least 9 conversions out of 10 are reported, ignored after each step. " +
			"Only for conversion. Leave it out if you do not know it: 30s is then ignored after each step.",
	},
	"GuardedTraces": {
		"service":   "Only consider the spans of this service.",
		"span":      "Name of the span that is an outcome. Default: the root span of the trace.",
		"converted": "Name of the span, or of the span event, that is a conversion.",
	},
	"GuardedState": {
		"status":     "Where the release is.",
		"step":       "Index of the current step.",
		"percentage": "Percentage of the audience served with the new variation.",
		"started":    "When the first user got the new variation.",
		"since":      "When the percentage was applied.",
		"reason":     "Why the last change was made.",
		"resume":     "Percentage to serve again after a probe. Only set while probing.",
	},
}

// addGuardedRollout adds the guardedRollout field to the rules. It is not in the model of the flags, because the
// evaluation ignores it: only the relay proxy reads it.
func addGuardedRollout(schema *jsonschema.Schema) error {
	reflector := jsonschema.Reflector{Namer: guardedName, Mapper: duration}
	for name, def := range reflector.Reflect(plan.GuardedRollout{}).Definitions {
		descriptions := guardedFields[name]
		for p := def.Properties.Oldest(); p != nil; p = p.Next() {
			if descriptions[p.Key] == "" {
				return fmt.Errorf("the field %s of %s has no description", p.Key, name)
			}
			p.Value.Title, p.Value.Description = p.Key, descriptions[p.Key]
		}
		schema.Definitions[name] = def
	}
	schema.Definitions["GuardedRollout"].Required = []string{"to", "metrics"}
	schema.Definitions["GuardedState"].Required = []string{"status"}
	enum(schema, "GuardedMetric", "type", engine.KindErrors, engine.KindLatency, engine.KindConversion)
	enum(schema, "GuardedState", "status", engine.StatusWatching, engine.StatusRamping, engine.StatusProbing,
		engine.StatusRolledBack, engine.StatusCompleted)

	rule := schema.Definitions["Rule"]
	if rule == nil {
		return fmt.Errorf("the schema has no definition of Rule")
	}
	rule.Properties.Set("guardedRollout", &jsonschema.Schema{
		Ref:   "#/$defs/GuardedRollout",
		Title: "guardedRollout",
		Description: "Release a variation step by step, and roll back when the telemetry shows that it does harm. " +
			"It is executed by the relay proxy.",
	})
	return nil
}

func enum[T any](schema *jsonschema.Schema, definition, field string, values ...T) {
	property, _ := schema.Definitions[definition].Properties.Get(field)
	for _, v := range values {
		property.Enum = append(property.Enum, v)
	}
}

// guardedName avoids definitions with a name as vague as State.
func guardedName(t reflect.Type) string {
	if t.Name() == "" {
		return "" // a list or a pointer
	}
	return "Guarded" + strings.TrimPrefix(t.Name(), "Guarded")
}

// duration describes the durations like they are written, "5m" or "1h30m".
func duration(t reflect.Type) *jsonschema.Schema {
	if t != reflect.TypeFor[plan.Duration]() {
		return nil
	}
	return &jsonschema.Schema{Type: "string", Pattern: `^([0-9]+(\.[0-9]+)?(ms|s|m|h))+$`}
}
