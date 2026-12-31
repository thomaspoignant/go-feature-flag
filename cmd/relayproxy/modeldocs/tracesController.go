package modeldocs

// FakeTracesController is the documentation for the endpoint that receives the OpenTelemetry traces
// @Summary     Receive the OpenTelemetry traces compared by the guarded rollouts
// @Tags        Monitoring
// @Description Receives the traces of your services with OTLP/HTTP, in protobuf or in JSON, compressed with gzip or not.
// @Description They are only used to compare the variations of the guarded rollouts, nothing is stored or forwarded.
// @Description This endpoint is only available when `guard.traces.enabled` is set to `true`.
// @Security     ApiKeyAuth
// @Accept       json
// @Accept       application/x-protobuf
// @Produce      json
// @Produce      application/x-protobuf
// @Param        data body object true "OTLP ExportTraceServiceRequest"
// @Success      200  {object} object "Success"
// @Failure      400  "The body cannot be read"
// @Failure      401  {object} modeldocs.HTTPErrorDoc "Unauthorized"
// @Failure      413  "The body is larger than 8 MiB"
// @Failure      415  "The Content-Type is not supported"
// @Failure      503  "Too many requests, retry later"
// @Router       /v1/traces [post]
func FakeTracesController() {
	// This is a fake controller, the endpoint is served by the guarded rollouts.
}
