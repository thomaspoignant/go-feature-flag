package flagfile

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// ExtraOffIsDefault marks a flag that its vendor exported as disabled without saying what it serves: the SDKs give the
// default value of the application. OffVariation wins when it is set.
const ExtraOffIsDefault = "offIsApplicationDefault"

// ErrNoOff refuses a disabled flag when nothing says what it serves.
var ErrNoOff = errors.New("the flag is disabled: set offVariation to say what it serves")

// ResolveOff completes the disabled flags: resolve receives a copy of each one, that it can change except for the
// content of its maps and lists. The file itself never changes, and is returned when no flag is disabled.
func (f *File) ResolveOff(resolve func(f *Flag) error) (*File, error) {
	var out *File
	for _, key := range slices.Sorted(maps.Keys(f.Flags)) {
		if f.Flags[key] == nil || !f.Flags[key].Disable {
			continue
		}
		flag := *f.Flags[key]
		if err := resolve(&flag); err != nil {
			return nil, fmt.Errorf("flag %q: %w", key, err)
		}
		if out == nil {
			copied := *f
			out, copied.Flags = &copied, maps.Clone(f.Flags)
		}
		out.Flags[key] = &flag
	}
	if out == nil {
		return f, nil
	}
	return out, nil
}

// SetOff chooses what a disabled flag serves: OffVariation, or for a boolean flag its variation whose value is false,
// which is added when there is none. Any other flag is refused, unless its vendor exported it so.
func (f *Flag) SetOff() error {
	if f.OffVariation != nil || f.Extra[ExtraOffIsDefault] == true {
		return nil
	}
	if len(f.Variations) == 0 {
		return ErrNoOff
	}
	off := ""
	for _, name := range slices.Sorted(maps.Keys(f.Variations)) {
		v, ok := f.Variations[name].(bool)
		if !ok {
			return ErrNoOff
		}
		if !v && off == "" {
			off = name
		}
	}
	if off == "" {
		off = f.AddVariation("false", false)
	}
	f.OffVariation = &off
	return nil
}

// AddVariation adds a value under a free name, that it returns. The maps and lists shared with other copies of the flag
// do not change.
func (f *Flag) AddVariation(name string, value any) string {
	free := name
	for i := 2; ; i++ {
		if _, used := f.Variations[free]; !used {
			break
		}
		free = fmt.Sprintf("%s (%d)", name, i)
	}
	if f.Variations = maps.Clone(f.Variations); f.Variations == nil {
		f.Variations = map[string]any{}
	}
	f.Variations[free] = value
	if len(f.VariationOrder) > 0 {
		f.VariationOrder = append(slices.Clone(f.VariationOrder), free)
	}
	return free
}
