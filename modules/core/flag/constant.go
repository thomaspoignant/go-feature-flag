package flag

const VariationSDKDefault string = "SdkDefault"

type UnmetDependencyReason = string

const (
	unmetDependsOnReasonKey   string = "unmetDependsOnReason"
	unmetDependsOnFlagNameKey string = "unmetDependsOnFlagName"

	DependencyReasonParentNotFound  UnmetDependencyReason = "parent not found"
	DependencyReasonParentDisabled  UnmetDependencyReason = "parent disabled"
	DependencyReasonVariationNotMet UnmetDependencyReason = "variation not met"
	DependencyReasonParentErrored   UnmetDependencyReason = "parent errored"
)
