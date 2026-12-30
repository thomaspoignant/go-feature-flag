// Package all registers every supported vendor.
package all

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

func init() { //nolint:gochecknoinits // the registry is filled by importing this package
	vendors.Register(launchdarkly.Vendor{})
	vendors.Register(unleash.Vendor{})
}
