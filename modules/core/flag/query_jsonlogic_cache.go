package flag

import (
	"encoding/json"
	"log/slog"
	"math"
	"sync"
	"unicode/utf8"

	"github.com/diegoholiveira/jsonlogic/v3"
	"github.com/thomaspoignant/go-feature-flag/modules/core/utils"
)

// compiledQueryCache memoizes the trimmed form, format and decoded JsonLogic rule per raw query.
// Only evaluation stores entries, so the set is bounded by the evaluated flag config.
var compiledQueryCache sync.Map // map[string]*compiledQuery

type compiledQuery struct {
	trimmed   string
	format    QueryFormat
	jsonLogic *jsonlogic.Rule
}

func getCompiledQuery(raw string) *compiledQuery {
	if v, ok := compiledQueryCache.Load(raw); ok {
		return v.(*compiledQuery)
	}
	trimmed := utils.StrTrim(raw)
	c := &compiledQuery{trimmed: trimmed, format: queryFormatOf(trimmed)}
	if c.format == JSONLogicQueryFormat {
		var rule any
		if json.Unmarshal([]byte(c.trimmed), &rule) == nil {
			c.jsonLogic = prepareJSONLogic(c.trimmed, rule)
		}
	}
	actual, _ := compiledQueryCache.LoadOrStore(raw, c)
	return actual.(*compiledQuery)
}

// prepareJSONLogic returns nil and logs the error when the rule cannot be prepared.
func prepareJSONLogic(query string, rule any) *jsonlogic.Rule {
	prepared, err := jsonlogic.Prepare(rule)
	if err != nil {
		slog.Error("error while preparing the jsonlogic query",
			slog.String("query", query), slog.Any("error", err))
	}
	return prepared
}

// isJSONLogicTruthy treats false, null, "", 0 and [] as falsy, as per the JsonLogic spec.
func isJSONLogicTruthy(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case string:
		return val != ""
	}
	// Other results are checked through JSON like jsonlogic.Apply did, so NaN and ±Inf are falsy.
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	switch string(b) {
	case "false", "null", `""`, "0", "[]":
		return false
	}
	return true
}

const maxJSONDataDepth = 100

// asJSONData returns v as a JSON round trip would, or false when only a real round trip can tell.
func asJSONData(v any, depth int) (any, bool) {
	if depth > maxJSONDataDepth {
		return nil, false
	}
	switch val := v.(type) {
	case nil, bool:
		return val, true
	case string:
		return val, utf8.ValidString(val)
	case float64:
		return val, !math.IsNaN(val) && !math.IsInf(val, 0)
	case int:
		return float64(val), true
	case int64:
		return float64(val), true
	case int32:
		return float64(val), true
	case map[string]any:
		return asJSONDataMap(val, depth)
	case []any:
		return asJSONDataSlice(val, depth)
	}
	return nil, false
}

func asJSONDataMap(val map[string]any, depth int) (any, bool) {
	if val == nil {
		return nil, true
	}
	out := make(map[string]any, len(val))
	for k, e := range val {
		if !utf8.ValidString(k) {
			return nil, false
		}
		d, ok := asJSONData(e, depth+1)
		if !ok {
			return nil, false
		}
		out[k] = d
	}
	return out, true
}

func asJSONDataSlice(val []any, depth int) (any, bool) {
	if val == nil {
		return nil, true
	}
	out := make([]any, len(val))
	for i, e := range val {
		d, ok := asJSONData(e, depth+1)
		if !ok {
			return nil, false
		}
		out[i] = d
	}
	return out, true
}
