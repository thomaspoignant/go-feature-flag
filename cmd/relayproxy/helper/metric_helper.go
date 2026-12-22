package helper

import "net/http"

// metricMethods are the values the method label of the HTTP metrics can take.
var metricMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
	http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace,
}

// MetricMethodLabel returns the value of the method label of the HTTP metrics.
// Any token is a valid HTTP method, so every non-standard method is reported as _OTHER (the value
// OpenTelemetry uses for an unknown method).
// It returns one of metricMethods rather than the method it receives, which is a slice of the request
// line: the label lives as long as its series and would keep the whole request line in memory.
func MetricMethodLabel(method string) string {
	for _, m := range metricMethods {
		if m == method {
			return m
		}
	}
	return "_OTHER"
}
