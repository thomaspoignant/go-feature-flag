package controller_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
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
			assert.NoError(t, err)
			defer func() {
				_ = file.Close()
				_ = os.Remove(file.Name())
			}()

			content, err := os.ReadFile(testdataDir + "/config_flags.yaml")
			assert.NoError(t, err)

			errWF := os.WriteFile(file.Name(), content, 0644)
			assert.NoError(t, errWF)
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
			assert.NoError(t, err)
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
			assert.NoError(t, handlerErr)

			want, _ := os.ReadFile(testdataDir + "/flag_change/flag_change_with_config_change.json")
			assert.JSONEq(t, string(want), rec.Body.String())
			assert.Equal(t, http.StatusOK, rec.Code)

			content, err = os.ReadFile(testdataDir + "/config_flags_v2.yaml")
			assert.NoError(t, err)

			errWF = os.WriteFile(file.Name(), content, 0644)
			assert.NoError(t, errWF)

			// Wait for the change instead of a fixed time: if a poll is slow or fails, the flags are
			// only refreshed by the next one.
			assert.Eventually(t, func() bool {
				rec2 := httptest.NewRecorder()
				c2 := e.NewContext(req, rec2)
				c2.SetPath("/v1/flag/change")
				return ctrl.Handler(c2) == nil && rec2.Body.String() != rec.Body.String()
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
			assert.NoError(t, err)
			defer func() {
				_ = file.Close()
				_ = os.Remove(file.Name())
			}()

			content, err := os.ReadFile(testdataDir + "/config_flags.yaml")
			assert.NoError(t, err)

			errWF := os.WriteFile(file.Name(), content, 0644)
			assert.NoError(t, errWF)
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
			assert.NoError(t, err)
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
			assert.NoError(t, handlerErr)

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
			assert.NoError(t, handlerErr2)
			assert.JSONEq(t, string(want), rec2.Body.String())
		})
	}
}
