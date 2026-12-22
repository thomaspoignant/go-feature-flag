package flag

import (
	"maps"
	"slices"
	"time"
)

// ScheduledStep is one change of the flag.
type ScheduledStep struct {
	InternalFlag `yaml:",inline"`
	Date         *time.Time `yaml:"date,omitempty" json:"date,omitempty" toml:"date,omitempty"`
}

// cloneScheduledValue copies JSON objects and arrays without converting their numbers.
func cloneScheduledValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := maps.Clone(v)
		for k, item := range v {
			out[k] = cloneScheduledValue(item)
		}
		return out
	case []any:
		out := slices.Clone(v)
		for i, item := range v {
			out[i] = cloneScheduledValue(item)
		}
		return out
	default:
		return value
	}
}
