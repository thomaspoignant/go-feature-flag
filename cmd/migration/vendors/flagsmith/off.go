package flagsmith

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var _ engine.Resolver = dialect{}

// Resolve implements engine.Resolver. A disabled flag has "enabled: false" for everybody: the overrides of the segments
// and of the identities are left out. Its value is the one of offVariation, or else of the default rule.
func (dialect) Resolve(file *flagfile.File) (*flagfile.File, error) {
	return file.ResolveOff(func(f *flagfile.Flag) error {
		var value any
		if f.OffVariation == nil {
			value = defaultState(f)["value"]
		} else {
			v, ok := f.Variations[*f.OffVariation].(map[string]any)
			if !ok {
				return fmt.Errorf(`offVariation %q must exist and have the fields "enabled" and "value"`, *f.OffVariation)
			}
			value = v["value"]
		}
		off := ""
		for _, name := range slices.Sorted(maps.Keys(f.Variations)) {
			v, ok := f.Variations[name].(map[string]any)
			if ok && v["enabled"] == false && reflect.DeepEqual(v["value"], value) &&
				(off == "" || f.OffVariation != nil && name == *f.OffVariation) {
				off = name
			}
		}
		if off == "" {
			off = f.AddVariation("off", map[string]any{"enabled": false, "value": value})
		}
		f.OffVariation, f.DefaultRule = &off, &flagfile.Rule{Variation: &off}
		f.Targeting, f.Requires = nil, nil
		return nil
	})
}
