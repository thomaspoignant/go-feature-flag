package flag

// ParentLookup resolves direct parents during flag validation and evaluation.
type ParentLookup interface {
	// Lookup returns the named parent or nil if it is missing.
	Lookup(name string) Flag
}

// Parents lets a map of any flag implementation serve as a ParentLookup
// without copying its entries into a map of interfaces.
type Parents[F Flag] map[string]F

// Lookup returns the named parent or nil if it is missing.
func (p Parents[F]) Lookup(name string) Flag {
	parent, ok := p[name]
	if !ok {
		return nil
	}
	return parent
}

// FlagWithParents holds a flag and its direct parents from the same cache snapshot.
type FlagWithParents struct {
	Flag    Flag
	Parents Parents[Flag] `json:"parents"`
}
