// Package all registers the evaluator of every supported vendor.
package all

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/configcat"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flipt"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/growthbook"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
)

func init() { //nolint:gochecknoinits // the registry is filled by importing this package
	prove.Register(configcat.Reference{})
	prove.Register(flagsmith.Reference{})
	prove.Register(flipt.Reference{})
	prove.Register(growthbook.Reference{})
	prove.Register(launchdarkly.Reference{})
	prove.Register(statsig.Reference{})
	prove.Register(unleash.Reference{})
}
