package config

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/v2"
	"go.uber.org/zap"
)

func (c *ConfigLoader) mapEnvVariablesProvider(prefix string, log *zap.Logger) koanf.Provider {
	fileConfig := c.k.Raw()
	return env.ProviderWithValue(prefix, ".", func(key, v string) (string, any) {
		key = strings.TrimPrefix(key, prefix)
		switch {
		case strings.HasPrefix(key, "RETRIEVERS"),
			strings.HasPrefix(key, "NOTIFIER"),
			strings.HasPrefix(key, "NOTIFIERS"),
			strings.HasPrefix(key, "FLAGSETS"),
			strings.HasPrefix(key, "EXPORTERS"):
			configMap := c.k.Raw()
			modifiedConfigMap, err := loadArrayEnv(key, v, configMap)
			if err != nil {
				log.Error(
					"config: error loading array env",
					zap.String("key", key),
					zap.Error(err),
				)
				return key, v
			}
			// Update the global config with the modified configMap
			for configKey, configValue := range modifiedConfigMap {
				_ = c.k.Set(configKey, configValue)
			}
			return key, v
		case strings.HasSuffix(key, "KAFKA_ADDRESSES"),
			strings.HasSuffix(key, "APIKEYS"),
			strings.HasPrefix(key, "AUTHORIZEDKEYS_EVALUATION"),
			strings.HasPrefix(key, "AUTHORIZEDKEYS_ADMIN"):
			return envKeyPath(fileConfig, key), strings.Split(v, ",")
		case key == "OTEL_RESOURCE_ATTRIBUTES":
			c.parseOtelResourceAttributes(v, log)
			return key, v
		default:
			return envKeyPath(fileConfig, key), v
		}
	})
}

// Koanf merges case-sensitive keys. Reuse the spelling in the file at each level.
func envKeyPath(configMap map[string]any, key string) string {
	paths := normalizePaths(key)
	for i, part := range paths {
		paths[i] = existingKey(configMap, part)
		configMap, _ = configMap[paths[i]].(map[string]any)
		if configMap == nil {
			break
		}
	}
	return strings.Join(paths, ".")
}

func existingKey(configMap map[string]any, key string) string {
	if _, ok := configMap[key]; ok {
		return key
	}
	// Prefer a deterministic match if several keys differ only in case.
	match := ""
	for candidate := range configMap {
		if strings.EqualFold(candidate, key) && (match == "" || candidate < match) {
			match = candidate
		}
	}
	if match != "" {
		return match
	}
	return key
}

// Load the ENV Like:RETRIEVERS_0_HEADERS_AUTHORIZATION
func loadArrayEnv(s, v string, configMap map[string]any) (map[string]any, error) {
	paths := normalizePaths(s)
	if len(paths) < 3 {
		return configMap, errors.New("expected an array index and a field name")
	}
	prefixKey := existingKey(configMap, paths[0])

	configArray, ok := configMap[prefixKey].([]any)
	if !ok {
		// Initialize the array if it doesn't exist
		configArray = []any{}
		configMap[prefixKey] = configArray
	}

	index, err := strconv.Atoi(paths[1])
	if err != nil {
		return configMap, err
	}

	if index < 0 {
		return configMap, errors.New("invalid array index")
	}

	configItem := make(map[string]any)
	if index < len(configArray) {
		item, ok := configArray[index].(map[string]any)
		if !ok || item == nil {
			return configMap, errors.New("expected an object at array index")
		}
		configItem = item
	}
	keys := paths[2:]

	if shouldHandleRecursively(paths[0], keys) {
		return handleRecursiveConfig(keys, v, configItem, configArray, index, configMap, prefixKey)
	}

	return handleDirectConfig(keys, v, configItem, configArray, index, configMap, prefixKey)
}

// normalizePaths splits the input string and converts all parts to lowercase
func normalizePaths(s string) []string {
	paths := strings.Split(s, "_")
	for i, str := range paths {
		paths[i] = strings.ToLower(str)
	}
	return paths
}

// shouldHandleRecursively determines if the configuration should be handled recursively
func shouldHandleRecursively(prefixKey string, keys []string) bool {
	if prefixKey != "flagsets" || len(keys) < 1 {
		return false
	}

	recursiveKeys := []string{"retrievers", "notifier", "notifiers", "exporters"}
	return slices.Contains(recursiveKeys, keys[0])
}

// handleRecursiveConfig processes recursive configuration for flagsets
func handleRecursiveConfig(
	keys []string,
	v string,
	configItem map[string]any,
	configArray []any,
	index int,
	configMap map[string]any,
	prefixKey string,
) (map[string]any, error) {
	recursiveKey := strings.Join(keys, "_")
	modifiedNestedConfig, err := loadArrayEnv(recursiveKey, v, configItem)
	if err != nil {
		return configMap, err
	}

	for k, val := range modifiedNestedConfig {
		configItem[k] = val
	}

	return updateConfigArray(configArray, index, configItem, configMap, prefixKey)
}

// handleDirectConfig processes direct configuration assignment
func handleDirectConfig(keys []string,
	v string,
	configItem map[string]any,
	configArray []any,
	index int,
	configMap map[string]any,
	prefixKey string,
) (map[string]any, error) {
	currentMap := configItem

	for _, key := range keys[:len(keys)-1] {
		name := existingKey(currentMap, key)
		next, _ := currentMap[name].(map[string]any)
		if next == nil {
			next = make(map[string]any)
			currentMap[name] = next
		}
		currentMap = next
	}

	lastKey := keys[len(keys)-1]
	currentMap[existingKey(currentMap, lastKey)] = parseValue(lastKey, keys, v)

	return updateConfigArray(configArray, index, configItem, configMap, prefixKey)
}

// parseValue parses the value based on the key type
func parseValue(lastKey string, keys []string, v string) any {
	if isArrayValue(lastKey, keys) {
		return parseArrayValue(v)
	}
	return v
}

// isArrayValue determines if the value should be treated as an array
func isArrayValue(lastKey string, keys []string) bool {
	return (lastKey == "addresses" && len(keys) > 1 && keys[len(keys)-2] == "kafka") ||
		lastKey == "apikeys"
}

// parseArrayValue splits a comma-separated string and trims whitespace
func parseArrayValue(v string) []string {
	split := strings.Split(v, ",")
	for i, item := range split {
		split[i] = strings.TrimSpace(item)
	}
	return split
}

// updateConfigArray updates the configuration array and returns the modified config map
func updateConfigArray(configArray []any, index int, configItem, configMap map[string]any,
	prefixKey string) (map[string]any, error) {
	outRange := index > len(configArray)-1

	if outRange {
		configArray = expandArray(configArray, index)
	}

	configArray[index] = configItem
	configMap[prefixKey] = configArray

	return configMap, nil
}

// expandArray expands the array to accommodate the new index
func expandArray(configArray []any, index int) []any {
	blank := index - len(configArray) + 1
	for i := 0; i < blank; i++ {
		configArray = append(configArray, make(map[string]any))
	}
	return configArray
}

// parseOtelResourceAttributes parses the OTEL_RESOURCE_ATTRIBUTES environment variable
// and sets the attributes in the koanf configuration.
// The expected format is "key1=value1,key2=value2,..."
func (c *ConfigLoader) parseOtelResourceAttributes(attributes string, log *zap.Logger) {
	configMap := c.k.Raw()
	otel, ok := configMap["otel"].(map[string]any)
	if !ok {
		configMap["otel"] = make(map[string]any)
		otel = configMap["otel"].(map[string]any)
	}

	resource, ok := otel["resource"].(map[string]any)
	if !ok {
		otel["resource"] = make(map[string]any)
		resource = otel["resource"].(map[string]any)
	}

	attrs, ok := resource["attributes"].(map[string]any)
	if !ok {
		resource["attributes"] = make(map[string]any)
		attrs = resource["attributes"].(map[string]any)
	}

	for _, attr := range strings.Split(attributes, ",") {
		k, v, found := strings.Cut(attr, "=")
		if !found {
			log.Error("config: error loading OTEL_RESOURCE_ATTRIBUTES - incorrect format",
				zap.String("key", k), zap.String("value", v))
			continue
		}

		attrs[k] = v
	}

	_ = c.k.Set("otel", otel)
}
