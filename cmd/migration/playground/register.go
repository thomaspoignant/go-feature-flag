//go:build js && wasm

package main

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	rcc "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/configcat"
	rfs "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flagsmith"
	rfl "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flipt"
	rgb "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/growthbook"
	rld "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	rst "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	rul "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/configcat"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flipt"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/growthbook"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

func init() { //nolint:gochecknoinits // the registries are filled at start
	vendors.Register(launchdarkly.Vendor{})
	prove.Register(rld.Reference{})
	vendors.Register(unleash.Vendor{})
	prove.Register(rul.Reference{})
	vendors.Register(configcat.Vendor{})
	prove.Register(rcc.Reference{})
	vendors.Register(growthbook.Vendor{})
	prove.Register(rgb.Reference{})
	vendors.Register(statsig.Vendor{})
	prove.Register(rst.Reference{})
	vendors.Register(flagsmith.Vendor{})
	prove.Register(rfs.Reference{})
	vendors.Register(flipt.Vendor{})
	prove.Register(rfl.Reference{})
}
