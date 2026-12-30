package flagsmith

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// shape lists what every official SDK can rely on in an object of the document. Flagsmith always writes those fields.
type shape struct {
	name string
	// filled fields have a value, present ones can be null.
	filled, present []string
	// objects and lists are the fields having other objects.
	objects, lists map[string]*shape
	// optional objects and lists can be missing.
	optional []string
	// id can be missing when there is a uuid.
	id, uuid string
}

func isUUID(s string) bool {
	digits := strings.ReplaceAll(s, "-", "")
	return len(digits) == 32 && isHex(digits)
}

func documentShape() *shape {
	feature := &shape{name: "feature", filled: []string{"id", "name"}}
	value := &shape{name: "multivariate option", present: []string{"value"}}
	option := &shape{
		name: "multivariate value", id: "id", uuid: "mv_fs_value_uuid", filled: []string{"percentage_allocation"},
		objects: map[string]*shape{"multivariate_feature_option": value},
	}
	state := &shape{
		name: "feature state", id: "django_id", uuid: "featurestate_uuid", filled: []string{"enabled"},
		present:  []string{"feature_state_value"},
		optional: []string{"multivariate_feature_state_values", "feature_segment"},
		objects: map[string]*shape{
			"feature": feature, "feature_segment": {name: "segment override", filled: []string{"priority"}},
		},
		lists: map[string]*shape{"multivariate_feature_state_values": option},
	}
	condition := &shape{name: "condition", filled: []string{"operator"}, present: []string{"value", "property_"}}
	rule := &shape{name: "rule", filled: []string{"type"}, lists: map[string]*shape{"conditions": condition}}
	rule.lists["rules"] = rule
	segment := &shape{
		name: "segment", filled: []string{"id", "name"}, lists: map[string]*shape{"rules": rule, "feature_states": state},
	}
	override := *state
	override.uuid = "" // no split, so nothing to identify
	identity := &shape{
		name: "identity override", filled: []string{"identifier"}, lists: map[string]*shape{
			"identity_features": &override, "identity_traits": {name: "trait", filled: []string{"trait_key"}},
		}, optional: []string{"identity_traits"},
	}
	return &shape{
		name: "environment", filled: []string{"name", "updated_at"}, optional: []string{"identity_overrides"},
		objects: map[string]*shape{"project": {
			name: "project", filled: []string{"organisation"}, lists: map[string]*shape{"segments": segment},
		}},
		lists: map[string]*shape{"feature_states": state, "identity_overrides": identity},
	}
}

// malformed lists the fields missing in the document. The SDKs do not agree on what to do then: some refuse the
// whole document, others go on with something else. Ours is always complete.
func malformed(raw []byte) []string {
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return nil // already refused
	}
	missing := map[string]int{}
	documentShape().check(root, missing)
	out := make([]string, 0, len(missing))
	for _, what := range slices.Sorted(maps.Keys(missing)) {
		out = append(out, fmt.Sprintf("malformed document: %s (%d times). Official SDKs refuse such a document or do not "+
			"agree on its answers; here the field is read as empty", what, missing[what]))
	}
	return out
}

func (s *shape) check(object map[string]any, missing map[string]int) {
	add := func(field string) { missing[fmt.Sprintf("%s without %q", s.name, field)]++ }
	if s.uuid != "" && (object[s.id] == nil || object[s.id] == 0.0) {
		if id, _ := object[s.uuid].(string); !isUUID(id) {
			add(s.uuid)
		}
	}
	for _, field := range s.filled {
		if object[field] == nil {
			add(field)
		}
	}
	for _, field := range s.present {
		if _, ok := object[field]; !ok {
			add(field)
		}
	}
	for field, child := range s.objects {
		if o, ok := object[field].(map[string]any); ok {
			child.check(o, missing)
		} else if object[field] != nil || !slices.Contains(s.optional, field) {
			add(field)
		}
	}
	for field, child := range s.lists {
		list, ok := object[field].([]any)
		if !ok && !slices.Contains(s.optional, field) {
			add(field)
		}
		for _, item := range list {
			if o, ok := item.(map[string]any); ok {
				child.check(o, missing)
			} else {
				missing[fmt.Sprintf("%s that is not an object", child.name)]++
			}
		}
	}
}
