package configcat

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var _ engine.Resolver = dialect{}

// Resolve implements engine.Resolver. ConfigCat has no switch: a disabled flag is sent as a flag that serves the same
// value to everybody.
func (dialect) Resolve(file *flagfile.File) (*flagfile.File, error) {
	if err := check(file); err != nil {
		return nil, err
	}
	return file.ResolveOff(func(f *flagfile.Flag) error {
		if err := f.SetOff(); err != nil {
			return err
		}
		if f.OffVariation == nil { // the document never has a disabled flag, so nothing says that it was imported so
			return flagfile.ErrNoOff
		}
		return nil
	})
}
