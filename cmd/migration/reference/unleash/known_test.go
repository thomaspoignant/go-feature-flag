package unleash_test

import (
	"net"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// editDocument is a document of Unleash, read to find the differences listed in the documentation of vendors/unleash.
type editDocument struct {
	Features []editFeature `json:"features"`
	Segments []struct {
		ID          int              `json:"id"`
		Constraints []editConstraint `json:"constraints"`
	} `json:"segments"`
}

type editFeature struct {
	Name       string `json:"name"`
	Strategies []struct {
		Name        string            `json:"name"`
		Constraints []editConstraint  `json:"constraints"`
		Parameters  map[string]string `json:"parameters"`
		Segments    []int             `json:"segments"`
		Variants    []editVariant     `json:"variants"`
	} `json:"strategies"`
	Variants     []editVariant `json:"variants"`
	Dependencies []struct {
		Feature  string   `json:"feature"`
		Variants []string `json:"variants"`
	} `json:"dependencies"`
}

type editVariant struct {
	Weight     int    `json:"weight"`
	Stickiness string `json:"stickiness"`
	Overrides  []any  `json:"overrides"`
}

type editConstraint struct {
	ContextName string   `json:"contextName"`
	Operator    string   `json:"operator"`
	Values      []string `json:"values"`
	Value       string   `json:"value"`
	Inverted    bool     `json:"inverted"`
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > unicode.MaxASCII })
}

// knownDifference returns why an SDK can give its own answer, or an empty text.
func (d *editDocument) knownDifference(sdk, flag string, user object) string {
	i := slices.IndexFunc(d.Features, func(f editFeature) bool { return f.Name == flag })
	if i < 0 {
		return ""
	}
	f := &d.Features[i]
	for _, p := range f.Dependencies {
		if len(p.Variants) > 0 && sdk == "node" {
			return "variants of a parent that has none"
		}
		if p.Feature != flag {
			if why := d.knownDifference(sdk, p.Feature, user); why != "" {
				return why
			}
		}
	}
	fields := object{}
	if props, _ := user["properties"].(object); props != nil {
		for k, v := range props {
			fields[k] = v
		}
	}
	for k, v := range user {
		fields[k] = v
	}
	if sdk == "yggdrasil" {
		for _, v := range fields {
			if v == "" {
				return "an empty text is a value in Yggdrasil"
			}
		}
	}
	value := func(name string) string { s, _ := fields[name].(string); return s }
	weightless := func(list []editVariant) bool {
		total := 0
		for _, v := range list {
			total += v.Weight
		}
		return len(list) > 0 && total == 0
	}
	if weightless(f.Variants) {
		return "variants without weight"
	}
	if sdk == "node" && (!isASCII(value("userId")) || !isASCII(flag)) {
		return "hash"
	}
	if sdk == "node" && len(f.Variants) > 0 && !isASCII(value(f.Variants[0].Stickiness)) {
		return "hash"
	}
	noID := value("userId") == "" && value("sessionId") == ""
	if len(f.Variants) > 0 && sdk == "yggdrasil" && noID {
		return "variants without userId and sessionId"
	}
	for i := range f.Strategies {
		s := &f.Strategies[i]
		constraints := s.Constraints
		for _, id := range s.Segments {
			found := false
			for j := range d.Segments {
				if d.Segments[j].ID == id {
					found, constraints = true, slices.Concat(constraints, d.Segments[j].Constraints)
				}
			}
			if !found {
				return "unknown segment"
			}
		}
		for _, c := range constraints {
			if c.differs(sdk, value(c.ContextName)) {
				return "constraint"
			}
		}
		if sdk == "node" && s.Name == "remoteAddress" && strings.Contains(s.Parameters["IPs"], ":") {
			return "IPv6 in the list"
		}
		if sdk == "node" && s.Name == "remoteAddress" && net.ParseIP(value("remoteAddress")) == nil {
			return "an address that is not valid, in the list and in the user"
		}
		if sdk == "yggdrasil" && strings.ContainsAny(s.Parameters["groupId"]+s.Parameters["stickiness"], "\"\\") {
			return "a quote"
		}
		_, hasGroup := s.Parameters["groupId"]
		switch {
		case len(s.Variants) == 0 && s.Name != "flexibleRollout" && !strings.HasPrefix(s.Name, "gradual"):
			continue
		case weightless(s.Variants):
			return "variants without weight"
		case !hasGroup:
			return "no groupId"
		case sdk == "node":
			fields := []string{s.Parameters["groupId"], value(s.Parameters["stickiness"])}
			if len(s.Variants) > 0 {
				fields = append(fields, value(s.Variants[0].Stickiness))
			}
			for _, field := range fields {
				if !isASCII(field) {
					return "hash"
				}
			}
		case !isPercentage(s.Parameters["rollout"]) || !isPercentage(s.Parameters["percentage"]):
			return "percentage"
		case len(s.Variants) > 0 && (noID || s.Variants[0].Stickiness != stickiness(s.Parameters)):
			return "variants without userId and sessionId, or with another stickiness"
		}
		for _, v := range s.Variants {
			if len(v.Overrides) > 0 {
				return "overrides in a strategy"
			}
		}
	}
	return ""
}

func stickiness(parameters map[string]string) string {
	if s := parameters["stickiness"]; s != "" {
		return s
	}
	return "default"
}

func isPercentage(s string) bool {
	return s == "" || len(s) < 3 && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) || s == "100"
}

var (
	// nodeNumber and rustNumber are the texts that only one SDK reads as a number, or not as one.
	nodeNumber = regexp.MustCompile(`^$|^\s|\s$|\x{FEFF}|\x{A0}|^0[xXoObB]|^[+-]?((?i:inf)|INFINITY|infinity)$`)
	rustNumber = regexp.MustCompile(`^[+-]?(?i:inf(inity)?)$`)
	// nodeDate has no zone, no seconds, or the hour 24, or is not a date for the others.
	nodeDate = regexp.MustCompile(`(?i):\d+utc|[ t]24:|[+-]24:?00$|-02-(29|3\d)|(04|06|09|11)-31`)
	fullDate = regexp.MustCompile(`\d-\d\d-\d\d[Tt ]+\d\d:\d\d:\d\d(\.\d+)?\s*([zZ]|UTC|[+-]\d\d:?\d\d)$`)
	// rustDate has a space or UTC after a time that follows a T, a second 60, or a space around the date.
	rustDate = regexp.MustCompile(`[Tt]\d.*(\s|(?i:utc))|:60|^\s|\s$`)
	// The values of a constraint that Yggdrasil reads.
	grammar = map[string]*regexp.Regexp{
		"NUM":    regexp.MustCompile(`^[+-]?\d+(\.\d*)?([eE][+-]?\d+)?$`),
		"DATE":   regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{3})?(Z|[+-]\d\d:\d\d)$`),
		"SEMVER": regexp.MustCompile(`^\d+\.\d+\.\d+(-[\da-zA-Z.-]+)?(\+[\da-zA-Z.-]+)?$`),
	}
	unicodeClass = regexp.MustCompile(`\\[wWdDsSbB]`)
)

// differs tells if this SDK is alone to read the value of the constraint, or the one of the user, in its own way.
func (c *editConstraint) differs(sdk, value string) bool {
	if sdk == "yggdrasil" && strings.ContainsAny(c.ContextName+c.Value+strings.Join(c.Values, ""), "\"\\") {
		return true
	}
	kind, _, _ := strings.Cut(c.Operator, "_")
	node := sdk == "node"
	if want := grammar[kind]; want != nil && !want.MatchString(c.Value) {
		return true
	}
	// When one SDK reads a value that the two others do not, it is alone. But an inverted constraint is false in the Go
	// SDK for the users whose value it does not read: if one of the others is false too, the third one is alone.
	alone := func(node, rust bool) bool {
		return sdk == "node" && node || sdk != "node" && rust || c.Inverted && (node || rust)
	}
	switch {
	case kind == "NUM":
		return alone(nodeNumber.MatchString(value), rustNumber.MatchString(value))
	case kind == "DATE":
		isOther := c.ContextName != "currentTime"
		return alone(isOther || value != "" && (!fullDate.MatchString(value) || nodeDate.MatchString(value)),
			isOther && value == "" || rustDate.MatchString(value))
	case kind == "SEMVER":
		return alone(strings.TrimSpace(value) != value, false)
	case c.Operator == "REGEX":
		return !node && !isASCII(value) && unicodeClass.MatchString(c.Value)
	case c.Operator == "IN_CIDR":
		return node && strings.ContainsAny(value, "/%")
	case kind == "UNKNOWN":
		return !node // the whole flag is off
	}
	return !node && len(c.Values) == 0 || node && slices.ContainsFunc(c.Values, func(v string) bool {
		return strings.TrimSpace(v) != v || v == ""
	})
}
