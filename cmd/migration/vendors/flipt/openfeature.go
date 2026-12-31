package flipt

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// namespaceHeader is read by the OFREP routes of Flipt.
const namespaceHeader = "X-Flipt-Namespace"

// FindRequest gives the environment of an OFREP request. It accepts what the evaluation API accepts, and an API key.
func (Vendor) FindRequest(r *http.Request, envs vendors.Environments) vendors.Served {
	kinds := []vendors.KeyKind{vendors.ServerKey, vendors.ClientKey}
	r = r.Clone(r.Context())
	if key := r.Header.Get("X-Api-Key"); key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	q := &request{r: r, envs: envs}
	namespace := r.Header.Get(namespaceHeader)
	if namespace == "" && r.Header.Get(environmentHeader) == "" {
		for _, kind := range kinds { // a whole key names its environment
			if env := envs.Find(Name, kind, q.token()); env != nil {
				return env
			}
		}
	}
	namespace = cmp.Or(namespace, defaultNamespace)
	env, f := q.served(q.environment(), namespace, kinds...)
	if f != nil {
		return nil
	}
	if snap := env.Current(); snap != nil && snap.Engine.File != nil && namespaceOf(snap.Engine.File) != namespace {
		return nil
	}
	return env
}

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
