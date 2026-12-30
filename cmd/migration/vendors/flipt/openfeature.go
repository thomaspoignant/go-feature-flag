package flipt

import (
	"encoding/json"
	"fmt"
)

const targetingKey = "targetingKey"

// FromOpenFeature converts an OpenFeature context: the targeting key is the entity id, and the other attributes are the
// context. Flipt only knows texts, so the other types are written like in JSON.
func (Vendor) FromOpenFeature(ctx map[string]any) map[string]any {
	id, _ := ctx[targetingKey].(string)
	attributes := map[string]string{}
	for k, v := range ctx {
		switch t := v.(type) {
		case nil:
		case string:
			if k != targetingKey {
				attributes[k] = t
			}
		default:
			if data, err := json.Marshal(t); err == nil {
				attributes[k] = string(data)
			} else {
				attributes[k] = fmt.Sprint(t)
			}
		}
	}
	return map[string]any{contextEntity: id, contextContext: attributes}
}
