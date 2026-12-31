package unleash

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The extra fields of a flag or of a rule are copied in the document. An SDK that finds a value of the wrong type in a
// field that it knows refuses the whole document, and goes on with old flags: such a field is refused here.
//
// A field without a check belongs to the format, and is written from the rest of the flag file.
var (
	flagFields = map[string]func(any) bool{ //nolint:gochecknoglobals
		keyName: nil, keyEnabled: nil, "enabledRule": nil, "strategies": nil, "variants": nil, "dependencies": nil,
		keyType: isText, "description": isText, "project": isText, "strategy": isText, "stale": isBool,
		extraImpression: isBool, "createdAt": isDate, "lastSeenAt": isDate, "parameters": isObject,
	}
	strategyFields = map[string]func(any) bool{ //nolint:gochecknoglobals
		keyName: nil, "title": nil, "constraints": nil, "segments": nil, "variants": nil,
		"id": isInteger, "sortOrder": isInteger, extraParameters: isObject,
	}
	// readParameters are the parameters that change the answer of a strategy.
	readParameters = map[string][]string{ //nolint:gochecknoglobals
		strategyUsers: {"userIds"}, strategyRemote: {"IPs"}, strategyHost: {"hostNames"}, strategyRandom: {paramPercentage},
		strategyGrUser: {paramPercentage, paramGroupID}, strategyGrSess: {paramPercentage, paramGroupID},
		strategyFlex: {"rollout", "stickiness", paramGroupID},
	}
)

func isText(v any) bool   { _, ok := v.(string); return ok }
func isBool(v any) bool   { _, ok := v.(bool); return ok }
func isObject(v any) bool { _, ok := v.(map[string]any); return ok }

func isDate(v any) bool {
	s, _ := v.(string)
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

// isInteger accepts what the SDKs written in Rust read, 32 bits.
func isInteger(v any) bool {
	s, _ := text(v)
	_, err := strconv.ParseInt(s, 10, 32)
	return err == nil && !isText(v)
}

// checkField tells if a field can be copied in the document. The Go SDK does not look at the case of the names.
func checkField(fields map[string]func(any) bool, key string, value any) error {
	for name, valid := range fields {
		switch {
		case !strings.EqualFold(name, key):
		case valid == nil:
			return fmt.Errorf("%q cannot be an extra field, it is written from the rest of the flag", key)
		case value != nil && !valid(value):
			return fmt.Errorf("the value %v of the field %q does not have the type expected by the SDKs", value, key)
		}
	}
	return nil
}

func checkFields(fields map[string]func(any) bool, extra map[string]any) error {
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		if err := checkField(fields, k, extra[k]); err != nil {
			return err
		}
	}
	return nil
}

// dropInvalid removes from an imported object the fields that the SDKs refuse.
func (im *importer) dropInvalid(fields map[string]func(any) bool, extra map[string]any) {
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		if err := checkField(fields, k, extra[k]); err != nil {
			im.warnf("the field %q is dropped: %v", k, err)
			delete(extra, k)
		}
	}
}

// addOtherParameters completes the parameters of a strategy with the ones that it does not read.
func addOtherParameters(strategy string, params map[string]any, others any) error {
	list, _ := others.(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(list)) {
		if slices.Contains(readParameters[strategy], k) {
			return fmt.Errorf("the parameter %q is read by the strategy %q: change the rule, not its extra parameters",
				k, strategy)
		}
		s, ok := text(list[k])
		if !ok {
			return fmt.Errorf("the extra parameter %q must be a text", k)
		}
		if _, written := params[k]; !written {
			params[k] = s
		}
	}
	return nil
}

// checkVariant refuses a variation that the engine and the SDKs would not read the same way.
// extra belongs to its bucket.
func checkVariant(v any, extra map[string]any) error {
	value, _ := v.(map[string]any)
	variant, _ := value["variant"].(map[string]any)
	if value[keyEnabled] != true || len(value) != 2 || !isText(variant[keyName]) {
		return errors.New(`it must be written as {enabled: true, variant: {name: "..."}}`)
	}
	p, exists := variant["payload"]
	if !exists && len(variant) == 1 {
		return nil
	}
	payload, _ := p.(map[string]any)
	if len(variant) != 2 || len(payload) != 2 || !isText(payload["value"]) {
		return errors.New(`the payload of a variant must be written as {type: "...", value: "..."}, with a text as value`)
	}
	if !isText(payload[keyType]) {
		return errors.New("the type of a payload must be a text")
	}
	if err := checkPayloadType(payload[keyType]); err != nil && extra[extraNotSupported] != err.Error() {
		return err
	}
	return nil
}

// checkPayloadType exists because the SDKs written in Rust refuse a document with another type.
func checkPayloadType(v any) error {
	switch v {
	case "string", "json", "csv", "number":
		return nil
	}
	return fmt.Errorf("the type %q of the payload is not one of string, json, csv and number", v)
}

// usualPercentage tells if every SDK accepts the percentage.
func usualPercentage(f float64) bool { return f >= 0 && f <= 100 && f == math.Trunc(f) }
