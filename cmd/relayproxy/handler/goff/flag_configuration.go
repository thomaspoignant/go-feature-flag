package controller

import (
	"fmt"
	"maps"
	"net/http"

	"github.com/labstack/echo/v5"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/helper"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/configfile"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

type FlagConfigurationAPICtrl struct {
	flagsetManager service.FlagsetManager
	metrics        metric.Metrics
}

func NewAPIFlagConfiguration(flagsetManager service.FlagsetManager, metrics metric.Metrics) Controller {
	return &FlagConfigurationAPICtrl{
		flagsetManager: flagsetManager,
		metrics:        metrics,
	}
}

type FlagConfigurationRequest struct {
	Flags []string `json:"flags"`
}

type FlagConfigurationError = string

const (
	FlagConfigErrorInvalidRequest  FlagConfigurationError = "INVALID_REQUEST"
	FlagConfigErrorRetrievingFlags FlagConfigurationError = "RETRIEVING_FLAGS_ERROR"
)

// FlagConfigurationResponse is the body of the successful responses and of the errors.
// Flags uses omitzero and not omitempty: a successful response without any flag must contain "flags": {},
// because the providers reject a missing or null field, and the errors must not contain the field (nil map).
type FlagConfigurationResponse struct {
	Flags                       map[string]flag.Flag `json:"flags,omitzero"`
	EvaluationContextEnrichment map[string]any       `json:"evaluationContextEnrichment,omitempty"`
	ErrorCode                   string               `json:"errorCode,omitempty"`
	ErrorDetails                string               `json:"errorDetails,omitempty"`
}

// Handler is the endpoint to poll if you want to get the configuration of the flags.
// @Summary    Endpoint to poll if you want to get the configuration of the flags.
// @Tags GO Feature Flag Evaluation API
// @Description Making a **POST** request to the URL `/v1/flag/configuration` will give you the list of
// @Description the flags to use them for local evaluation in your provider.
// @Description
// @Description If the API key is not linked to a flag set, the body of the 400 only contains a `message` field.
// @Security    ApiKeyAuth
// @Security    XApiKeyAuth
// @Produce     json
// @Accept      json
// @Param 		data body FlagConfigurationRequest false "List of flags to get the configuration from."
// @Param       includeParents query bool false "Also return the direct parents of the listed flags."
// @Param       If-None-Match header string false "The request will be processed only if ETag doesn't match."
// @Success     200  {object} FlagConfigurationResponse "Success"
// @Success     304 {string} string "Etag: \"117-0193435c612c50d93b798619d9464856263dbf9f\""
// @Failure     400 {object}  FlagConfigurationResponse "Invalid request, or API key not linked to a flag set"
// @Failure     500 {object}  modeldocs.HTTPErrorDoc "Internal server error"
// @Failure     503 {object}  FlagConfigurationResponse "The flag configuration has not been loaded yet"
// @Router      /v1/flag/configuration [post]
func (h *FlagConfigurationAPICtrl) Handler(c *echo.Context) error {
	h.metrics.IncFlagConfigurationCall()

	tracer := otel.GetTracerProvider().Tracer(configfile.OtelTracerName)
	_, span := tracer.Start(c.Request().Context(), "flagConfiguration")
	defer span.End()

	reqBody := new(FlagConfigurationRequest)
	if err := c.Bind(reqBody); err != nil {
		return c.JSON(
			http.StatusBadRequest,
			FlagConfigurationResponse{
				ErrorCode:    FlagConfigErrorInvalidRequest,
				ErrorDetails: fmt.Sprintf("impossible to read request body: %s", err),
			},
		)
	}

	// Bind ignores the query parameters of a POST request, so includeParents is read separately.
	includeParents, err := echo.QueryParamOr(c, "includeParents", false)
	if err != nil {
		return c.JSON(
			http.StatusBadRequest,
			FlagConfigurationResponse{
				ErrorCode:    FlagConfigErrorInvalidRequest,
				ErrorDetails: "includeParents must be a boolean (true or false)",
			},
		)
	}

	flagset, httpErr := helper.FlagSet(h.flagsetManager, helper.APIKey(c))
	if httpErr != nil {
		return httpErr
	}

	// The refresh date is zero until the first successful load, from a retriever or from the persisted file.
	// It is read before the flags: once it is set, the flags always come from a loaded configuration.
	refreshDate := flagset.GetCacheRefreshDate()
	if refreshDate.IsZero() {
		return c.JSON(http.StatusServiceUnavailable, FlagConfigurationResponse{
			ErrorCode:    FlagConfigErrorRetrievingFlags,
			ErrorDetails: "the flag configuration has not been loaded yet",
		})
	}

	flags, err := flagsForConfiguration(flagset, reqBody.Flags, includeParents)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, FlagConfigurationResponse{
			ErrorCode:    FlagConfigErrorRetrievingFlags,
			ErrorDetails: fmt.Sprintf("impossible to retrieve flag configuration: %s", err),
		})
	}

	span.SetAttributes(attribute.Int("flagConfiguration.configurationSize", len(flags)))
	c.Response().Header().Set(echo.HeaderLastModified, refreshDate.UTC().Format(http.TimeFormat))
	return c.JSON(
		http.StatusOK,
		FlagConfigurationResponse{
			EvaluationContextEnrichment: flagset.GetEvaluationContextEnrichment(),
			Flags:                       flags,
		},
	)
}

// flagsForConfiguration returns every flag when flagKeys is empty.
// Otherwise it returns the listed flags, plus their direct parents when includeParents is true.
func flagsForConfiguration(
	flagset *ffclient.GoFeatureFlag,
	flagKeys []string,
	includeParents bool,
) (map[string]flag.Flag, error) {
	if len(flagKeys) == 0 {
		return flagset.GetFlagDefinitions()
	}

	flagsWithParents, err := flagset.GetListOfFlagsForEvaluation(flagKeys)
	if err != nil {
		return nil, err
	}

	flags := make(map[string]flag.Flag, len(flagsWithParents))
	for key, current := range flagsWithParents {
		flags[key] = current.Flag
		if includeParents {
			maps.Copy(flags, current.Parents)
		}
	}
	return flags, nil
}
