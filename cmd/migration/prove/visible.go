package prove

import (
	"reflect"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The users of the report are evaluated as a server that receives every flag. Browsers, phones, and the SDKs of Unleash
// that ask for a project only receive some of them, with these settings.

// VisibilityDifference is a setting that is not the same in the original and in the file, and that says who receives a
// flag among the browsers, the phones, the other applications with a public key and the SDKs that ask for a project.
type VisibilityDifference struct {
	// Flag is empty for a setting of the environment. It has keys, so Expected and Got are then empty.
	Flag     string `json:"flag,omitempty"`
	Setting  string `json:"setting"`
	Expected any    `json:"expected,omitempty"`
	Got      any    `json:"got,omitempty"`
}

const hideDisabled = "hideDisabledFlags"

// visibleSettings are the settings of the environment that only visibleIn compares: what a public key of Statsig can
// read, and whether Flagsmith sends the disabled flags.
var visibleSettings = map[string][]string{ //nolint:gochecknoglobals
	vendorStatsig:   {"sdk_keys_to_app_ids", "hashed_sdk_keys_to_app_ids", "hashed_sdk_keys_to_entities"},
	vendorFlagsmith: {hideDisabled},
}

// visibleFields are the extra fields of a flag that only visible compares.
var visibleFields = map[string][]string{ //nolint:gochecknoglobals
	vendorLaunchDarkly: {"clientSide", "clientSideAvailability"},
	vendorFlagsmith:    {"serverKeyOnly"},
	vendorStatsig:      {"targetAppIDs"},
}

// visibilityOf compares these settings, for the flags in both files.
func visibilityOf(imported, file *flagfile.File) (out []VisibilityDifference) {
	compare := func(flag string, want, got map[string]any) {
		for _, name := range sortedKeys(want) {
			if !reflect.DeepEqual(want[name], got[name]) {
				out = append(out, VisibilityDifference{Flag: flag, Setting: name, Expected: want[name], Got: got[name]})
			}
		}
	}
	was, is := visibleIn(imported), visibleIn(file)
	for _, name := range sortedKeys(was) {
		if !reflect.DeepEqual(was[name], is[name]) {
			out = append(out, VisibilityDifference{Setting: name})
		}
	}
	for _, key := range sortedKeys(imported.Flags) {
		if a, b := imported.Flags[key], file.Flags[key]; a != nil && b != nil {
			compare(key, visible(imported.Source.Vendor, a), visible(imported.Source.Vendor, b))
		}
	}
	return out
}

// visible gives the settings of a flag, with the value that they have when they are missing.
func visible(vendor string, def *flagfile.Flag) map[string]any {
	switch vendor {
	case vendorLaunchDarkly:
		browsers, phones := def.Extra["clientSide"] == true, true
		if a, ok := def.Extra["clientSideAvailability"].(map[string]any); ok {
			browsers, phones = a["usingEnvironmentId"] == true, a["usingMobileKey"] == true
		}
		return map[string]any{"browsers receive it": browsers, "phones receive it": phones}
	case vendorFlagsmith:
		return map[string]any{"only servers receive it": def.Extra["serverKeyOnly"] == true}
	case vendorUnleash:
		var project any = "default" // as the SDKs that ask for a project find it
		if name, ok := def.Metadata["project"]; ok && name != nil && name != "" {
			project = name
		}
		return map[string]any{"project of the SDKs that receive it": project}
	case vendorStatsig:
		apps := []string{}
		list, _ := def.Extra["targetAppIDs"].([]any)
		for _, v := range list {
			if app, ok := v.(string); ok {
				apps = append(apps, app)
			}
		}
		slices.Sort(apps)
		kind, _ := def.Extra["entity"].(string)
		return map[string]any{
			"applications that receive it": slices.Compact(apps),
			"browsers never receive it":    strings.EqualFold(kind, "segment") || strings.EqualFold(kind, "holdout"),
		}
	}
	return nil
}

// visibleIn gives the visibleSettings of a file, with the value that they have when they are missing.
func visibleIn(file *flagfile.File) map[string]any {
	out := map[string]any{}
	for _, name := range visibleSettings[file.Source.Vendor] {
		if name == hideDisabled {
			out[name] = file.Extra[name] == true
			continue
		}
		out[name] = nil
		if v, err := written(file.Extra[name]); err == nil && !reflect.DeepEqual(v, map[string]any{}) {
			out[name] = v
		}
	}
	return out
}
