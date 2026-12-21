package helper_test

import (
	"net/http"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/helper"
)

func Test_MetricMethodLabel(t *testing.T) {
	tests := []struct {
		method string
		want   string
	}{
		{method: http.MethodGet, want: "GET"},
		{method: http.MethodHead, want: "HEAD"},
		{method: http.MethodPost, want: "POST"},
		{method: http.MethodPut, want: "PUT"},
		{method: http.MethodPatch, want: "PATCH"},
		{method: http.MethodDelete, want: "DELETE"},
		{method: http.MethodConnect, want: "CONNECT"},
		{method: http.MethodOptions, want: "OPTIONS"},
		{method: http.MethodTrace, want: "TRACE"},
		{method: "get", want: "_OTHER"},
		{method: "PROPFIND", want: "_OTHER"},
		{method: "", want: "_OTHER"},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			assert.Equal(t, tt.want, helper.MetricMethodLabel(tt.method))
		})
	}

	t.Run("the label shares no memory with the request line", func(t *testing.T) {
		requestLine := "POST /health?" + strings.Repeat("a", 1024)
		method := requestLine[:len("POST")]
		got := helper.MetricMethodLabel(method)
		assert.Equal(t, "POST", got)
		assert.NotSame(t, unsafe.StringData(method), unsafe.StringData(got))
	})
}
