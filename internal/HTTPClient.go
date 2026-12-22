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
	"syscall"
	"time"
)

var _ HTTPClient = (*http.Client)(nil)

const defaultHTTPTimeout = 10 * time.Second

// HTTPClient is an interface over http.Client to make mock easier.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

func DefaultHTTPClient() HTTPClient {
	return NewHTTPClient(defaultHTTPTimeout, nil)
}

func HTTPClientWithTimeout(timeout time.Duration) HTTPClient {
	return NewHTTPClient(timeout, nil)
}

func NewHTTPClient(timeout time.Duration, transport http.RoundTripper) HTTPClient {
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
}

// HTTPError preserves common failure causes without exposing URLs or transport details.
func HTTPError(err error) error {
	if err == nil {
		return nil
	}
	for _, cause := range []error{
		context.Canceled, context.DeadlineExceeded, syscall.ECONNREFUSED, syscall.ECONNRESET, io.EOF, io.ErrUnexpectedEOF,
	} {
		if errors.Is(err, cause) {
			return cause
		}
	}
	if e, ok := errors.AsType[net.Error](err); ok && e.Timeout() {
		return errors.New("HTTP request timed out")
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return errors.New("DNS lookup failed")
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return errors.New("TLS certificate verification failed")
	}
	if e, ok := errors.AsType[*url.Error](err); ok && e.Op == "parse" {
		return errors.New("invalid URL")
	}
	return errors.New("HTTP request failed")
}

// ReadHTTPBody reads a response without exposing transport details on failure.
func ReadHTTPBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, fmt.Errorf("reading response body: %w", HTTPError(err))
	}
	return data, nil
}
