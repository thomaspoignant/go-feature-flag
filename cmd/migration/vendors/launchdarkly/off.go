package launchdarkly

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var _ engine.Resolver = dialect{}

// Resolve implements engine.Resolver: it says what the disabled flags serve.
func (dialect) Resolve(file *flagfile.File) (*flagfile.File, error) {
	return file.ResolveOff((*flagfile.Flag).SetOff)
}
