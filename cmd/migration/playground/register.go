//go:build js && wasm

package main

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	rld "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	rul "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

func init() { //nolint:gochecknoinits // the registries are filled at start
	vendors.Register(launchdarkly.Vendor{})
	prove.Register(rld.Reference{})
	vendors.Register(unleash.Vendor{})
	prove.Register(rul.Reference{})
}
