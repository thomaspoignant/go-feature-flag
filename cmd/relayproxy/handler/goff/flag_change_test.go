package controller_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"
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

func TestPIFlagChange_WithConfigChange(t *testing.T) {
	tests := []struct {
		name   string
		config config.Config
		apiKey string
	}{
		{
			name: "default mode",
			config: config.Config{
				CommonFlagSet: config.CommonFlagSet{
					PollingInterval: 1000,
					Retrievers: &[]retrieverconf.RetrieverConf{
						{
							Kind: "file",
							Path: testdataDir + "/config_flags.yaml",
						},
					},
				},
			},
		},
		{
			name: "flagset mode",
			config: config.Config{
				FlagSets: []config.FlagSet{
					{
						APIKeys: []string{"test"},
						CommonFlagSet: config.CommonFlagSet{
							PollingInterval: 1000,
							Retrievers: &[]retrieverconf.RetrieverConf{
								{
									Kind: "file",
									Path: testdataDir + "/config_flags.yaml",
								},
							},
						},
					},
				},
			},
			apiKey: "test",
		},
	}

	for i := range tests {
		tt := &tests[i]
		t.Run(tt.name, func(t *testing.T) {
			file, err := os.CreateTemp("", "")
			require.NoError(t, err)
			defer func() {
				_ = file.Close()
				_ = os.Remove(file.Name())
			}()

			content, err := os.ReadFile(testdataDir + "/config_flags.yaml")
			require.NoError(t, err)

			errWF := os.WriteFile(file.Name(), content, 0644)
			require.NoError(t, errWF)
			file.Close()

			// Update the config to use the temp file
			if tt.config.Retrievers != nil {
				(*tt.config.Retrievers)[0].Path = file.Name()
			}
			if len(tt.config.FlagSets) > 0 {
				tt.config.FlagSets[0].Retrievers = &[]retrieverconf.RetrieverConf{
					{
						Kind: "file",
						Path: file.Name(),
					},
				}
			}

			flagsetManager, err := service.NewFlagsetManager(&tt.config, zap.NewNop(), []notifier.Notifier{}, nil, nil)
			require.NoError(t, err)
			defer flagsetManager.Close()

			ctrl := controller.NewAPIFlagChange(flagsetManager, metric.Metrics{})

			e := echo.New()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/flag/change", nil)
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			if tt.apiKey != "" {
				req.Header.Set("Authorization", "Bearer "+tt.apiKey)
			}
			c := e.NewContext(req, rec)
			c.SetPath("/v1/flag/change")
			handlerErr := ctrl.Handler(c)
			require.NoError(t, handlerErr)

			want, _ := os.ReadFile(testdataDir + "/flag_change/flag_change_with_config_change.json")
			assert.JSONEq(t, string(want), rec.Body.String())
			assert.Equal(t, http.StatusOK, rec.Code)

			content, err = os.ReadFile(testdataDir + "/config_flags_v2.yaml")
			require.NoError(t, err)

			errWF = os.WriteFile(file.Name(), content, 0644)
			require.NoError(t, errWF)

			want, err = os.ReadFile(testdataDir + "/flag_change/flag_change_with_config_change_v2.json")
			require.NoError(t, err)

			// Wait for the change instead of a fixed time: a poll can be late, or fail and leave the
			// refresh to the next one.
			assert.EventuallyWithT(t, func(collect *assert.CollectT) {
				rec2 := httptest.NewRecorder()
				c2 := e.NewContext(req, rec2)
				c2.SetPath("/v1/flag/change")
				require.NoError(collect, ctrl.Handler(c2))
				assert.JSONEq(collect, string(want), rec2.Body.String())
			}, 10*time.Second, 20*time.Millisecond, "the response should change with the flags")
		})
	}
}

func TestPIFlagChange_WithoutConfigChange(t *testing.T) {
	tests := []struct {
		name   string
		config config.Config
		apiKey string
	}{
		{
			name: "default mode",
			config: config.Config{
				CommonFlagSet: config.CommonFlagSet{
					PollingInterval: 1000,
					Retrievers: &[]retrieverconf.RetrieverConf{
						{
							Kind: "file",
							Path: testdataDir + "/config_flags.yaml",
						},
					},
				},
			},
		},
		{
			name: "flagset mode",
			config: config.Config{
				FlagSets: []config.FlagSet{
					{
						APIKeys: []string{"test"},
						CommonFlagSet: config.CommonFlagSet{
							PollingInterval: 1000,
							Retrievers: &[]retrieverconf.RetrieverConf{
								{
									Kind: "file",
									Path: testdataDir + "/config_flags.yaml",
								},
							},
						},
					},
				},
			},
			apiKey: "test",
		},
	}

	for i := range tests {
		tt := &tests[i]
		t.Run(tt.name, func(t *testing.T) {
			file, err := os.CreateTemp("", "")
			require.NoError(t, err)
			defer func() {
				_ = file.Close()
				_ = os.Remove(file.Name())
			}()

			content, err := os.ReadFile(testdataDir + "/config_flags.yaml")
			require.NoError(t, err)

			errWF := os.WriteFile(file.Name(), content, 0644)
			require.NoError(t, errWF)
			file.Close()

			// Update the config to use the temp file
			if tt.config.Retrievers != nil {
				(*tt.config.Retrievers)[0].Path = file.Name()
			}
			if len(tt.config.FlagSets) > 0 {
				tt.config.FlagSets[0].Retrievers = &[]retrieverconf.RetrieverConf{
					{
						Kind: "file",
						Path: file.Name(),
					},
				}
			}

			flagsetManager, err := service.NewFlagsetManager(&tt.config, zap.NewNop(), []notifier.Notifier{}, nil, nil)
			require.NoError(t, err)
			defer flagsetManager.Close()

			ctrl := controller.NewAPIFlagChange(flagsetManager, metric.Metrics{})

			e := echo.New()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/flag/change", nil)
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			if tt.apiKey != "" {
				req.Header.Set("Authorization", "Bearer "+tt.apiKey)
			}
			c := e.NewContext(req, rec)
			c.SetPath("/v1/flag/change")
			handlerErr := ctrl.Handler(c)
			require.NoError(t, handlerErr)

			want, _ := os.ReadFile(
				testdataDir + "/flag_change/flag_change_without_config_change.json",
			)
			assert.JSONEq(t, string(want), rec.Body.String())
			assert.Equal(t, http.StatusOK, rec.Code)

			time.Sleep(1500 * time.Millisecond)

			rec2 := httptest.NewRecorder()
			c2 := e.NewContext(req, rec2)
			c2.SetPath("/v1/flag/change")
			handlerErr2 := ctrl.Handler(c2)
			require.NoError(t, handlerErr2)
			assert.JSONEq(t, string(want), rec2.Body.String())
		})
	}
}

func TestFlagChangeAPICtrl_Handler_FlagChangeRequestMetric(t *testing.T) {
	const metricName = "gofeatureflag_flag_change_requests_total"
	const want = "# HELP " + metricName + " Counter events for number of flag change api requests.\n" +
		"# TYPE " + metricName + " counter\n" +
		metricName + " 2\n"

	conf := config.Config{
		FlagSets: []config.FlagSet{
			{
				Name: "flagset1",
				CommonFlagSet: config.CommonFlagSet{
					Retriever: &retrieverconf.RetrieverConf{
						Kind: retrieverconf.FileRetriever,
						Path: testdataDir + "/config_flags.yaml",
					},
				},
				APIKeys: []string{"flagset1-api-key"},
			},
		},
	}
	flagsetManager, err := service.NewFlagsetManager(&conf, zap.NewNop(), []notifier.Notifier{}, nil, nil)
	require.NoError(t, err)
	defer flagsetManager.Close()

	tests := []struct {
		name           string
		flagsetManager service.FlagsetManager
		apiKey         string
		wantStatusCode int
	}{
		{
			// the second response is served from the cache of the controller
			name:           "successful requests",
			flagsetManager: flagsetManager,
			apiKey:         "flagset1-api-key",
			wantStatusCode: http.StatusOK,
		},
		{
			name:           "API key not linked to a flagset",
			flagsetManager: flagsetManager,
			apiKey:         "invalid-api-key",
			wantStatusCode: http.StatusBadRequest,
		},
		{
			name:           "flagset manager not initialized",
			flagsetManager: nil,
			wantStatusCode: http.StatusInternalServerError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metrics, err := metric.NewMetrics()
			require.NoError(t, err)
			ctrl := controller.NewAPIFlagChange(tt.flagsetManager, metrics)

			for range 2 {
				req := httptest.NewRequest(http.MethodGet, "/v1/flag/change", nil)
				req.Header.Set(echo.HeaderAuthorization, "Bearer "+tt.apiKey)
				rec := httptest.NewRecorder()

				handlerErr := ctrl.Handler(echo.New().NewContext(req, rec))
				statusCode := rec.Code
				if handlerErr != nil {
					var he *echo.HTTPError
					require.ErrorAs(t, handlerErr, &he)
					statusCode = he.Code
				}
				assert.Equal(t, tt.wantStatusCode, statusCode)
			}

			require.NoError(t, testutil.GatherAndCompare(metrics.Registry, strings.NewReader(want), metricName))
		})
	}
}
