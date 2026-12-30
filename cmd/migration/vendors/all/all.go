// Package all registers every supported vendor.
package all

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

func init() { //nolint:gochecknoinits // the registry is filled by importing this package
	vendors.Register(launchdarkly.Vendor{})
}
