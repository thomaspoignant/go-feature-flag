package controller_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"go.uber.org/zap"
)

// TestFlagConfigurationAPICtrl_Handler_RetrievingFlagsError checks that a flag set that cannot be read
// gives an error, and not a successful response without flags.
func TestFlagConfigurationAPICtrl_Handler_RetrievingFlagsError(t *testing.T) {
	conf := config.Config{
		CommonFlagSet: config.CommonFlagSet{
			Retriever: &retrieverconf.RetrieverConf{
				Kind: retrieverconf.FileRetriever,
				Path: testdataDir + "/configuration_flags.yaml",
			},
		},
	}
	flagsetManager, err := service.NewFlagsetManager(&conf, zap.NewNop(), nil, nil, nil)
	require.NoError(t, err)
	// The flags of a closed flag set cannot be read anymore.
	flagsetManager.Close()
	ctrl := controller.NewAPIFlagConfiguration(flagsetManager, metric.Metrics{})

	tests := []struct {
		name  string
		query string
		body  string
	}{
		{name: "all the flags", body: `{}`},
		{name: "listed flags", body: `{"flags": ["flag1"]}`},
		{name: "listed flags and their parents", query: "?includeParents=true", body: `{"flags": ["flag1"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/flag/configuration"+tt.query, strings.NewReader(tt.body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			require.NoError(t, ctrl.Handler(echo.New().NewContext(req, rec)))

			assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			var res map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
			assert.Equal(t, controller.FlagConfigErrorRetrievingFlags, res["errorCode"])
			assert.NotContains(t, res, "flags")
		})
	}
}
