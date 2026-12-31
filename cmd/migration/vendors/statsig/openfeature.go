package statsig

import "strconv"

// FromOpenFeature converts an OpenFeature context the way the Statsig provider of OpenFeature (Go) does: the fields of
// a Statsig user have a capital letter, and anything else is a custom attribute. The keys of the flags are the ones of
// the flag file, for example "gate:new_checkout".
func (Vendor) FromOpenFeature(ctx map[string]any) map[string]any {
	fields := map[string]string{
		"targetingKey": fieldUserID, "UserID": fieldUserID, "Email": fieldEmail, "IpAddress": fieldIP,
		"UserAgent": fieldUserAgent,
		"Country":   fieldCountry, "Locale": fieldLocale, "AppVersion": fieldAppVersion,
		"PrivateAttributes": "privateAttributes", "StatsigEnvironment": "statsigEnvironment", "CustomIDs": fieldCustomIDs,
	}
	custom := map[string]any{}
	out := map[string]any{"custom": custom}
	for k, v := range ctx {
		field, isField := fields[k]
		switch {
		case k == "Custom" || k == "featureConfig":
		case !isField:
			custom[k] = v
		case field == "privateAttributes" || field == "statsigEnvironment" || field == fieldCustomIDs:
			out[field] = v
		default:
			out[field] = asText(v)
		}
	}
	if more, ok := ctx["Custom"].(map[string]any); ok {
		for k, v := range more {
			custom[k] = v
		}
	}
	if key, ok := ctx["targetingKey"]; ok { // wins over "UserID"
		out[fieldUserID] = asText(key)
	}
	return out
}

func asText(v any) any {
	switch x := v.(type) {
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', 6, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return v
}
