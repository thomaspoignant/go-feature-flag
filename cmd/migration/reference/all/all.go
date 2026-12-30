// Package all registers the evaluator of every supported vendor.
package all

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
)

func init() { //nolint:gochecknoinits // the registry is filled by importing this package
	prove.Register(launchdarkly.Reference{})
	prove.Register(unleash.Reference{})
}
