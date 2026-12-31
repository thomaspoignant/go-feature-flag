package flagsmith

import "github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"

// FromOpenFeature converts an OpenFeature context the way the provider of Flagsmith does: the targeting key is the
// identifier, and the other attributes are traits, given directly or in the attribute "traits", which wins.
func (Vendor) FromOpenFeature(ctx map[string]any) map[string]any {
	id, _ := ctx["targetingKey"].(string)
	if id == "" {
		return map[string]any{}
	}
	traits := map[string]any{}
	for k, v := range ctx {
		if k != "targetingKey" && k != contextTraits && k != "transient" {
			traits[k] = v
		}
	}
	nested, _ := ctx[contextTraits].(map[string]any)
	for k, v := range nested {
		traits[k] = v
	}
	return map[string]any{contextIdentifier: id, contextTraits: traits}
}

// ToOpenFeature gives the value of the feature, or whether it is enabled when it has no value. The provider of
// Flagsmith also gives the second one to an application that asks for a boolean, but OFREP does not tell what is asked.
func (Vendor) ToOpenFeature(a engine.Answer) (value any, variant string) {
	if a.Reason == engine.ReasonOff {
		return false, a.Variation // disabled in the file: its value must not reach the applications
	}
	answer, _ := a.Value.(map[string]any)
	if v := answer[fieldValue]; v != nil && v != "" {
		return v, a.Variation
	}
	enabled, _ := answer[fieldEnabled].(bool)
	return enabled, a.Variation
}
