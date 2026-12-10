package notifier

import "fmt"

// DisableMode controls when the notifiers are skipped.
type DisableMode string

const (
	// DisableNever calls the notifiers on every change, it is the default.
	DisableNever DisableMode = "never"
	// DisableOnInit skips the notifiers when the flags are loaded for the first time.
	DisableOnInit DisableMode = "onInit"
	// DisableAlways never calls the notifiers.
	DisableAlways DisableMode = "always"
)

// ResolveDisableMode returns the mode to apply, an empty mode falls back on the legacy onInit boolean.
func ResolveDisableMode(mode DisableMode, legacyOnInit bool) (DisableMode, error) {
	switch mode {
	case "":
		if legacyOnInit {
			return DisableOnInit, nil
		}
		return DisableNever, nil
	case DisableNever, DisableOnInit, DisableAlways:
		return mode, nil
	default:
		return "", fmt.Errorf(
			"invalid disableNotifier %q, valid values are %q, %q and %q",
			mode, DisableNever, DisableOnInit, DisableAlways)
	}
}
