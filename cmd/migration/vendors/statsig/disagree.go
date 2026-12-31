package statsig

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

var _ vendors.Disagreer = Vendor{}

// Disagreements implements vendors.Disagreer. It lists what the official SDKs do not read alike in the flags that were
// edited after the import. Statsig wrote these parts, the edit is somewhere else in the flag: they are served as they
// were, and each SDK keeps its own answers. The import gave a warning, but the person who edits the flag can be another
// one.
func (Vendor) Disagreements(file *flagfile.File) []vendors.Warning {
	resolved, err := dialect{}.Resolve(file)
	if err != nil {
		return nil // Render gives this error
	}
	var out []vendors.Warning
	d := newDocument(resolved)
	for _, key := range slices.Sorted(maps.Keys(resolved.Flags)) {
		f := resolved.Flags[key]
		if prefixOf(key) == prefixAutotune || f == nil || f.Disable || !hasSealedPart(f) || !d.edited(key, f) {
			continue
		}
		for i := range f.Targeting {
			for _, problem := range d.kept(key, &f.Targeting[i]) {
				out = append(out, vendors.Warning{Flag: key, Message: fmt.Sprintf(
					"the SDKs still do not agree on rule %d, imported like this: %s", i+1, problem)})
			}
		}
	}
	return out
}

func (d *document) edited(key string, f *flagfile.Flag) bool {
	ours, err := d.specText(key, f, originalTypeIsWrong(key, f))
	if err != nil {
		return true
	}
	_, sealed := restore(ours, f.Extra, key, "")
	return !sealed
}

// kept lists the problems of the parts of a rule that are only accepted because Statsig wrote them.
func (d *document) kept(key string, r *flagfile.Rule) []string {
	var out []string
	if _, problem := d.ruleProblem(key, r); problem != nil {
		out = append(out, problem.Error())
	}
	list := conditionsOf(r.If)
	for i, c := range list {
		_, problem := d.conditionProblem(key, c, list)
		var rewrite *rewriteError
		if problem == nil || c.Extra[extraSeal] == nil || errors.As(problem, &rewrite) && rewrite.why == "" {
			continue
		}
		out = append(out, fmt.Sprintf("condition %d: %s", i+1, problem))
	}
	return out
}

// hasSealedPart tells if a rule of a flag, or a condition, has something that only Statsig can write.
func hasSealedPart(f *flagfile.Flag) bool {
	return slices.ContainsFunc(f.Targeting, func(r flagfile.Rule) bool {
		return r.Extra[extraSeal] != nil || slices.ContainsFunc(conditionsOf(r.If), func(c *flagfile.Condition) bool {
			return c.Extra[extraSeal] != nil
		})
	})
}
