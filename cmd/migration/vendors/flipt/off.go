package flipt

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var _ engine.Resolver = dialect{}

// Resolve implements engine.Resolver. Flipt goes on with the rollouts of a disabled boolean flag: they are left out.
func (dialect) Resolve(file *flagfile.File) (*flagfile.File, error) {
	if _, err := behaviourOf(file.Source.Version); err != nil {
		return nil, err
	}
	return file.ResolveOff(func(f *flagfile.Flag) error {
		if err := f.SetOff(); err != nil {
			return err
		}
		if isBoolean(f) {
			f.Targeting, f.DefaultRule = nil, &flagfile.Rule{Variation: f.OffVariation}
		}
		return nil
	})
}
