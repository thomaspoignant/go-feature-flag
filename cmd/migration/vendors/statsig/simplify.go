package statsig

import (
	"maps"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

var _ vendors.Simplifier = Vendor{}

// Simplify implements vendors.Simplifier, for the autotunes: nobody can compare what they draw at random. A missing
// number is 0.
func (Vendor) Simplify(file *flagfile.File) *flagfile.File {
	out := *file
	out.Flags = maps.Clone(file.Flags)
	for key, def := range file.Flags {
		if def == nil || def.DefaultRule == nil || def.DefaultRule.Split == nil ||
			def.DefaultRule.Split.Method != methodAutotune {
			continue
		}
		flag, rule, split := *def, *def.DefaultRule, *def.DefaultRule.Split
		split.Extra = rewritten(split.Extra, &autotuneSettings{})
		split.Buckets = make([]flagfile.Bucket, len(split.Buckets))
		for i, b := range def.DefaultRule.Split.Buckets {
			b.Extra = rewritten(b.Extra, &autotuneGroup{})
			split.Buckets[i] = b
		}
		rule.Split = &split
		flag.DefaultRule = &rule
		out.Flags[key] = &flag
	}
	return &out
}

// rewritten reads the fields and writes them as the import does.
func rewritten(extra map[string]any, into any) map[string]any {
	if fromExtra(extra, into) != nil { // also for an unknown field
		return extra
	}
	return toExtra(into)
}
