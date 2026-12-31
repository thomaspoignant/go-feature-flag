package statsig

import (
	"maps"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var _ engine.Resolver = dialect{}

// Resolve implements engine.Resolver. There are two ways to be off:
//   - "disable: true" is off in every SDK. The flag only serves offVariation: its rules, and everything that Statsig
//     wrote in another way, are left out of the documents.
//   - extraDisabled is a flag that Statsig disabled: off for this service and for the SDKs that say so. In the result,
//     these flags are disabled too, and they are the only ones that still have extraDisabled.
func (dialect) Resolve(file *flagfile.File) (*flagfile.File, error) {
	resolved, err := file.ResolveOff(switchOff)
	if err != nil {
		return nil, err
	}
	out := *resolved
	out.Flags = maps.Clone(resolved.Flags)
	for key, f := range resolved.Flags {
		if f != nil && !f.Disable && f.Extra[extraDisabled] == true {
			disabled := *f
			disabled.Disable = true
			out.Flags[key] = &disabled
		}
	}
	return &out, nil
}

func switchOff(f *flagfile.Flag) error {
	if err := f.SetOff(); err != nil {
		return err
	}
	f.Extra, f.Targeting = maps.Clone(f.Extra), nil
	for _, name := range []string{extraDisabled, extraOriginal, extraSeal, extraNewLayers} {
		delete(f.Extra, name)
	}
	if versionProblem(f) != nil {
		delete(f.Extra, extraVersion)
	}
	off := f.OffVariation
	if f.Variations[*off] == true {
		return alwaysOn(f)
	}
	if d := f.DefaultRule; d == nil || d.Split == nil || d.Split.Method != methodAutotune || recordsProblem(f) != nil {
		f.DefaultRule = &flagfile.Rule{Variation: off}
	}
	return nil
}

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

// switchedOff tells if a flag of a resolved file was disabled in the file, and not in Statsig.
func switchedOff(f *flagfile.Flag) bool {
	if f.Disable {
		return f.Extra[extraDisabled] != true
	}
	return len(f.Targeting) == 1 && f.Targeting[0].Name == ruleOff && text(f.Targeting[0].Extra, "id") == ruleOff &&
		f.Targeting[0].If == nil // see alwaysOn
}
