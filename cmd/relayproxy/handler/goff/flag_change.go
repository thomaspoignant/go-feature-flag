package controller

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v5"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/helper"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/modules/core/utils"
)

type FlagChangeAPICtrl struct {
	flagsetManager service.FlagsetManager
	metrics        metric.Metrics

	// Cache of the responses.
	//
	// Clients poll this endpoint, and building a response means JSON-encoding the whole flag
	// configuration and then every flag on its own. That costs CPU and memory in proportion to the
	// size of the configuration, and each request in flight held its own copy of the encodings.
	// The hashes only change when the flags of a flag set are refreshed, so the response is
	// computed once per refresh and reused until the next one. The refresh date of the flag set
	// (GetCacheRefreshDate) tells whether a cached response is still valid.
	//
	// mu guards responses. It is held while a response is computed, so that only one encoding of
	// the flags is in memory at a time.
	mu sync.Mutex
	// responses holds the last response computed for each flag set, by flag set name. Keying by
	// name keeps the map bounded by the configured flag sets: a flag set recreated by a
	// configuration reload gets a new refresh date, so its old response is never reused.
	responses map[string]cachedFlagChange
}

// cachedFlagChange is a response and the refresh date of the flags it was computed from.
type cachedFlagChange struct {
	refreshDate time.Time
	response    FlagChangeResponse
}

func NewAPIFlagChange(flagsetManager service.FlagsetManager, metrics metric.Metrics) Controller {
	return &FlagChangeAPICtrl{
		flagsetManager: flagsetManager,
		metrics:        metrics,
		responses:      map[string]cachedFlagChange{},
	}
}

type FlagChangeResponse struct {
	Hash  uint32            `json:"hash"`
	Flags map[string]uint32 `json:"flags"`
}

// Handler is the endpoint to poll if you want to know if there is a configuration change in the flags
// @Summary    Endpoint to poll if you want to know if there is a configuration change in the flags
// @Tags GO Feature Flag Evaluation API
// @Description Making a **GET** request to the URL `/v1/flag/change` will give you the hash of the current
// @Description configuration, you can use this hash to know if the configuration has changed.
// @Security    ApiKeyAuth
// @Security    XApiKeyAuth
// @Produce     json
// @Accept      json
// @Param       If-None-Match header string false "The request will be processed only if ETag doesn't match."
// @Success     200  {object} FlagChangeResponse "Success"
// @Success     304 {string} string "Etag: \"117-0193435c612c50d93b798619d9464856263dbf9f\""
// @Failure     500 {object}  modeldocs.HTTPErrorDoc "Internal server error"
// @Router      /v1/flag/change [get]
func (h *FlagChangeAPICtrl) Handler(c *echo.Context) error {
	h.metrics.IncFlagChangeCall()

	apiKey := helper.APIKey(c)
	flagset, httpErr := helper.FlagSet(h.flagsetManager, apiKey)
	if httpErr != nil {
		return httpErr
	}
	flagsetName, err := h.flagsetManager.FlagSetName(apiKey)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "error while getting flagset: "+err.Error())
	}

	response, err := h.flagChange(flagsetName, flagset)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, response)
}

// flagChange returns the hash of all the flags of the flag set and the hash of each flag.
// The hashes only change when the flags are refreshed, so they are computed once per refresh
// instead of once per request.
func (h *FlagChangeAPICtrl) flagChange(
	flagsetName string, flagset *ffclient.GoFeatureFlag,
) (FlagChangeResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	// The refresh date is read before the flags: if they are refreshed in between, the response
	// is computed again on the next request. Without a refresh date (offline), nothing is reused.
	refreshDate := flagset.GetCacheRefreshDate()
	if cached, ok := h.responses[flagsetName]; ok && !refreshDate.IsZero() && cached.refreshDate.Equal(refreshDate) {
		return cached.response, nil
	}

	flags, err := flagset.GetFlagDefinitions()
	if err != nil {
		return FlagChangeResponse{}, err
	}
	res, err := json.Marshal(flags)
	if err != nil {
		return FlagChangeResponse{}, err
	}

	flagHashes := map[string]uint32{}
	for key, flag := range flags {
		jsonFlag, _ := json.Marshal(flag)
		flagHashes[key] = utils.Hash(string(jsonFlag))
	}
	response := FlagChangeResponse{Hash: utils.Hash(string(res)), Flags: flagHashes}
	if !refreshDate.IsZero() {
		h.responses[flagsetName] = cachedFlagChange{refreshDate: refreshDate, response: response}
	}
	return response, nil
}
