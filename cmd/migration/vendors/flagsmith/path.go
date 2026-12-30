package flagsmith

import (
	"regexp"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// path is a property like $.identity.identifier: Flagsmith reads it in the evaluation context, not in the traits.
type path struct{ names []string }

const (
	quoted = `\[\s*(?:'((?:[^'\\]|\\.)*)'|"((?:[^"\\]|\\.)*)")\s*\]`
	// The two languages do not accept the same names without quotes.
	serverName = `[A-Za-z_\x{80}-\x{10FFFF}][A-Za-z0-9_\x{80}-\x{10FFFF}-]*`
	goName     = `[A-Za-z0-9_$\x{80}-\x{10FFFF}]+`
)

//nolint:gochecknoglobals
var (
	serverStep = regexp.MustCompile(`^\s*(?:\.(` + serverName + `)|` + quoted + `)`)
	goStep     = regexp.MustCompile(`^\s*(?:\.(` + goName + `)|` + quoted + `)`)
	unescape   = strings.NewReplacer(`\\`, `\`, `\'`, `'`, `\"`, `"`)
)

// parsePath returns nil when the property is the name of a trait. Wildcards, filters and indexes are not supported.
func parsePath(property string, goSDK bool) *path {
	rest, ok := strings.CutPrefix(property, "$")
	if !ok || !strings.HasPrefix(rest, ".") {
		return nil
	}
	step := serverStep
	if goSDK {
		step = goStep
	}
	p := &path{}
	for rest != "" {
		m := step.FindStringSubmatch(rest)
		if m == nil {
			return nil
		}
		p.names = append(p.names, m[1]+unescape.Replace(m[2]+m[3]))
		rest = rest[len(m[0]):]
	}
	if len(p.names) < 2 {
		return nil
	}
	return p
}

// leaves calls visit for each condition having an operator.
func leaves(c *flagfile.Condition, visit func(*flagfile.Condition)) {
	if c == nil {
		return
	}
	if c.Op != "" {
		visit(c)
		return
	}
	leaves(c.Not, visit)
	for _, list := range [][]flagfile.Condition{c.All, c.Any} {
		for i := range list {
			leaves(&list[i], visit)
		}
	}
}

func segmentLeaves(s *flagfile.Segment, visit func(*flagfile.Condition)) {
	for i := range s.Rules {
		leaves(s.Rules[i].If, visit)
	}
}

// flagsRead lists the features whose answer is read by the conditions of a segment.
func flagsRead(s *flagfile.Segment) []string {
	var out []string
	segmentLeaves(s, func(c *flagfile.Condition) {
		if p := parsePath(c.Attribute, false); p != nil && p.names[0] == "flags" {
			out = append(out, p.names[1])
		}
	})
	return out
}

// worksWithoutIdentity tells if the segment is evaluated when an application asks for the flags of the environment,
// without a user: only when all its conditions read the environment or other flags.
func worksWithoutIdentity(s *flagfile.Segment) bool {
	ok := true
	segmentLeaves(s, func(c *flagfile.Condition) {
		for _, prefix := range []string{"$.environment.", "$.environment[", "$.flags.", "$.flags["} {
			if strings.HasPrefix(c.Attribute, prefix) {
				return
			}
		}
		ok = false
	})
	return ok
}
