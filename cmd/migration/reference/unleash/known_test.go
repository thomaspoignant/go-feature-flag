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

var (
	plainNumber = regexp.MustCompile(`^-?\d{1,15}(\.\d+)?$`)
	plainDate   = regexp.MustCompile(`^\d{4}-\d\d-\d\dT`)
	plainSemver = regexp.MustCompile(`^\d+\.\d+\.\d+`)
)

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
	if a := value("remoteAddress"); a != strings.TrimSpace(a) {
		return "spaces around an address"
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

// differs tells if a constraint has a value that this SDK reads in its own way.
func (c *editConstraint) differs(sdk, value string) bool {
	if sdk == "yggdrasil" && strings.HasPrefix(c.Operator, "SEMVER_") && strings.HasSuffix(c.Operator, "TE") {
		return true // unknown in the version of the core published for Python
	}
	if sdk == "yggdrasil" && strings.ContainsAny(c.ContextName+strings.Join(c.Values, ""), "\"\\") {
		return true
	}
	kind, _, _ := strings.Cut(c.Operator, "_")
	usual := map[string]*regexp.Regexp{"NUM": plainNumber, "DATE": plainDate, "SEMVER": plainSemver}[kind]
	switch {
	case c.Operator == "REGEX", c.Operator == "IN_CIDR", c.Operator == "UNKNOWN_OPERATOR", c.Operator == "UNKNOWN":
		return true
	case usual == nil:
		return slices.Contains(c.Values, "")
	case kind == "DATE" && c.ContextName == "currentTime" && value == "":
		return !usual.MatchString(c.Value)
	}
	return !usual.MatchString(c.Value) || !usual.MatchString(value)
}
