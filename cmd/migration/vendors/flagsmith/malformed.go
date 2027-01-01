package flagsmith

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

// shape lists what every official SDK can rely on in an object of the document. Flagsmith always writes those fields.
type shape struct {
	name string
	// filled fields have a value, present ones can be null.
	filled, present []string
	// whole fields are whole numbers when they have a value, and text ones are texts.
	whole, text []string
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

// isWhole tells if a number is written as a whole one, that every language reads exactly.
func isWhole(v any) bool {
	n, _ := v.(json.Number)
	i, err := n.Int64()
	return err == nil && -maxWhole <= i && i <= maxWhole
}

const maxWhole = 1 << 53

func isExperiment(v any) bool {
	e, _ := v.(map[string]any)
	_, name := e["name"].(string)
	_, in := e[fieldInExperiment].(bool)
	return isWhole(e[fieldID]) && name && in
}

// isDate accepts the dates of Flagsmith, with or without a zone.
func isDate(v any) bool {
	s, _ := v.(string)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", time.DateOnly} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

// halfCharacter tells if a text has an escaped half of a UTF-16 pair. Go cannot keep it.
func halfCharacter(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++ // what follows is escaped
		half := func(at int, low bool) bool {
			if at+6 > len(raw) || raw[at] != '\\' || raw[at+1] != 'u' {
				return false
			}
			r, ok := hexadecimal(string(raw[at+2:at+6]), 4)
			return ok && utf16.IsSurrogate(r) && low == (r >= 0xdc00)
		}
		switch {
		case half(i-1, false) && half(i+5, true):
			i += 10
		case half(i-1, false), half(i-1, true):
			return true
		}
	}
	return false
}

//nolint:goconst // the fields of the document, as Flagsmith writes them; the constants name other things
func documentShape() *shape {
	feature := &shape{name: "feature", filled: []string{"id", "name"}, whole: []string{"id"}}
	value := &shape{name: "multivariate option", present: []string{"value"}}
	option := &shape{
		name: "multivariate value", id: "id", uuid: "mv_fs_value_uuid", filled: []string{"percentage_allocation"},
		objects: map[string]*shape{"multivariate_feature_option": value},
	}
	state := &shape{
		name: "feature state", whole: []string{"django_id"}, id: "django_id",
		uuid: "featurestate_uuid", filled: []string{"enabled"},
		present:  []string{"feature_state_value"},
		optional: []string{"multivariate_feature_state_values", "feature_segment"},
		objects: map[string]*shape{
			"feature": feature, "feature_segment": {
				name: "segment override", filled: []string{"priority"}, whole: []string{"priority"},
			},
		},
		lists: map[string]*shape{"multivariate_feature_state_values": option},
	}
	condition := &shape{
		name: "condition", filled: []string{"operator"}, present: []string{"value", "property_"}, text: []string{"value"},
	}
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
		name: "environment", filled: []string{"updated_at"}, optional: []string{"identity_overrides"},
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
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // the Go SDK refuses 5.0 where a whole number is needed
	if dec.Decode(&root) != nil {
		return nil // already refused
	}
	missing := map[string]int{}
	if halfCharacter(raw) {
		missing["half of a character, like \\ud83d alone, that is replaced"]++
	}
	documentShape().check(root, missing)
	out := make([]string, 0, len(missing))
	for _, what := range slices.Sorted(maps.Keys(missing)) {
		out = append(out, fmt.Sprintf("malformed document: %s (%d times). Official SDKs refuse such a document or do not "+
			"agree on its answers; here the field is read as empty", what, missing[what]))
	}
	if root[fieldName] == nil {
		out = append(out, "malformed document: the environment has no name. Here the conditions on $.environment.name read "+
			"an empty text, like in the Go SDK; the Python and Node SDKs refuse the original document, or see no name at all")
	}
	if n := len(wholeWeight.FindAll(raw, -1)); n > 0 {
		out = append(out, fmt.Sprintf("malformed document: percentage_allocation is written without decimals (%d times), "+
			"here with them, like Flagsmith does: only the text of the reason given by some SDKs changes", n))
	}
	return out
}

// wholeWeight finds the percentages like 30, that Flagsmith writes 30.0.
var wholeWeight = regexp.MustCompile(`"percentage_allocation"\s*:\s*\d+\s*[,}]`) //nolint:gochecknoglobals

//nolint:gocognit,gocyclo // one loop per kind of field
func (s *shape) check(object map[string]any, missing map[string]int) {
	add := func(field string) { missing[fmt.Sprintf("%s without %q", s.name, field)]++ }
	if s.uuid != "" && (object[s.id] == nil || object[s.id] == json.Number("0")) {
		if id, _ := object[s.uuid].(string); !isUUID(id) {
			add(s.uuid)
		}
	}
	if e, ok := object[fieldMetadata].(map[string]any); ok && e[extraExperiment] != nil {
		if !isExperiment(e[extraExperiment]) {
			missing["experiment without a valid id, name or in_experiment"]++
		}
	}
	at, dated := object["created_date"]
	updated, stated := object["updated_at"].(string)
	_, err := time.Parse(time.RFC3339, updated)
	if dated && !isDate(at) || stated && err != nil {
		missing["date that is not valid"]++
	}
	for _, field := range s.whole {
		if object[field] != nil && !isWhole(object[field]) {
			missing[fmt.Sprintf("%s with a %q that is not a whole number, or too large", s.name, field)]++
		}
	}
	for _, field := range s.text {
		if _, ok := object[field].(string); !ok && object[field] != nil {
			missing[fmt.Sprintf("%s with a %q that is not a text", s.name, field)]++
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
