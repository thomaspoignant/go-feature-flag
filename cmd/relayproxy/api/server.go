package api

import (
	"net/http"
	"sync"

	echootel "github.com/labstack/echo-otel/v5"
	echoprometheus "github.com/labstack/echo-prometheus"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/prometheus/client_golang/prometheus"
	custommiddleware "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/api/middleware"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/api/opentelemetry"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/manifest"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/ofrep"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/helper"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	helpermiddleware "github.com/thomaspoignant/go-feature-flag/cmdhelpers/api/middleware"
	"go.uber.org/zap"
)

type AuthMiddlewareType = string

const (
	UserAuth  AuthMiddlewareType = "USER"
	AdminAuth AuthMiddlewareType = "ADMIN"
)

// New is used to create a new instance of the API server
func New(config *config.Config,
	services service.Services,
	zapLog *zap.Logger,
) Server {
	stopRequested := make(chan struct{})
	s := Server{
		config:        config,
		services:      services,
		zapLog:        zapLog,
		otelService:   opentelemetry.NewOtelService(),
		stopRequested: stopRequested,
		stop:          sync.OnceFunc(func() { close(stopRequested) }),
		stopped:       make(chan struct{}),
	}
	s.apiEcho = echo.New()
	s.initRoutes()
	return s
}

// Server is the struct that represents the API server
type Server struct {
	config         *config.Config
	apiEcho        *echo.Echo
	monitoringEcho *echo.Echo
	services       service.Services
	zapLog         *zap.Logger
	otelService    opentelemetry.OtelService

	// stopRequested is closed (once, by stop) when Stop is called, to gracefully shut down
	// the servers started by StartWithContext.
	stopRequested chan struct{}
	stop          func()
	// stopped is closed when StartWithContext returns.
	stopped chan struct{}
}

// initRoutes initialize the API endpoints that contain business logic and specificity for the relay proxy
func (s *Server) initRoutes() {
	s.apiEcho.HTTPErrorHandler = echo.DefaultHTTPErrorHandler(s.config.IsDebugEnabled())
	s.apiEcho.Use(echootel.NewMiddlewareWithConfig(echootel.Config{
		ServerName: "go-feature-flag",
		// Tracing the reception of traces would create traces forever if they come back to the relay proxy.
		Skipper: func(c *echo.Context) bool { return c.Request().URL.Path == guardTracesPath },
	}))
	s.apiEcho.Use(helpermiddleware.ZapLogger(s.zapLog, s.config.IsDebugEnabled()))
	s.apiEcho.Use(middleware.BodyDumpWithConfig(middleware.BodyDumpConfig{
		Skipper: bodyDumpSkipper(s.zapLog),
		Handler: bodyDumpHandler(s.zapLog),
	}))
	if s.services.Metrics != (metric.Metrics{}) {
		s.apiEcho.Use(echoprometheus.NewMiddlewareWithConfig(echoprometheus.MiddlewareConfig{
			Subsystem:  metric.GOFFSubSystem,
			Registerer: s.services.Metrics.Registry,
			// A series is never deleted and these metrics are recorded for every request, so a label
			// cannot take a value chosen by the client: the requests matching no route share the same
			// url, the Host header is not reported and the non-standard methods share the same value.
			DoNotUseRequestPathFor404: true,
			LabelFuncs: map[string]echoprometheus.LabelValueFunc{
				"host":   func(_ *echo.Context, _ error) string { return "" },
				"method": func(c *echo.Context, _ error) string { return helper.MetricMethodLabel(c.Request().Method) },
			},
			HistogramOptsFunc: func(opts prometheus.HistogramOpts) prometheus.HistogramOpts {
				// Enable native histograms for all middleware histograms
				// This provides higher-fidelity latency distributions while preserving
				// classic histogram buckets for backward compatibility.
				opts.NativeHistogramBucketFactor = 1.1
				opts.NativeHistogramMaxBucketNumber = 160
				return opts
			},
		}))
	}
	s.apiEcho.Use(corsMiddleware())

	s.apiEcho.Use(custommiddleware.VersionHeader(custommiddleware.VersionHeaderConfig{
		Skipper: func(_ *echo.Context) bool {
			return s.config.DisableVersionHeader
		},
		RelayProxyConfig: s.config,
	}))

	s.apiEcho.Use(middleware.Recover())

	// Init controllers
	cAllFlags := controller.NewAllFlags(s.services.FlagsetManager, s.services.Metrics)
	cFlagEval := controller.NewFlagEval(s.services.FlagsetManager, s.services.Metrics)
	cFlagEvalOFREP := ofrep.NewOFREPEvaluate(
		s.services.FlagsetManager,
		s.services.Metrics,
		s.config.OfrepEventStream,
	)
	cManifest := manifest.NewManifest(s.services.FlagsetManager, s.services.Metrics, s.zapLog)
	cEvalDataCollector := controller.NewCollectEvalData(
		s.services.FlagsetManager,
		s.services.Metrics,
		s.zapLog,
	)
	cRetrieverRefresh := controller.NewForceFlagsRefresh(
		s.services.FlagsetManager,
		s.services.Metrics,
	)
	cValidateFlags := controller.NewValidateFlags(
		s.config.Version, s.services.Metrics, s.config.Endpoints.ValidateFlags)
	cFlagChangeAPI := controller.NewAPIFlagChange(
		s.services.FlagsetManager,
		s.services.Metrics,
	)
	cFlagConfiguration := controller.NewAPIFlagConfiguration(
		s.services.FlagsetManager,
		s.services.Metrics,
	)

	// Init routes
	userAuth := s.getAuthMiddleware(UserAuth)
	adminAuth := s.getAuthMiddleware(AdminAuth)
	s.addGOFFRoutes(cAllFlags, cFlagEval, cEvalDataCollector, cFlagChangeAPI, cFlagConfiguration, userAuth)
	s.addOFREPRoutes(cFlagEvalOFREP, userAuth)
	// In lambda mode a response is only sent once the handler has returned, which a stream never does.
	if s.config.ServerMode(nil) != config.ServerModeLambda {
		s.addStreamRoutes()
	}
	s.addMonitoringRoutes()
	s.addAdminRoutes(cRetrieverRefresh, cValidateFlags, adminAuth)
	s.addManifestRoutes(cManifest, userAuth)
	s.addGuardRoutes(userAuth, adminAuth)
}

// corsMiddleware allows any origin and answers every preflight with a fixed list of methods.
// AllowMethods is set explicitly because, when left empty, echo v5 answers the preflight with
// the methods registered on the route, which would change the CORS contract of the relay proxy.
// ETag is exposed so browser clients (e.g. the OFREP web provider) can send If-None-Match.
func corsMiddleware() echo.MiddlewareFunc {
	return middleware.CORSWithConfig(middleware.CORSConfig{
		AllowOrigins: []string{"*"},
		AllowMethods: []string{
			http.MethodGet, http.MethodHead, http.MethodPut,
			http.MethodPatch, http.MethodPost, http.MethodDelete,
		},
		ExposeHeaders: []string{"ETag"},
	})
}

func (s *Server) getAuthMiddleware(middlewareType AuthMiddlewareType) echo.MiddlewareFunc {
	switch middlewareType {
	case AdminAuth:
		return custommiddleware.KeyAuthExtended(custommiddleware.KeyAuthExtendedConfig{
			Validator: func(_ *echo.Context, key string, _ middleware.ExtractorSource) (bool, error) {
				return s.config.APIKeysAdminExists(key), nil
			},
			ErrorHandler: custommiddleware.AuthMiddlewareErrHandler,
		})
	default:
		return custommiddleware.KeyAuthExtended(custommiddleware.KeyAuthExtendedConfig{
			Validator: func(_ *echo.Context, key string, _ middleware.ExtractorSource) (bool, error) {
				return s.config.APIKeyExists(key), nil
			},
			ErrorHandler: custommiddleware.AuthMiddlewareErrHandler,
			Skipper: func(_ *echo.Context) bool {
				return !s.config.IsAuthenticationEnabled()
			},
		})
	}
}
