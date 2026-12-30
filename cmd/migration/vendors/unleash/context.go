package unleash

// user holds the fields of a context by name. The standard fields come first; the others are the properties.
type user map[string]string

// standardFields are the fields with their own place in the context of the SDKs.
var standardFields = []string{ //nolint:gochecknoglobals
	fieldUserID, fieldSessionID, fieldRemoteAddress, fieldEnvironment, fieldAppName, fieldCurrentTime,
}

// newUser accepts {"userId": "...", "properties": {...}}. Unknown fields at the top level are properties.
func newUser(ctx map[string]any) user {
	u := make(user, len(ctx)+4)
	if props, ok := ctx["properties"].(map[string]any); ok {
		for k, v := range props {
			if s, ok := text(v); ok {
				u[k] = s
			}
		}
	}
	for k, v := range ctx {
		if s, ok := text(v); ok {
			u[k] = s
		}
	}
	return u
}

// value returns an empty text for a missing field.
func (u user) value(field string) string { return u[field] }
