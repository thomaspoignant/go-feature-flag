package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	middleware2 "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/api/middleware"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
)

func TestStreamAuthorizer(t *testing.T) {
	tests := []struct {
		name  string
		keys  config.APIKeys
		query string
		want  int
	}{
		{
			name:  "valid apiKey",
			keys:  config.APIKeys{Evaluation: []string{"valid-api-key", ""}},
			query: "?apiKey=valid-api-key",
			want:  http.StatusOK,
		},
		{
			name:  "invalid apiKey",
			keys:  config.APIKeys{Evaluation: []string{"valid-api-key"}},
			query: "?apiKey=invalid-api-key",
			want:  http.StatusUnauthorized,
		},
		{
			name: "missing apiKey with only a blank evaluation key",
			keys: config.APIKeys{Evaluation: []string{""}},
			want: http.StatusUnauthorized,
		},
		{
			name: "missing apiKey with an empty admin key",
			keys: config.APIKeys{Evaluation: []string{"valid-api-key"}, Admin: []string{""}},
			want: http.StatusUnauthorized,
		},
		{
			name:  "whitespace apiKey with a blank admin key",
			keys:  config.APIKeys{Evaluation: []string{"valid-api-key"}, Admin: []string{" "}},
			query: "?apiKey=%20",
			want:  http.StatusUnauthorized,
		},
		{
			name: "admin keys alone leave evaluation open",
			keys: config.APIKeys{Admin: []string{"admin-key"}},
			want: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/stream"+tt.query, nil)
			rec := httptest.NewRecorder()
			conf := &config.Config{AuthorizedKeys: tt.keys}
			conf.ForceReloadAPIKeys()
			handler := middleware2.StreamAuthorizer(conf)(func(c *echo.Context) error {
				return c.String(http.StatusOK, "Authorized")
			})
			if err := handler(e.NewContext(req, rec)); err != nil {
				assert.Equal(t, tt.want, echo.StatusCode(err))
			} else {
				assert.Equal(t, tt.want, rec.Code)
			}
		})
	}
}
