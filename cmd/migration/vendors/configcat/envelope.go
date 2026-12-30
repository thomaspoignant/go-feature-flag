package configcat

import (
	"encoding/json"
	"slices"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// The envelope surrounds the flags in the document. An application can read it itself, without an SDK: its fields
// are those of ConfigCat, in the same order. Only the address of the server is emptied, because an SDK that follows it
// would leave this service.
const (
	extraEnvelope    = "envelope"    // file: the names of the fields
	extraPreferences = "preferences" // file: the names of the fields of the preferences, except the salt
	extraOthers      = "otherFields" // file: the fields that are not known, or null

	fieldPreferences = "p"
	fieldSegments    = "s"
	fieldFlags       = "f"
	fieldURL         = "u"
	fieldRedirect    = "r"
)

// envelope gives the Extra of the file.
func envelope(raw []byte, c *nativeConfig) (map[string]any, error) {
	list, err := vendors.Fields(raw)
	if err != nil {
		return nil, err
	}
	names, others := []any{}, map[string]any{}
	for _, e := range list {
		names = append(names, e.Name)
		known := e.Name == fieldPreferences || e.Name == fieldSegments || e.Name == fieldFlags
		if known && string(e.Text) != "null" {
			continue
		}
		if others[e.Name], err = flagfile.DecodeValue(e.Text); err != nil {
			return nil, err
		}
	}
	extra := map[string]any{extraEnvelope: names}
	if len(others) > 0 {
		extra[extraOthers] = others
	}
	if p := c.Preferences; p != nil {
		fields := []any{}
		if p.URL != nil {
			fields = append(fields, fieldURL)
		}
		if p.Redirect != nil {
			fields = append(fields, fieldRedirect)
		}
		extra[extraPreferences] = fields
		if p.Salt != nil {
			extra[extraSalt] = *p.Salt
		}
	}
	return extra, nil
}

// preferences never sends the SDKs back to ConfigCat: the address is empty, and the redirection is 0 (none).
func preferences(file *flagfile.File) *nativePreferences {
	out := &nativePreferences{}
	// Without salt, some SDKs refuse the hashed conditions instead of using an empty one.
	salt, hasSalt := file.Extra[extraSalt].(string)
	if hasSalt {
		out.Salt = &salt
	}
	fields, ok := file.Extra[extraPreferences].([]any)
	if !ok && !hasSalt {
		return nil
	}
	if !ok || slices.Contains(fields, any(fieldURL)) {
		out.URL = flagfile.Ptr("")
	}
	if !ok || slices.Contains(fields, any(fieldRedirect)) {
		out.Redirect = flagfile.Ptr(uint8(0))
	}
	return out
}

// writeDocument puts the flags in their envelope.
func writeDocument(file *flagfile.File, c *nativeConfig) ([]byte, error) {
	var names []string
	kept, _ := file.Extra[extraEnvelope].([]any)
	for _, v := range append(slices.Clone(kept), fieldPreferences, fieldSegments, fieldFlags) {
		if name, ok := v.(string); ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	others, _ := file.Extra[extraOthers].(map[string]any)
	out := make([]vendors.Field, 0, len(names))
	for _, name := range names {
		other, isOther := others[name]
		listed := slices.Contains(kept, any(name))
		var v any
		switch {
		case name == fieldPreferences && c.Preferences != nil:
			v = c.Preferences
		case name == fieldSegments && len(c.Segments) > 0:
			v = c.Segments
		case name == fieldFlags && (len(c.Settings) > 0 || !isOther && (listed || len(kept) == 0)):
			v = c.Settings
		case isOther:
			v = other
		case name == fieldSegments && listed:
			v = []any{}
		default:
			continue
		}
		text, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out = append(out, vendors.Field{Name: name, Text: text})
	}
	return vendors.WriteFields(out)
}
