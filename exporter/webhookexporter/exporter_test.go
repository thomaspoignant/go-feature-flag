package webhookexporter

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/exporter"
	"github.com/thomaspoignant/go-feature-flag/testutils"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
)

func TestWebhook_IsBulk(t *testing.T) {
	exporter := Exporter{}
	assert.True(t, exporter.IsBulk(), "DeprecatedExporterV1 is a bulk exporter")
}

func TestWebhook_Export(t *testing.T) {
	logger := &fflog.FFLogger{LeveledLogger: slog.Default()}
	type fields struct {
		EndpointURL string
		Secret      string
		Meta        map[string]string
		httpClient  testutils.HTTPClientMock
		Headers     map[string][]string
	}
	type args struct {
		logger        *fflog.FFLogger
		featureEvents []exporter.ExportableEvent
	}
	type expected struct {
		bodyFilePath string
		signHeader   string
		headers      map[string][]string
	}
	tests := []struct {
		name     string
		fields   fields
		args     args
		wantErr  bool
		expected expected
	}{
		{
			name: "Invalid EndpointURL",
			fields: fields{
				EndpointURL: " http://invalid.com",
			},
			wantErr: true,
		},
		{
			name: "valid without signature",
			fields: fields{
				EndpointURL: "http://valid.com/webhook",
				httpClient:  testutils.HTTPClientMock{StatusCode: 200, ForceError: false},
				Meta:        map[string]string{"hostname": "hostname"},
			},
			args: args{
				logger: logger,
				featureEvents: []exporter.ExportableEvent{
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
						Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
					},
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "EFGH", CreationDate: 1617970701, Key: "random-key",
						Variation: "Default", Value: "YO2", Default: false, Version: "127", Source: "SERVER",
					},
				},
			},
			expected: expected{
				bodyFilePath: "./testdata/valid_without_signature.json",
				signHeader:   "",
			},
			wantErr: false,
		},
		{
			name: "valid with signature",
			fields: fields{
				EndpointURL: "http://valid.com/webhook",
				httpClient:  testutils.HTTPClientMock{StatusCode: 200, ForceError: false},
				Meta:        map[string]string{"hostname": "hostname"},
				Secret:      "secret",
			},
			args: args{
				logger: logger,
				featureEvents: []exporter.ExportableEvent{
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
						Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
					},
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "EFGH", CreationDate: 1617970701, Key: "random-key",
						Variation: "Default", Value: "YO2", Default: false, Version: "127", Source: "SERVER",
					},
				},
			},
			expected: expected{
				bodyFilePath: "./testdata/valid_with_signature.json",
				signHeader:   "sha256=f1f9766836d4e513035986c035ee9f091b895709be47a802b5840467007e1ec0",
			},
			wantErr: false,
		},
		{
			name: "http error while calling webhook",
			fields: fields{
				EndpointURL: "http://valid.com/webhook",
				httpClient:  testutils.HTTPClientMock{StatusCode: 400, ForceError: false},
				Meta:        map[string]string{"hostname": "hostname"},
				Secret:      "secret",
			},
			args: args{
				logger: logger,
				featureEvents: []exporter.ExportableEvent{
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
						Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
					},
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "EFGH", CreationDate: 1617970701, Key: "random-key",
						Variation: "Default", Value: "YO2", Default: false, Source: "SERVER",
					},
				},
			},
			wantErr: true,
		},
		{
			name: "error in the during the Do call",
			fields: fields{
				EndpointURL: "http://valid.com/webhook",
				httpClient:  testutils.HTTPClientMock{StatusCode: 200, ForceError: true},
				Meta:        map[string]string{"hostname": "hostname"},
				Secret:      "secret",
			},
			args: args{
				logger: logger,
				featureEvents: []exporter.ExportableEvent{
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
						Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
					},
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "EFGH", CreationDate: 1617970701, Key: "random-key",
						Variation: "Default", Value: "YO2", Default: false, Source: "SERVER",
					},
				},
			},
			wantErr: true,
		},
		{
			name: "expect exporter to send custom headers",
			fields: fields{
				EndpointURL: "http://valid.com/webhook",
				httpClient:  testutils.HTTPClientMock{StatusCode: 200, ForceError: false},
				Meta:        map[string]string{"hostname": "hostname"},
				Headers:     map[string][]string{"Authorization": {"Bearer auth_token"}},
			},
			args: args{
				logger: logger,
				featureEvents: []exporter.ExportableEvent{
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
						Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
					},
					exporter.FeatureEvent{
						Kind: "feature", ContextKind: "anonymousUser", UserKey: "EFGH", CreationDate: 1617970701, Key: "random-key",
						Variation: "Default", Value: "YO2", Default: false, Version: "127", Source: "SERVER",
					},
				},
			},
			expected: expected{
				bodyFilePath: "./testdata/valid_without_signature.json",
				signHeader:   "",
				headers: map[string][]string{
					"Authorization": {"Bearer auth_token"},
					"Content-Type":  {"application/json"}},
			},
			wantErr: false,
		},
		{
			// The relay proxy passes the maps of its configuration and compares them on every
			// reload: adding the hostname or the signature to them made every reload look like a
			// configuration change.
			name: "leaves the caller's meta and headers unchanged",
			fields: fields{
				EndpointURL: "http://valid.com/webhook",
				Secret:      "secret",
				httpClient:  testutils.HTTPClientMock{StatusCode: 200, ForceError: false},
				Meta:        map[string]string{"env": "prod"},
				Headers:     map[string][]string{"Authorization": {"Bearer auth_token"}},
			},
			args: args{
				logger: logger,
				featureEvents: []exporter.ExportableEvent{
					exporter.FeatureEvent{Kind: "feature", UserKey: "ABCD", Key: "random-key", Source: "SERVER"},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			callerMeta, callerHeaders := maps.Clone(tt.fields.Meta), maps.Clone(tt.fields.Headers)
			f := &Exporter{
				EndpointURL: tt.fields.EndpointURL,
				Secret:      tt.fields.Secret,
				Meta:        tt.fields.Meta,
				httpClient:  &tt.fields.httpClient,
				Headers:     tt.fields.Headers,
			}
			err := f.Export(context.Background(), tt.args.logger, tt.args.featureEvents)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, callerMeta, tt.fields.Meta, "the caller's meta must not change")
			assert.Equal(t, callerHeaders, tt.fields.Headers, "the caller's headers must not change")
			if tt.fields.Secret != "" {
				assert.NotEmpty(t, tt.fields.httpClient.Signature, "the request is still signed")
			}
			if tt.expected.bodyFilePath != "" {
				c, err := os.ReadFile(tt.expected.bodyFilePath)
				require.NoError(t, err)
				assert.JSONEq(t, string(c), tt.fields.httpClient.Body)
			}

			if tt.expected.signHeader != "" {
				assert.Equal(t, tt.expected.signHeader, tt.fields.httpClient.Signature)
			}

			if tt.expected.headers != nil {
				assert.Equal(t, tt.expected.headers, tt.fields.httpClient.Headers)
			}
		})
	}
}

func TestWebhook_Export_impossibleToParse(t *testing.T) {
	f := &Exporter{
		EndpointURL: " http://invalid.com/",
	}

	err := f.Export(
		context.Background(),
		&fflog.FFLogger{LeveledLogger: slog.Default()},
		[]exporter.ExportableEvent{},
	)
	require.EqualError(t, err, "error while calling the webhook, invalid EndpointURL")
}

func TestWebhook_Export_errorWithoutEndpointURL(t *testing.T) {
	f := &Exporter{
		EndpointURL: "https://webhook.example/hook?token=SECRET",
		httpClient:  &http.Client{Transport: testutils.FailingRoundTripper{}},
	}

	err := f.Export(
		context.Background(),
		&fflog.FFLogger{LeveledLogger: slog.Default()},
		[]exporter.ExportableEvent{},
	)
	require.EqualError(t, err, "error while calling the webhook: "+syscall.ECONNREFUSED.Error())
}
