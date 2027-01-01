package launchdarkly

import (
	"slices"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// sharedKeys numbers the keys that several definitions have. The SDKs find the circular references with the key written
// in each definition, which can differ from its name in the document: two definitions can then have the same one.
type sharedKeys map[string]int

func (s sharedKeys) add(seen map[string]bool, key string) {
	if _, ok := s[key]; !ok && seen[key] {
		s[key] = len(s)
	}
	seen[key] = true
}

func sharedFlagKeys(file *flagfile.File) sharedKeys {
	out, seen := sharedKeys{}, make(map[string]bool, len(file.Flags))
	for key, f := range file.Flags {
		if f != nil {
			out.add(seen, definedKey(key, f.Extra))
		}
	}
	return out
}

func sharedSegmentKeys(file *flagfile.File) sharedKeys {
	out, seen := sharedKeys{}, make(map[string]bool, len(file.Segments))
	for key, s := range file.Segments {
		if s != nil {
			out.add(seen, definedKey(key, s.Extra))
		}
	}
	return out
}

// chain is the way from the first flag, or segment, to the one being evaluated.
//
// The engine evaluates once what is needed several times. This is only right when the second way there has no circular
// reference that the first one did not have. A circular reference ends the whole evaluation with an error, so what was
// remembered had none, and the only new one is a key of the second way that was met below. When each definition has its
// own key, that cannot be: the definition of the second way needs this one, and would have been met from here too. So
// only the shared keys are written down.
type chain struct {
	keys []string
	// met has the shared keys that were met below each flag or segment that was evaluated, by its name.
	met map[string]bits
	// below has the ones met below the current one until now.
	below bits
}

// circular tells if the evaluation of a flag or a segment would meet a key of the way there.
func (c *chain) circular(name, defined string, shared sharedKeys) bool {
	if slices.Contains(c.keys, defined) {
		return true
	}
	met := c.met[name]
	return len(met) > 0 && slices.ContainsFunc(c.keys, func(key string) bool {
		i, ok := shared[key]
		return ok && met.has(i)
	})
}

// follow evaluates a flag or a segment. evaluate tells if there was an answer, which the engine may remember.
func (c *chain) follow(name, defined string, shared sharedKeys, evaluate func() (answered bool)) {
	if len(shared) == 0 {
		evaluate()
		return
	}
	before := c.below
	c.below = nil
	if !evaluate() {
		return // it is the end of the whole evaluation
	}
	// The engine evaluates nothing when it remembers the answer.
	met, known := c.met[name]
	if !known {
		if met = c.below; c.met == nil {
			c.met = map[string]bits{}
		}
		c.met[name] = met
	}
	c.below = before.with(met)
	if i, ok := shared[defined]; ok {
		c.below = c.below.add(i)
	}
}

// first writes down what was met below the first flag: nothing follows it, but the engine remembers its answer too,
// for the next flags that are asked for the same user.
func (c *chain) first(name, required, defined string, shared sharedKeys) {
	if len(shared) == 0 {
		return
	}
	met := c.met[name].with(c.met[required])
	if i, ok := shared[defined]; ok {
		met = met.add(i)
	}
	c.met[name] = met
}

// bits is a set of small numbers. The methods that change it return it, like append.
type bits []uint64

const wordSize = 64

func (b bits) has(i int) bool { return i/wordSize < len(b) && b[i/wordSize]&(1<<(i%wordSize)) != 0 }

func (b bits) add(i int) bits {
	for len(b) <= i/wordSize {
		b = append(b, 0)
	}
	b[i/wordSize] |= 1 << (i % wordSize)
	return b
}

func (b bits) with(other bits) bits {
	for i, word := range other {
		if i == len(b) {
			return append(b, other[i:]...)
		}
		b[i] |= word
	}
	return b
}
