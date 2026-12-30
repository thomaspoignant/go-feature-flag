package configcat

// FromOpenFeature converts an OpenFeature context the way the ConfigCat provider of OpenFeature does.
func (Vendor) FromOpenFeature(ctx map[string]any) map[string]any {
	if len(ctx) == 0 {
		return nil
	}
	names := map[string]string{
		"targetingKey": attributeIdentifier, "email": attributeEmail, "country": attributeCountry,
	}
	out := make(map[string]any, len(ctx))
	for k, v := range ctx {
		if name, ok := names[k]; ok {
			k = name
		}
		out[k] = v
	}
	return out
}
