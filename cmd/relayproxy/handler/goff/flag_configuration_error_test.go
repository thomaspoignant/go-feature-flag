package controller_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ffclient "github.com/thomaspoignant/go-feature-flag"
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

// startWithoutSource starts a flag set whose flag file does not exist, and returns the flag set, the path of the
// file and a function that calls the endpoint.
func startWithoutSource(t *testing.T) (*ffclient.GoFeatureFlag, string, func() *httptest.ResponseRecorder) {
	t.Helper()
	flagFile := filepath.Join(t.TempDir(), "flags.yaml")
	conf := config.Config{
		CommonFlagSet: config.CommonFlagSet{
			Retriever:               &retrieverconf.RetrieverConf{Kind: retrieverconf.FileRetriever, Path: flagFile},
			StartWithRetrieverError: true,
		},
	}
	flagsetManager, err := service.NewFlagsetManager(&conf, zap.NewNop(), nil, nil, nil)
	require.NoError(t, err)
	t.Cleanup(flagsetManager.Close)
	ctrl := controller.NewAPIFlagConfiguration(flagsetManager, metric.Metrics{})
	return flagsetManager.Default(), flagFile, func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/flag/configuration", strings.NewReader(`{}`))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		assert.NoError(t, ctrl.Handler(echo.New().NewContext(req, rec)))
		return rec
	}
}

// TestFlagConfigurationAPICtrl_Handler_FirstLoad checks that the flag set gives an error until its first
// successful load, and then the date of this load in GMT.
func TestFlagConfigurationAPICtrl_Handler_FirstLoad(t *testing.T) {
	flagset, flagFile, call := startWithoutSource(t)

	rec := call()
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.Empty(t, rec.Header().Get(echo.HeaderLastModified))
	var res map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	assert.Equal(t, controller.FlagConfigErrorRetrievingFlags, res["errorCode"])
	assert.NotContains(t, res, "flags")

	require.NoError(t, os.WriteFile(flagFile, []byte(`{}`), 0o600))
	require.True(t, flagset.ForceRefresh())
	rec = call()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"flags": {}}`, rec.Body.String())

	refreshDate := flagset.GetCacheRefreshDate()
	_, offset := refreshDate.Zone()
	require.NotZero(t, offset, "the refresh date must not be in UTC for this test")
	lastModified := rec.Header().Get(echo.HeaderLastModified)
	got, err := time.Parse(http.TimeFormat, lastModified) // only accepts the GMT suffix
	require.NoError(t, err)
	assert.True(t, got.Equal(refreshDate.Truncate(time.Second)), "%s is not %s", lastModified, refreshDate)
}

// TestFlagConfigurationAPICtrl_Handler_ConcurrentFirstLoad checks that the first successful response has the flags
// when the requests run at the same time as the first load. It fails if the flags are read before the refresh date.
func TestFlagConfigurationAPICtrl_Handler_ConcurrentFirstLoad(t *testing.T) {
	flags, err := os.ReadFile("../../../../testdata/flag-config-parent-flag.yaml")
	require.NoError(t, err)
	deadline := time.Now().Add(30 * time.Second)
	for range 50 {
		flagset, flagFile, call := startWithoutSource(t)
		require.NoError(t, os.WriteFile(flagFile, flags, 0o600))
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				rec := call()
				for rec.Code == http.StatusServiceUnavailable && time.Now().Before(deadline) {
					rec = call()
				}
				assert.Equal(t, http.StatusOK, rec.Code)
				assert.Contains(t, rec.Body.String(), `"child"`)
			})
		}
		assert.True(t, flagset.ForceRefresh())
		wg.Wait()
	}
}

// TestFlagConfigurationAPICtrl_Handler_IncludeParents covers the query parameter in the handler itself,
// the complete behaviour is tested with the API in Test_DependsOn_FlagConfigurationEndpoint.
func TestFlagConfigurationAPICtrl_Handler_IncludeParents(t *testing.T) {
	conf := config.Config{
		CommonFlagSet: config.CommonFlagSet{
			Retriever: &retrieverconf.RetrieverConf{
				Kind: retrieverconf.FileRetriever,
				Path: "../../../../testdata/flag-config-parent-flag.yaml",
			},
		},
	}
	flagsetManager, err := service.NewFlagsetManager(&conf, zap.NewNop(), nil, nil, nil)
	require.NoError(t, err)
	t.Cleanup(flagsetManager.Close)
	ctrl := controller.NewAPIFlagConfiguration(flagsetManager, metric.Metrics{})

	tests := []struct {
		name          string
		query         string
		wantStatus    int
		wantFlags     []string
		wantErrorCode any
	}{
		{name: "no parameter", wantStatus: http.StatusOK, wantFlags: []string{"child"}},
		{name: "true", query: "?includeParents=true", wantStatus: http.StatusOK, wantFlags: []string{"child", "parent"}},
		{
			name:          "not a boolean",
			query:         "?includeParents=abc",
			wantStatus:    http.StatusBadRequest,
			wantErrorCode: controller.FlagConfigErrorInvalidRequest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/flag/configuration"+tt.query,
				strings.NewReader(`{"flags": ["child"]}`))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			require.NoError(t, ctrl.Handler(echo.New().NewContext(req, rec)))

			assert.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			var res struct {
				Flags     map[string]any `json:"flags"`
				ErrorCode any            `json:"errorCode"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
			assert.ElementsMatch(t, tt.wantFlags, slices.Collect(maps.Keys(res.Flags)))
			assert.Equal(t, tt.wantErrorCode, res.ErrorCode)
		})
	}
}
