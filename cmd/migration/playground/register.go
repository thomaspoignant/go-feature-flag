//go:build js && wasm

package main

import (
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	rld "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

func init() { //nolint:gochecknoinits // the registries are filled at start
	vendors.Register(launchdarkly.Vendor{})
	prove.Register(rld.Reference{})
}
