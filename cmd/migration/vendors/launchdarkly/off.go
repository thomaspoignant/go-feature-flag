package launchdarkly

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var _ engine.Resolver = (*dialect)(nil)

// Resolve implements engine.Resolver: it says what the disabled flags serve.
func (d *dialect) Resolve(file *flagfile.File) (*flagfile.File, error) {
	d.flagKeys, d.segmentKeys = sharedFlagKeys(file), sharedSegmentKeys(file)
	return file.ResolveOff((*flagfile.Flag).SetOff)
}
