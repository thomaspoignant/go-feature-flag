//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package statsig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"

	sdk "github.com/statsig-io/go-sdk"
)

// The Go SDK gathers the gates that it reads, for the exposure events, also when these events are disabled. It cleans
// the whole list after each rule: a gate with 400 rules that each need another gate takes 400 times 400 steps.
//
// It does not gather the gates that it calls segments, whose name starts with "segment:", and everything else is the
// same for them. So a document with many required gates is loaded twice: as it is, and with a copy of each gate that
// has such a name, for the conditions. Most of the users are evaluated with the second one. Some are always evaluated
// with the first one: a difference between both would be seen.

const (
	// copyPrefix is the start of the names of the copies, with a number that makes it unique. See freePrefix.
	copyPrefix = "segment:copy-"
	// manyGates is how many gates an answer can need before the second document is used.
	manyGates = 50
	// asItIs is the part of the users evaluated with the document as it is: one in asItIs.
	asItIs = 500
)

// quickClient has the second document.
type quickClient struct {
	*sdk.Client
	prefix string // the start of the names of the copies
}

// clientFor gives the client that answers for a user.
func (e *evaluator) clientFor(flag string, user map[string]any) *sdk.Client {
	// A flag file can have a gate with the name of a copy, when the document has none: it is missing for the SDK.
	if e.quick == nil || strings.HasPrefix(flag, "gate:"+e.quick.prefix) {
		return e.client
	}
	h := fnv.New32a()
	_, _ = fmt.Fprint(h, user["userID"], user["customIDs"])
	if h.Sum32()%asItIs == 0 {
		return e.client
	}
	return e.quick.Client
}

// newQuick returns nil when the document has no flag that needs many gates.
func newQuick(raw []byte) (*quickClient, error) {
	if mostGates(raw) <= manyGates {
		return nil, nil
	}
	document, prefix, err := withSegments(raw)
	if err != nil {
		return nil, err
	}
	client, err := NewClient(document)
	if err != nil {
		return nil, err
	}
	return &quickClient{client, prefix}, nil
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
	for _, key := range slices.Sorted(maps.Keys(specs)) { // the order changes the count of a cycle
		most = max(most, count(key))
	}
	return most
}

func requiredGate(kind string, target any) (string, bool) {
	name, ok := target.(string)
	return name, ok && (strings.EqualFold(kind, "pass_gate") || strings.EqualFold(kind, "fail_gate"))
}

// withSegments adds a copy of each gate, with the name of a segment, and makes the conditions read the copies. The
// gates that are missing stay missing: the new name is not the one of a copy. The other fields keep their text.
func withSegments(raw []byte) (document []byte, prefix string, err error) {
	if prefix, err = freePrefix(raw); err != nil {
		return nil, "", err
	}
	var d fields
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, "", err
	}
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		if err := d.each(group, func(spec fields) error {
			return spec.each("rules", func(rule fields) error {
				return rule.each("conditions", func(condition fields) error { return condition.readCopy(prefix) })
			})
		}); err != nil {
			return nil, "", err
		}
	}
	var gates []fields
	if text, ok := d["feature_gates"]; ok {
		if err := json.Unmarshal(text, &gates); err != nil {
			return nil, "", err
		}
	}
	// The order stays the same: the SDK keeps the last gate of a name.
	copies := make([]fields, 0, len(gates))
	for _, gate := range gates {
		name := "" // also for the SDK, when it is missing
		if text, ok := gate["name"]; ok {
			if err := json.Unmarshal(text, &name); err != nil {
				return nil, "", err
			}
		}
		other := fields{}
		maps.Copy(other, gate)
		if err := other.set("name", prefix+name); err != nil {
			return nil, "", err
		}
		copies = append(copies, other)
	}
	if err := d.set("feature_gates", slices.Concat(gates, copies)); err != nil {
		return nil, "", err
	}
	document, err = json.Marshal(d)
	return document, prefix, err
}

// freePrefix gives a start of name that is nowhere in the document: no gate has it, and nothing can read it.
func freePrefix(raw []byte) (string, error) {
	var all any
	if err := json.Unmarshal(raw, &all); err != nil {
		return "", err
	}
	text, err := json.Marshal(all) // the same letters are always written in the same way
	if err != nil {
		return "", err
	}
	for i := 0; ; i++ {
		if prefix := fmt.Sprintf("%s%d:", copyPrefix, i); !bytes.Contains(text, []byte(prefix)) {
			return prefix, nil
		}
	}
}

// readCopy makes a condition on a gate read its copy.
func (f fields) readCopy(prefix string) error {
	var kind string
	var target any
	if f["type"] == nil || f["targetValue"] == nil {
		return nil
	}
	if err := errors.Join(json.Unmarshal(f["type"], &kind), json.Unmarshal(f["targetValue"], &target)); err != nil {
		return err
	}
	if gate, ok := requiredGate(kind, target); ok {
		return f.set("targetValue", prefix+gate)
	}
	return nil
}

// fields is a JSON object whose values keep their text.
type fields map[string]json.RawMessage

// readHere are the fields that this file reads.
//
//nolint:gochecknoglobals
var readHere = []string{
	"feature_gates", "dynamic_configs", "layer_configs", "rules", "conditions", "name", "type", "targetValue",
}

var errSameField = errors.New("a field is there twice")

// UnmarshalJSON finds the names as the SDK does, whatever their capital letters. When a field is there twice, the SDK
// takes the last one, or mixes both: such an object is refused, because its order would be lost.
func (f *fields) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	start, err := decoder.Token()
	if err != nil {
		return err
	}
	*f = nil
	if start == nil { // null
		return nil
	}
	if start != json.Delim('{') {
		return fmt.Errorf("not an object: %v", start)
	}
	*f = fields{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, _ := token.(string)
		same := func(other string) bool { return strings.EqualFold(key, other) }
		if i := slices.IndexFunc(readHere, same); i >= 0 {
			key = readHere[i]
		}
		for other := range *f {
			if same(other) {
				return errSameField
			}
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		(*f)[key] = value
	}
	return nil
}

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
