package launchdarkly

import "maps"

const targetingKey = "targetingKey"

// FromOpenFeature converts an OpenFeature context the way the LaunchDarkly providers of OpenFeature do: the targeting
// key is the key of the context, it wins over a "key" attribute, and the kind is "user" unless "kind" says otherwise.
func (Vendor) FromOpenFeature(ctx map[string]any) map[string]any {
	kind, _ := ctx["kind"].(string)
	if kind != multiKind {
		out := fromOpenFeature(ctx)
		if kind == "" {
			kind = userKind
		}
		out["kind"] = kind
		return out
	}
	out := map[string]any{"kind": multiKind}
	for k, v := range ctx {
		// The providers ignore what is not a kind.
		if attrs, ok := v.(map[string]any); ok && k != "kind" && k != targetingKey {
			out[k] = fromOpenFeature(attrs)
		}
	}
	return out
}

func fromOpenFeature(attrs map[string]any) map[string]any {
	out := maps.Clone(attrs)
	if out == nil {
		out = map[string]any{}
	}
	if key, ok := out[targetingKey].(string); ok {
		out["key"] = key
	}
	delete(out, targetingKey)
	delete(out, "privateAttributes")
	return out
}
