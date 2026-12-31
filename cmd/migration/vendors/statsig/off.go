package statsig

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var _ engine.Resolver = dialect{}

// Resolve implements engine.Resolver. A disabled flag only serves offVariation, so its default rule follows.
func (dialect) Resolve(file *flagfile.File) (*flagfile.File, error) {
	return file.ResolveOff(func(f *flagfile.Flag) error {
		if err := f.SetOff(); err != nil {
			return err
		}
		off := f.OffVariation
		if f.Variations[*off] == true {
			return alwaysOn(f)
		}
		if f.DefaultRule != nil && f.DefaultRule.Split != nil { // an autotune
			if len(f.Targeting) > 0 && !isVariation(f.Targeting[0].Variation, *off) {
				f.Targeting = nil
			}
			return nil
		}
		if f.DefaultRule != nil && !isVariation(f.DefaultRule.Variation, *off) {
			f.DefaultRule = &flagfile.Rule{Variation: off}
		}
		return nil
	})
}

func isVariation(name *string, want string) bool { return name != nil && *name == want }

// alwaysOn makes a gate whose offVariation is true. Statsig always answers false for a disabled gate, so the document
// has an enabled one, with a rule for everybody.
func alwaysOn(f *flagfile.Flag) error {
	on := *f.OffVariation
	f.OffVariation, f.Disable = nil, false
	if err := f.SetOff(); err != nil {
		return err
	}
	f.DefaultRule = &flagfile.Rule{Variation: f.OffVariation}
	f.Targeting = []flagfile.Rule{{
		Name: ruleOff, OnMiss: flagfile.OnMissOff, Extra: map[string]any{"id": ruleOff},
		Split: &flagfile.Split{
			Method: methodPercentage, Attribute: fieldUserID, Salt: ruleOff,
			Buckets: []flagfile.Bucket{{Variation: on, Weight: 100}},
		},
	}}
	return nil
}

// ruleOff is what Statsig calls the rule of a disabled flag.
const ruleOff = "disabled"
