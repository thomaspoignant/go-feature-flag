package api

import (
	"net/http"

	"github.com/labstack/echo/v5"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/helper"
)

// guardTracesPath receives OTLP/HTTP traces. It is the path every OpenTelemetry exporter uses by default.
const guardTracesPath = "/v1/traces"

func (s *Server) addGuardRoutes(userAuth, adminAuth echo.MiddlewareFunc) {
	if s.services.Guard == nil {
		return
	}
	s.apiEcho.GET("/admin/v1/guard/releases", controller.NewGuardReleases(s.services.Guard).Handler, adminAuth)
	if s.services.Guard.ReceivesTraces() {
		s.apiEcho.POST(guardTracesPath, s.receiveTraces, userAuth)
	}
}

// receiveTraces gives the traces to the releases of the flagset of the API key only: the same flag can exist in several
// flagsets.
func (s *Server) receiveTraces(c *echo.Context) error {
	flagset, err := s.services.FlagsetManager.FlagSetName(helper.APIKey(c))
	if err != nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "no flagset for this API key")
	}
	s.services.Guard.TracesHandler(flagset).ServeHTTP(c.Response(), c.Request())
	return nil
}
