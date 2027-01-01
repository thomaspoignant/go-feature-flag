//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package statsig

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"

	sdk "github.com/statsig-io/go-sdk"
)

// The Go SDK gathers the gates that it reads, for the exposure events, also when these events are disabled. It cleans
// the whole list after each rule: a gate with 400 rules that each need another gate takes 400 times 400 steps.
//
// It does not gather the gates that it calls segments, whose name starts with "segment:", and everything else is the
// same for them. So a document with many required gates is loaded twice: as it is, and with each required gate under
// such a name too. Most of the users are evaluated with the second one. Some are always evaluated with the first one: a
// difference between both would be seen.

const (
	segmentPrefix = "segment:"
	// manyGates is how many gates an answer can need before the second document is used.
	manyGates = 50
	// asItIs is the part of the users evaluated with the document as it is: one in asItIs.
	asItIs = 500
)

// clientFor gives the client that answers for a user.
func (e *evaluator) clientFor(user map[string]any) *sdk.Client {
	if e.quick == nil {
		return e.client
	}
	h := fnv.New32a()
	_, _ = fmt.Fprint(h, user["userID"], user["customIDs"])
	if h.Sum32()%asItIs == 0 {
		return e.client
	}
	return e.quick
}

// newQuick returns nil when the document has no flag that needs many gates.
func newQuick(raw []byte) (*sdk.Client, error) {
	if mostGates(raw) <= manyGates {
		return nil, nil
	}
	document, err := withSegments(raw)
	if err != nil {
		return nil, err
	}
	return NewClient(document)
}

// mostGates counts the gates that the SDK reads for an answer, at most. It reads the same one again each time that it
// is needed.
func mostGates(raw []byte) (most float64) {
	var d struct {
		Gates   []nativeSpec `json:"feature_gates"`
		Configs []nativeSpec `json:"dynamic_configs"`
		Layers  []nativeSpec `json:"layer_configs"`
	}
	_ = json.Unmarshal(raw, &d) // the fields with a wrong type are left out
	specs := map[string]*nativeSpec{}
	for kind, list := range map[string][]nativeSpec{"gate:": d.Gates, "config:": d.Configs, "layer:": d.Layers} {
		for i := range list {
			specs[kind+list[i].Name] = &list[i]
		}
	}
	known := map[string]float64{}
	var count func(key string) float64
	count = func(key string) (n float64) {
		if n, ok := known[key]; ok || specs[key] == nil {
			return n
		}
		known[key] = 0 // the SDK stops at a cycle
		for _, r := range specs[key].Rules {
			for i := range r.Conditions {
				if gate, ok := requiredGate(r.Conditions[i].Type, r.Conditions[i].Target); ok {
					n += 1 + count("gate:"+gate)
				}
			}
			n += count("config:" + r.Delegate)
		}
		known[key] = n
		return n
	}
	for key := range specs {
		most = max(most, count(key))
	}
	return most
}

func requiredGate(kind string, target any) (string, bool) {
	name, ok := target.(string)
	return name, ok && (strings.EqualFold(kind, "pass_gate") || strings.EqualFold(kind, "fail_gate"))
}

// withSegments adds a copy of each gate with the name of a segment, and makes the conditions read the copies. The other
// fields keep their text, and a gate without a copy keeps its name.
func withSegments(raw []byte) ([]byte, error) {
	var d fields
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	var gates []fields
	exists := map[string]bool{} // the gates that have a copy
	if err := json.Unmarshal(d["feature_gates"], &gates); err != nil {
		return nil, err
	}
	copies := make([]fields, 0, len(gates))
	for _, gate := range gates {
		var name string
		if json.Unmarshal(gate["name"], &name) != nil || strings.HasPrefix(name, segmentPrefix) {
			continue
		}
		other := fields{}
		for k, v := range gate {
			other[k] = v
		}
		if err := other.set("name", segmentPrefix+name); err != nil {
			return nil, err
		}
		copies, exists[name] = append(copies, other), true
	}
	if err := d.set("feature_gates", slices.Concat(gates, copies)); err != nil {
		return nil, err
	}
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		if err := d.each(group, func(spec fields) error {
			return spec.each("rules", func(rule fields) error {
				return rule.each("conditions", func(condition fields) error { return readSegment(condition, exists) })
			})
		}); err != nil {
			return nil, err
		}
	}
	return json.Marshal(d)
}

func readSegment(condition fields, exists map[string]bool) error {
	var kind string
	var target any
	known := json.Unmarshal(condition["type"], &kind) == nil && json.Unmarshal(condition["targetValue"], &target) == nil
	if gate, ok := requiredGate(kind, target); known && ok && exists[gate] {
		return condition.set("targetValue", segmentPrefix+gate)
	}
	return nil
}

// fields is a JSON object whose values keep their text.
type fields map[string]json.RawMessage

func (f fields) set(name string, value any) error {
	text, err := json.Marshal(value)
	if err == nil {
		f[name] = text
	}
	return err
}

// each changes the objects of a list.
func (f fields) each(name string, change func(fields) error) error {
	if len(f[name]) == 0 {
		return nil
	}
	var list []fields
	if err := json.Unmarshal(f[name], &list); err != nil {
		return err
	}
	for _, one := range list {
		if err := change(one); err != nil {
			return err
		}
	}
	if list == nil {
		return nil
	}
	return f.set(name, list)
}
