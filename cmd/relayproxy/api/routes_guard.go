package api

import (
	"github.com/labstack/echo/v5"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
)

// guardTracesPath receives OTLP/HTTP traces. It is the path every OpenTelemetry exporter uses by default.
const guardTracesPath = "/v1/traces"

func (s *Server) addGuardRoutes(userAuth, adminAuth echo.MiddlewareFunc) {
	if s.services.Guard == nil {
		return
	}
	s.apiEcho.GET("/admin/v1/guard/releases", controller.NewGuardReleases(s.services.Guard).Handler, adminAuth)
	if h := s.services.Guard.TracesHandler(); h != nil {
		s.apiEcho.POST(guardTracesPath, echo.WrapHandler(h), userAuth)
	}
}
