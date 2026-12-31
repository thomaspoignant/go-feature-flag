package statsig

import (
	"encoding/json"
	"fmt"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// keepDocument keeps what the flag file loses of each part of the document. It also checks that it is written back.
func (im *importer) keepDocument(d *nativeSpecs) error {
	written, err := documentText(im.file)
	if err != nil {
		return err
	}
	original := fieldsOf(d.text)
	for _, name := range []string{"time", "id_list_contents", "hashed_sdk_key_used", fieldAutotunes} {
		if name != fieldAutotunes || len(d.CMABConfigs) > 0 {
			delete(original, name)
		}
	}
	for prefix, name := range specFields {
		if hasFlag(im.file, prefix) {
			im.exactName(original, name)
			delete(original, name)
		}
	}
	if len(d.CMABConfigs) > 0 {
		im.exactName(fieldsOf(d.text), fieldAutotunes)
	}
	keep(&im.file.Extra, original.text(), written)
	sealDocument(&im.file.Extra, written)
	doc := newDocument(im.file)
	for prefix, specs := range map[string][]nativeSpec{
		prefixGate: d.FeatureGates, prefixConfig: d.DynamicConfigs, prefixLayer: d.LayerConfigs,
	} {
		last := map[string]int{} // of the definitions with the same name
		for i := range specs {
			last[specs[i].Name] = i
		}
		for name, i := range last {
			key := prefix + name
			if err := doc.keepSpec(key, im.file.Flags[key], &specs[i]); err != nil {
				return fmt.Errorf("flag %q: %w", key, err)
			}
			im.verify(doc, key, specs[i].text)
		}
	}
	for name, c := range d.CMABConfigs {
		key := prefixAutotune + name
		f := im.file.Flags[key]
		if f == nil {
			continue // hidden by a config
		}
		written, err := autotuneText(name, f)
		if err != nil {
			return fmt.Errorf("flag %q: %w", key, err)
		}
		keep(&f.Extra, c.text, written)
		word, problem := doc.autotuneProblem(key, f)
		protect(&f.Extra, written, key, word, problem)
		im.verify(doc, key, c.text)
	}
	return nil
}

// exactName warns when a list of flags is under a name with other capital letters. It is written under the usual one.
func (im *importer) exactName(document fields, name string) {
	if _, ok := document[name]; !ok {
		im.warnf("", "%q is written with other capital letters, and only the Go SDK reads that. It gets the usual ones: the "+
			"other SDKs will see these flags after the migration", name)
	}
}

// verify warns when a flag is not written back exactly as it was.
func (im *importer) verify(doc *document, key string, original json.RawMessage) {
	written, err := doc.flag(key, im.file.Flags[key])
	if err != nil || !same(sorted(original), sorted(written)) {
		im.warnf(key, "Statsig wrote it in a way that is not kept exactly: SDKs that see the difference can change")
	}
}

func (d *document) keepSpec(key string, f *flagfile.Flag, s *nativeSpec) error {
	wrongType := !isGate(key) && typeIsWrong(fieldsOf(s.text))
	for i := range f.Targeting {
		if err := d.keepRule(key, wrongType, f, &f.Targeting[i], &s.Rules[i]); err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	ours, err := d.specText(key, f, wrongType)
	if err != nil {
		return err
	}
	if len(f.Targeting) > 0 {
		keep(&f.Extra, without(s.text, "rules"), without(ours, "rules"))
	} else {
		keep(&f.Extra, s.text, ours)
	}
	protect(&f.Extra, ours, key, "", specProblem(f))
	if f.Extra[extraSeal] == nil && hasSealedPart(f) {
		set(&f.Extra, extraSeal, sealOf(f.Extra, ours, key, "")) // tells if the flag was edited, see Disagreements
	}
	return nil
}

func (d *document) keepRule(key string, wrongType bool, f *flagfile.Flag, r *flagfile.Rule, n *nativeRule) error {
	shape, err := d.keepConditions(key, r, fieldsOf(n.text)[fieldConditions], n.Conditions)
	if err != nil {
		return err
	}
	conditions, err := d.conditions(key, r.If)
	if err != nil {
		return err
	}
	ours, err := ruleText(key, f, r, conditions)
	if err != nil {
		return err
	}
	keep(&r.Extra, without(n.text, fieldConditions), without(ours, fieldConditions))
	if fieldsOf(n.text) != nil && shape != nil {
		original, _ := r.Extra[extraOriginal].(map[string]any)
		if original == nil {
			original = map[string]any{}
			set(&r.Extra, extraOriginal, original)
		}
		original[fieldConditions] = shape
	}
	word, problem := d.ruleProblem(key, r)
	protect(&r.Extra, ours, whereRule(key, wrongType), word, problem)
	return nil
}

// keepConditions returns what merge needs to write the list of the conditions, nil when it needs nothing.
func (d *document) keepConditions(key string, r *flagfile.Rule, text json.RawMessage, list []nativeCondition,
) (any, error) {
	if len(list) == 0 {
		return textToKeep(text), nil
	}
	all := conditionsOf(r.If)
	if len(all) == 0 && len(list) == 1 && same(list[0].text, publicCondition()) {
		return nil, nil //nolint:nilnil // documented
	}
	left := all
	shape, always := make([]any, 0, len(list)), false
	for i := range list {
		if (&importer{}).condition(&list[i]) == nil {
			shape, always = append(shape, textToKeep(list[i].text)), true
			continue
		}
		shape = append(shape, "")
		ours, err := conditionText(left[0])
		if err != nil {
			return nil, err
		}
		keep(&left[0].Extra, list[i].text, ours)
		word, problem := d.conditionProblem(key, left[0], all)
		protect(&left[0].Extra, ours, key, word, problem)
		left = left[1:]
	}
	if !always {
		return nil, nil //nolint:nilnil // documented
	}
	return shape, nil
}

// sorted writes the fields of a flag, of its rules and of their conditions in the same order. The order of the keys of
// the values does not change.
func sorted(flag json.RawMessage) json.RawMessage {
	return sortedLists(flag, "rules", func(rule json.RawMessage) json.RawMessage {
		return sortedLists(rule, fieldConditions, func(condition json.RawMessage) json.RawMessage {
			if f := fieldsOf(condition); f != nil {
				return f.text()
			}
			return condition
		})
	})
}

func sortedLists(text json.RawMessage, name string, inside func(json.RawMessage) json.RawMessage) json.RawMessage {
	f := fieldsOf(text)
	if f == nil {
		return text
	}
	var list []json.RawMessage
	if json.Unmarshal(f[name], &list) == nil && list != nil {
		for i := range list {
			list[i] = inside(list[i])
		}
		f[name], _ = json.Marshal(list)
	}
	return f.text()
}
