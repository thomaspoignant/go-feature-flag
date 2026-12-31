package controller

import (
	"net/http"

	"github.com/labstack/echo/v5"
	guardcontroller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/controller"
)

// GuardStatuses gives the state of the guarded rollouts.
type GuardStatuses interface {
	Statuses() []guardcontroller.Status
}

type guardReleases struct{ guard GuardStatuses }

type guardReleasesResponse struct {
	Releases []guardcontroller.Status `json:"releases"`
}

// NewGuardReleases initializes the controller for the /admin/v1/guard/releases endpoint.
func NewGuardReleases(g GuardStatuses) Controller { return &guardReleases{guard: g} }

// Handler returns the guarded rollouts with the evidence of each decision.
// @Summary      Guarded rollouts, their current step and the evidence of each decision.
// @Tags Admin API to manage GO Feature Flag
// @Description  Lists the guarded rollouts watched by this relay proxy: the percentage served, what they are waiting for
// @Description  and the numbers each decision was made from.
// @Security     ApiKeyAuth
// @Produce      json
// @Success      200  {object} guardReleasesResponse "Success"
// @Failure      401 {object} modeldocs.HTTPErrorDoc "Unauthorized"
// @Router       /admin/v1/guard/releases [get]
func (h *guardReleases) Handler(c *echo.Context) error {
	return c.JSON(http.StatusOK, guardReleasesResponse{Releases: h.guard.Statuses()})
}
