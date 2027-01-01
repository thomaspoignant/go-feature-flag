package unleash

import (
	"encoding/json"
	"maps"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
)

// targetingKey is the identifier of the user in OpenFeature.
const targetingKey = "targetingKey"

// FromOpenFeature converts an OpenFeature context: the targeting key is the userId, unless there is a userId too.
func (Vendor) FromOpenFeature(ctx map[string]any) map[string]any {
	out := maps.Clone(ctx)
	if out == nil {
		out = map[string]any{}
	}
	if key, ok := out[targetingKey]; ok && out[fieldUserID] == nil {
		out[fieldUserID] = key
	}
	delete(out, targetingKey)
	return out
}

// ToOpenFeature gives the payload of the variant, as a number when it is one, or whether the flag is on when there is
// no variant with a payload.
func (Vendor) ToOpenFeature(a engine.Answer) (value any, variant string) {
	on, v := answerOf(a)
	if v == nil || v.Payload == nil {
		return on, a.Variation
	}
	if n := json.Number(v.Payload.Value); v.Payload.Type == "number" && json.Valid([]byte(n)) {
		return n, a.Variation
	}
	return v.Payload.Value, a.Variation
}

// NothingServed is what isEnabled gives when no strategy matches, also in a file without defaultRule or offVariation.
func (Vendor) NothingServed() (value any, variant string) { return false, variationDisabled }
