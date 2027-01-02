package controller_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"go.uber.org/zap"
)

func Test_retriever_refresh_Handler_no_goff(t *testing.T) {
	ctrl := controller.NewForceFlagsRefresh(nil, metric.Metrics{})
	e := echo.New()
	rec := httptest.NewRecorder()

	req := httptest.NewRequest(http.MethodPost, "/admin/v1/retriever/refresh", nil)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	c := e.NewContext(req, rec)
	handlerErr := ctrl.Handler(c)
	require.Error(t, handlerErr)
	assert.Equal(
		t,
		"code=500, message=flagset manager is not initialized",
		handlerErr.Error(),
	)
}

func Test_retriever_refresh_Handler_valid(t *testing.T) {
	// Create config for default mode
	conf := config.Config{
		CommonFlagSet: config.CommonFlagSet{
			Retriever: &retrieverconf.RetrieverConf{
				Kind: retrieverconf.FileRetriever,
				Path: "../../../../testdata/flag-config.yaml",
			},
		},
	}

	flagsetManager, err := service.NewFlagsetManager(&conf, zap.NewNop(), []notifier.Notifier{}, nil, nil)
	require.NoError(t, err, "impossible to create flagset manager")

	// Get the default flagset to check refresh date
	defaultFlagset := flagsetManager.Default()
	previousRefresh := defaultFlagset.GetCacheRefreshDate()

	// Ensure the forced refresh lands on a strictly later timestamp even on
	// platforms with a coarse monotonic clock (Windows timer granularity ~15ms),
	// otherwise the initial load and the forced refresh can share the same instant.
	time.Sleep(50 * time.Millisecond)

	ctrl := controller.NewForceFlagsRefresh(flagsetManager, metric.Metrics{})
	e := echo.New()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/v1/retriever/refresh", nil)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	c := e.NewContext(req, rec)
	handlerErr := ctrl.Handler(c)
	require.NoError(t, handlerErr)

	assert.NotEqual(t, previousRefresh, defaultFlagset.GetCacheRefreshDate())
}
