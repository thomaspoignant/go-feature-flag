package helper

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/labstack/echo/v5"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/flagset"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
)

// APIKey extracts the API key from the request headers.
// It checks headers in the following order of precedence:
// 1. X-API-Key header (raw value)
// 2. Authorization header (with "Bearer " prefix removed if present)
// Returns an empty string if no API key is found.
func APIKey(c *echo.Context) string {
	// First, check X-API-Key header (takes precedence)
	if xAPIKey := c.Request().Header.Get(XAPIKeyHeader); xAPIKey != "" {
		return xAPIKey
	}

	// Fall back to Authorization header
	apiKey := c.Request().Header.Get(AuthorizationHeader)
	if len(apiKey) >= len(BearerPrefix) && strings.EqualFold(apiKey[:len(BearerPrefix)], BearerPrefix) {
		return strings.TrimSpace(apiKey[len(BearerPrefix):])
	}
	return apiKey
}

// FlagSet retrieves the flagset for the given API key from the flagset manager
// This layer ensure that the flagset manager is initialized and that the API key is valid
func FlagSet(flagsetManager service.FlagsetManager, apiKey string) (flagset.Client, *echo.HTTPError) {
	if flagsetManager == nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, "flagset manager is not initialized")
	}
	client, err := flagsetManager.FlagSet(apiKey)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "error while getting flagset: "+err.Error())
	}
	return client, nil
}

// FlagKey returns the flagKey path parameter, unescaped.
// When a request path contains escapes that Go would not produce itself (e.g. %3A for ":"),
// the router matches on the raw path and the parameter keeps its escaping.
//
// The key is a copy: the path parameter is a slice of the request line, and the key lives longer than
// the request (metric label, feature events), so it would keep the whole request line in memory.
func FlagKey(c *echo.Context) string {
	key := strings.Clone(c.Param("flagKey"))
	if c.Request().URL.RawPath == "" {
		return key
	}
	if decoded, err := url.PathUnescape(key); err == nil {
		return decoded
	}
	return key
}
