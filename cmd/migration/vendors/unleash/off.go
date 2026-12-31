package unleash

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var _ engine.Resolver = dialect{}

// Resolve implements engine.Resolver. Every flag of Unleash can be off: without offVariation, a disabled one serves
// "disabled". When offVariation is another variation, the SDKs receive an enabled flag that gives it to everybody.
func (dialect) Resolve(file *flagfile.File) (*flagfile.File, error) {
	return file.ResolveOff(func(f *flagfile.Flag) error {
		if _, ok := f.Variations[variationDisabled]; !ok {
			f.AddVariation(variationDisabled, map[string]any{keyEnabled: false})
		}
		if f.OffVariation == nil {
			f.OffVariation = flagfile.Ptr(variationDisabled)
		}
		if *f.OffVariation != variationDisabled {
			f.Targeting, f.Requires, f.DefaultRule = nil, nil, &flagfile.Rule{Variation: f.OffVariation}
		}
		return nil
	})
}
