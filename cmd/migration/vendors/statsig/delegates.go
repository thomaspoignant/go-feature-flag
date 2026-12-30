package statsig

import "github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"

var _ engine.Delegator = dialect{}

// Delegates implements engine.Delegator: a rule of a layer or of an experiment can serve another config.
func (dialect) Delegates() {}
