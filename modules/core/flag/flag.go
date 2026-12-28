package flag

import (
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
)

type Flag interface {
	// Value is returning the Value associate to the flag
	Value(
		flagName string,
		evaluationContext ffcontext.Context,
		flagContext Context,
	) (any, ResolutionDetails)

	// ValueWithParents checks direct dependencies before evaluating the flag.
	// An unmet dependency returns the SDK default with [ReasonDisabled] and no error code.
	// A nil lookup treats all parents as missing.
	ValueWithParents(
		flagName string,
		evaluationContext ffcontext.Context,
		flagContext Context,
		parentFlags ParentLookup,
	) (any, ResolutionDetails)

	// GetVersion is the getter for the field Version
	// Default: 0.0
	GetVersion() string

	// IsTrackEvents is the getter of the field TrackEvents
	// Default: true
	IsTrackEvents() bool

	// IsDisable is the getter for the field Disable
	// Default: false
	IsDisable() bool

	// GetVariationValue return the value of variation from his name
	GetVariationValue(name string) any

	// GetMetadata return the metadata associated to the flag
	GetMetadata() map[string]any

	// GetDependsOn returns a copy of the flag's direct dependencies.
	GetDependsOn() []FlagDependency
}
