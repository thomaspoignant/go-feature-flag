package internal

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewHTTPClient(t *testing.T) {
	transport := http.DefaultTransport.(*http.Transport).Clone()

	client := NewHTTPClient(2*time.Second, transport)

	httpClient, ok := client.(*http.Client)
	require.True(t, ok)
	assert.Equal(t, 2*time.Second, httpClient.Timeout)
	assert.Same(t, transport, httpClient.Transport)
}

func TestNewHTTPClient_WithDefaultTimeout(t *testing.T) {
	client := NewHTTPClient(0, nil)

	httpClient, ok := client.(*http.Client)
	require.True(t, ok)
	assert.Equal(t, 10*time.Second, httpClient.Timeout)
	assert.Nil(t, httpClient.Transport)
}

func TestHTTPError(t *testing.T) {
	require.NoError(t, HTTPError(nil))
	for _, cause := range []error{
		context.Canceled, context.DeadlineExceeded, syscall.ECONNREFUSED, syscall.ECONNRESET, io.EOF, io.ErrUnexpectedEOF,
	} {
		t.Run(cause.Error(), func(t *testing.T) {
			err := HTTPError(&url.Error{Op: "Get", URL: "https://example.com/SECRET", Err: cause})
			require.ErrorIs(t, err, cause)
			require.EqualError(t, err, cause.Error())
		})
	}

	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"timeout", &net.DNSError{Name: "SECRET", IsTimeout: true}, "HTTP request timed out"},
		{"DNS", &net.DNSError{Name: "SECRET"}, "DNS lookup failed"},
		{"TLS", &tls.CertificateVerificationError{Err: errors.New("SECRET")}, "TLS certificate verification failed"},
		{"parse", &url.Error{Op: "parse", URL: "SECRET", Err: errors.New("bad URL")}, "invalid URL"},
		{"unknown", errors.New("SECRET"), "HTTP request failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.EqualError(t, HTTPError(fmt.Errorf("request to SECRET: %w", tt.err)), tt.want)
		})
	}
}

func TestReadHTTPBody(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		body, err := ReadHTTPBody(strings.NewReader("flags"))
		require.NoError(t, err)
		assert.Equal(t, []byte("flags"), body)
	})
	t.Run("discard partial body and omit sensitive details", func(t *testing.T) {
		readErr := fmt.Errorf("reading SECRET: %w", io.ErrUnexpectedEOF)
		body, err := ReadHTTPBody(io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(readErr)))
		assert.Nil(t, body)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.EqualError(t, err, "reading response body: unexpected EOF")
	})
}
