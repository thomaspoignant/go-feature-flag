package launchdarkly

import (
	"maps"
	"slices"
	"strconv"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

type itemKey struct{ kind, key string }

// users gives, for each flag and segment, the flags and segments that use it directly.
func users(s *vendors.Snapshot) map[itemKey][]itemKey {
	out, _ := s.Derived("users", func() any {
		file, out := s.Engine.File, map[itemKey][]itemKey{}
		uses := func(user, used itemKey) {
			if list := out[used]; len(list) == 0 || list[len(list)-1] != user {
				out[used] = append(list, user)
			}
		}
		for key, f := range file.Flags {
			user := itemKey{kindFlags, key}
			for _, r := range f.Requires {
				uses(user, itemKey{kindFlags, r.Flag})
			}
			for i := range f.Targeting {
				eachSegment(f.Targeting[i].If, func(segment string) { uses(user, itemKey{kindSegments, segment}) })
			}
		}
		for key, sg := range file.Segments {
			for i := range sg.Rules {
				eachSegment(sg.Rules[i].If, func(segment string) {
					uses(itemKey{kindSegments, key}, itemKey{kindSegments, segment})
				})
			}
		}
		return out
	}).(map[itemKey][]itemKey)
	return out
}

func eachSegment(c *flagfile.Condition, visit func(key string)) {
	if c == nil {
		return
	}
	if c.Op == opSegmentMatch {
		for _, v := range c.Values {
			if key, ok := v.(string); ok {
				visit(key)
			}
		}
	}
	for i := range c.All {
		eachSegment(&c.All[i], visit)
	}
	for i := range c.Any {
		eachSegment(&c.Any[i], visit)
	}
	eachSegment(c.Not, visit)
}

// affectedFlags lists the flags whose answer can differ from the one of the previous snapshot: the ones that changed,
// and the ones that use, even indirectly, a flag or a segment that changed. An item that uses something else than
// before has changed itself, so the uses of the current snapshot are enough.
func affectedFlags(previous, current *vendors.Snapshot) []string {
	changes, usedBy := snapshotChanges(previous, current), users(current)
	list, _ := current.Derived("affected-since-"+strconv.FormatInt(previous.Revision, 10), func() any {
		seen, waiting := map[itemKey]bool{}, make([]itemKey, 0, len(changes))
		for _, c := range changes {
			waiting = append(waiting, itemKey{c.kind, c.key})
		}
		flags := map[string]bool{}
		for len(waiting) > 0 {
			item := waiting[len(waiting)-1]
			waiting = waiting[:len(waiting)-1]
			if seen[item] {
				continue
			}
			seen[item] = true
			if item.kind == kindFlags {
				flags[item.key] = true
			}
			waiting = append(waiting, usedBy[item]...)
		}
		return slices.Sorted(maps.Keys(flags))
	}).([]string)
	return list
}
