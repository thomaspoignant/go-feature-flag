package api

import (
	"github.com/labstack/echo-contrib/v5/pprof"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	custommiddleware "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/api/middleware"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	helpermiddleware "github.com/thomaspoignant/go-feature-flag/cmdhelpers/api/middleware"
)

// maxMetricsRequestsInFlight is the number of /metrics requests served at the same time, the ones above
// it get a 503. Each request holds its own copy of the gathered metrics (2 series per flag) until the
// client has read the response, and the endpoint does not require an API key.
const maxMetricsRequestsInFlight = 40

func (s *Server) addMonitoringRoutes() {
	if s.config.EffectiveMonitoringPort(s.zapLog) != 0 {
		s.monitoringEcho = echo.New()
		s.monitoringEcho.HTTPErrorHandler = echo.DefaultHTTPErrorHandler(s.config.IsDebugEnabled())
		s.monitoringEcho.Use(helpermiddleware.ZapLogger(s.zapLog, s.config.IsDebugEnabled()))
		s.monitoringEcho.Use(corsMiddleware())
		s.monitoringEcho.Use(custommiddleware.VersionHeader(custommiddleware.VersionHeaderConfig{
			Skipper: func(_ *echo.Context) bool {
				return s.config.DisableVersionHeader
			},
			RelayProxyConfig: s.config,
		}))
		s.monitoringEcho.Use(middleware.Recover())
		s.initMonitoringEndpoint(s.monitoringEcho)
	} else {
		s.initMonitoringEndpoint(s.apiEcho)
	}
}

// initMonitoringEndpoint initialize the monitoring endpoints and associate them to the correct echo instance.
func (s *Server) initMonitoringEndpoint(echoInstance *echo.Echo) {
	if s.services.Metrics != (metric.Metrics{}) {
		// same handler as echoprometheus.NewHandlerWithConfig, which has no option to limit the requests in flight.
		registry := s.services.Metrics.Registry
		echoInstance.GET("/metrics", echo.WrapHandler(promhttp.InstrumentMetricHandler(registry,
			promhttp.HandlerFor(registry, promhttp.HandlerOpts{
				DisableCompression:  true,
				MaxRequestsInFlight: maxMetricsRequestsInFlight,
			}))))
	}

	// Init controllers
	cHealth := controller.NewHealth(s.services.MonitoringService)
	cInfo := controller.NewInfo(s.services.MonitoringService)

	// health Routes
	echoInstance.GET("/health", cHealth.Handler)
	echoInstance.GET("/info", cInfo.Handler)

	if s.config.IsDebugEnabled() || s.config.EnablePprof {
		pprof.Register(echoInstance)
	}
}
