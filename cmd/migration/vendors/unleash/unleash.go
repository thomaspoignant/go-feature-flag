package unleash

import (
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Vendor is Unleash.
type Vendor struct {
	// FlushInterval is how often the usage of the flags is sent to the upstream server, 10 seconds by default.
	FlushInterval time.Duration
}

var _ vendors.Vendor = Vendor{}

// Name implements vendors.Vendor.
func (Vendor) Name() string { return VendorName }

// Dialect implements vendors.Vendor.
func (Vendor) Dialect() engine.Dialect { return dialect{} }
