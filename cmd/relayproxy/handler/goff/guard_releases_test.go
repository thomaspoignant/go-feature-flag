package controller_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	guardcontroller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/controller"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
)

type guardStatuses []guardcontroller.Status

func (s guardStatuses) Statuses() []guardcontroller.Status { return s }

func TestNewGuardReleases_Handler(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name     string
		statuses guardStatuses
		want     string
	}{
		{name: "no release", statuses: guardStatuses{}, want: `{"releases":[]}`},
		{
			name: "a release and an invalid one",
			statuses: guardStatuses{
				{
					Flagset: "default", Flag: "new-checkout", From: "old", To: "new", Waiting: "observing the step",
					State: engine.State{
						Status: engine.StatusRamping, Step: 1, Percentage: 5, Started: since, Since: since, Reason: "no harm",
					},
					Evidence: []engine.Evidence{{
						Metric: "errors", Kind: engine.KindErrors, Detail: "failures", Since: since, OneIn: 2,
						Counts: engine.Counts{ControlTotal: 95, ControlBad: 1, TreatmentTotal: 5, TreatmentBad: 1},
					}},
				},
				{Flagset: "default", Flag: "other", Rule: "beta", From: "a", To: "b", Error: "invalid guardedRollout"},
			},
			want: `{"releases":[
				{"flagset":"default","flag":"new-checkout","from":"old","to":"new","waiting":"observing the step",
				 "state":{"status":"ramping","step":1,"percentage":5,"started":"2026-01-02T03:04:05Z",
				          "since":"2026-01-02T03:04:05Z","reason":"no harm"},
				 "evidence":[{"metric":"errors","kind":"errors","detail":"failures","since":"2026-01-02T03:04:05Z","oneIn":2,
				              "counts":{"controlTotal":95,"controlBad":1,"treatmentTotal":5,"treatmentBad":1}}]},
				{"flagset":"default","flag":"other","rule":"beta","from":"a","to":"b","error":"invalid guardedRollout",
				 "state":{"status":"","step":0,"percentage":0,"started":"0001-01-01T00:00:00Z",
				          "since":"0001-01-01T00:00:00Z","reason":""}}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/guard/releases", nil)
			require.NoError(t, controller.NewGuardReleases(tt.statuses).Handler(echo.New().NewContext(req, rec)))
			assert.Equal(t, http.StatusOK, rec.Code)
			assert.JSONEq(t, tt.want, rec.Body.String())
		})
	}
}
