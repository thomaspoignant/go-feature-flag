package launchdarkly

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	userKind  = "user"
	multiKind = "multi"
)

// Attributes of a context that have their own rules.
const (
	attrKind      = "kind"
	attrKey       = "key"
	attrName      = "name"
	attrAnonymous = "anonymous"
)

// errContext is the error of the SDKs for a context they cannot use.
var errContext = errors.New("USER_NOT_SPECIFIED")

// context is an evaluation context: one entry per kind.
type context struct {
	multi   bool
	kinds   []string // in the order of evaluation; it has no influence on the result
	singles map[string]map[string]any

	// Keys of the flags and segments being evaluated, as written in their definitions.
	flags, segments []string
	// required are the keys of the direct prerequisites that were evaluated.
	required []string
}

func parseContext(m map[string]any) (*context, error) {
	kind, hasKind := m[attrKind]
	if !hasKind {
		s, err := parseUser(m)
		return &context{kinds: []string{userKind}, singles: map[string]map[string]any{userKind: s}}, err
	}
	name, ok := kind.(string)
	if !ok || name == "" {
		return nil, fmt.Errorf("%w: invalid kind", errContext)
	}
	if name != multiKind {
		s, err := parseSingle(name, m)
		return &context{kinds: []string{name}, singles: map[string]map[string]any{name: s}}, err
	}
	c := &context{multi: true, singles: make(map[string]map[string]any, len(m)-1)}
	for k, v := range m {
		if k == attrKind {
			continue
		}
		attrs, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: kind %q is not an object", errContext, k)
		}
		// A kind written inside wins over the name of the property, and an empty one means "user".
		if inner, has := attrs[attrKind]; has {
			if k, ok = inner.(string); !ok {
				return nil, fmt.Errorf("%w: invalid kind", errContext)
			}
		}
		if k == "" {
			k = userKind
		}
		if c.singles[k] != nil {
			return nil, fmt.Errorf("%w: kind %q is there twice", errContext, k)
		}
		s, err := parseSingle(k, attrs)
		if err != nil {
			return nil, err
		}
		c.kinds, c.singles[k] = append(c.kinds, k), s
	}
	if len(c.singles) == 0 {
		return nil, fmt.Errorf("%w: no kind", errContext)
	}
	// One kind only is the same as a context of this kind.
	c.multi = len(c.singles) > 1
	return c, nil
}

func validKind(kind string) bool {
	if kind == "" || kind == multiKind || kind == attrKind {
		return false
	}
	return strings.IndexFunc(kind, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != '-'
	}) < 0
}

func parseSingle(kind string, m map[string]any) (map[string]any, error) {
	if !validKind(kind) {
		return nil, fmt.Errorf("%w: invalid kind %q", errContext, kind)
	}
	if key, ok := m[attrKey].(string); !ok || key == "" {
		return nil, fmt.Errorf("%w: missing key", errContext)
	}
	out := make(map[string]any, len(m)+2)
	out[attrAnonymous] = false
	for k, v := range m {
		switch k {
		case "_meta":
			if !validMeta(v) {
				return nil, fmt.Errorf("%w: invalid _meta", errContext)
			}
			continue
		case "":
			continue
		case attrName:
			if _, ok := v.(string); !ok && v != nil {
				return nil, fmt.Errorf("%w: name must be a string", errContext)
			}
		case attrAnonymous:
			if _, ok := v.(bool); !ok {
				return nil, fmt.Errorf("%w: anonymous must be a boolean", errContext)
			}
		}
		if v != nil {
			out[k] = v
		}
	}
	out[attrKind] = kind
	return out, nil
}

// validMeta checks what is not used to evaluate, because the SDKs refuse the whole context when it is wrong.
func validMeta(v any) bool {
	if v == nil {
		return true
	}
	meta, ok := v.(map[string]any)
	return ok && onlyStrings(meta["privateAttributes"])
}

func onlyStrings(v any) bool {
	if v == nil {
		return true
	}
	list, ok := v.([]any)
	return ok && !slices.ContainsFunc(list, func(e any) bool {
		_, isString := e.(string)
		return !isString
	})
}

// userAttributes are at the top of a user in the format used before contexts existed. They can also be in "custom".
var userAttributes = []string{"avatar", "country", "email", "firstName", "ip", "lastName"} //nolint:gochecknoglobals

// parseUser reads the format used before contexts existed. A map has no order: an attribute that is both at the top and
// in "custom" gets the value that LaunchDarkly gives when the names are written in alphabetical order. See keepLast for
// the users that the SDKs send.
func parseUser(m map[string]any) (map[string]any, error) {
	key, ok := m[attrKey].(string)
	if !ok {
		return nil, fmt.Errorf("%w: missing key", errContext)
	}
	out := map[string]any{attrKind: userKind, attrKey: key, attrAnonymous: false}
	if custom, ok := m["custom"].(map[string]any); ok {
		for k, v := range custom {
			switch k {
			case attrKind, attrKey, attrName, attrAnonymous, "_meta", "":
			default:
				if v != nil {
					out[k] = v
				}
			}
		}
	} else if m["custom"] != nil {
		return nil, fmt.Errorf("%w: custom must be an object", errContext)
	}
	custom, _ := m["custom"].(map[string]any)
	for _, k := range append([]string{attrName}, userAttributes...) {
		switch v := m[k].(type) {
		case nil:
		case string:
			if _, twice := custom[k]; !twice || k > "custom" {
				out[k] = v
			}
		default:
			return nil, fmt.Errorf("%w: %s must be a string", errContext, k)
		}
	}
	if _, ok := m["secondary"].(string); !ok && m["secondary"] != nil {
		return nil, fmt.Errorf("%w: secondary must be a string", errContext)
	}
	if !onlyStrings(m["privateAttributeNames"]) {
		return nil, fmt.Errorf("%w: privateAttributeNames must be a list of strings", errContext)
	}
	switch v := m[attrAnonymous].(type) {
	case nil:
	case bool:
		out[attrAnonymous] = v
	default:
		return nil, fmt.Errorf("%w: anonymous must be a boolean", errContext)
	}
	return out, nil
}

// single returns the attributes of a kind, nil when the context does not have it.
func (c *context) single(kind string) map[string]any {
	if kind == "" {
		kind = userKind
	}
	return c.singles[kind]
}

func (c *context) key(kind string) (string, bool) {
	k, ok := c.single(kind)[attrKey].(string)
	return k, ok
}

// onlyUser tells if the context has no other kind than "user".
func (c *context) onlyUser() bool { return !c.multi && c.kinds[0] == userKind }

// reference is the path of an attribute.
type reference struct {
	raw  string
	path []string
}

var errReference = errors.New("invalid attribute reference")

// parseReference reads an attribute name. Without a context kind the data comes from before contexts, and a slash is
// a normal character.
func parseReference(s, kind string) (reference, error) {
	if s == "" {
		return reference{}, errReference
	}
	if kind == "" || s[0] != '/' {
		return reference{raw: s, path: []string{s}}, nil
	}
	parts := strings.Split(s[1:], "/")
	for i, p := range parts {
		if p == "" {
			return reference{}, errReference
		}
		for j := 0; j < len(p); j++ {
			if p[j] == '~' && (j+1 == len(p) || (p[j+1] != '0' && p[j+1] != '1')) {
				return reference{}, errReference
			}
		}
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
	}
	return reference{raw: s, path: parts}, nil
}

func (r reference) get(attrs map[string]any) any {
	var v any = attrs
	for _, p := range r.path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}
