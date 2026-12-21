//go:build docker

package controller_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"go.uber.org/zap"
)

func TestPostgreSQLFlagsetEndpoints(t *testing.T) {
	ctx := t.Context()
	db, err := postgres.Run(ctx, "postgres:15-alpine", postgres.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, db)
	require.NoError(t, err)
	uri, err := db.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	conn, err := pgx.Connect(ctx, uri)
	require.NoError(t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `
		CREATE TABLE flags (flag_name TEXT, flagset TEXT, config JSONB);
		INSERT INTO flags VALUES
			('banner', 'default', '{"variations":{"on":true},"defaultRule":{"variation":"on"}}'),
			('preview', 'team-A', '{"variations":{"on":true},"defaultRule":{"variation":"on"}}'),
			('payroll', 'team-B', '{"variations":{"on":true},"defaultRule":{"variation":"on"}}');`)
	require.NoError(t, err)

	common := config.CommonFlagSet{
		Retriever: &retrieverconf.RetrieverConf{Kind: "postgresql", URI: uri, Table: "flags"},
	}
	cfg := &config.Config{FlagSets: []config.FlagSet{
		{Name: "team-A", APIKeys: []string{"key-a"}, CommonFlagSet: common},
		{Name: "team-B", APIKeys: []string{"key-b"}, CommonFlagSet: common},
	}}
	teams, err := service.NewFlagsetManager(cfg, zap.NewNop(), nil, nil, nil)
	require.NoError(t, err)
	defer teams.Close()
	top, err := service.NewFlagsetManager(&config.Config{CommonFlagSet: common}, zap.NewNop(), nil, nil, nil)
	require.NoError(t, err)
	defer top.Close()

	for _, tt := range []struct {
		manager service.FlagsetManager
		key     string
		want    string
	}{
		{teams, "key-a", "preview"},
		{teams, "key-b", "payroll"},
		{top, "", "banner"},
	} {
		t.Run(tt.want, func(t *testing.T) {
			e := echo.New()
			e.POST("/v1/flag/configuration", controller.NewAPIFlagConfiguration(tt.manager, metric.Metrics{}).Handler)
			e.POST("/v1/allflags", controller.NewAllFlags(tt.manager, metric.Metrics{}).Handler)
			for path, body := range map[string]string{
				"/v1/flag/configuration": "{}",
				"/v1/allflags":           `{"user":{"key":"test"}}`,
			} {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
				if tt.key != "" {
					req.Header.Set(echo.HeaderAuthorization, "Bearer "+tt.key)
				}
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, req)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				var response struct {
					Flags map[string]json.RawMessage `json:"flags"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
				assert.Len(t, response.Flags, 1, path)
				require.Contains(t, response.Flags, tt.want, path)
				var flag map[string]any
				require.NoError(t, json.Unmarshal(response.Flags[tt.want], &flag))
				if path == "/v1/allflags" {
					assert.Equal(t, true, flag["value"])
				} else {
					assert.Equal(t, map[string]any{"on": true}, flag["variations"])
				}
			}
		})
	}
}
