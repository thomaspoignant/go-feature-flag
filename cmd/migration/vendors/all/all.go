// Package all registers every supported vendor.
package all

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/configcat"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flipt"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/growthbook"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

func init() { //nolint:gochecknoinits // the registry is filled by importing this package
	vendors.Register(configcat.Vendor{})
	vendors.Register(flagsmith.Vendor{})
	vendors.Register(flipt.Vendor{})
	vendors.Register(growthbook.Vendor{})
	vendors.Register(launchdarkly.Vendor{})
	vendors.Register(statsig.Vendor{})
	vendors.Register(unleash.Vendor{})
}
