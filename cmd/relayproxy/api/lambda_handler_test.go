package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"go.uber.org/zap"
)

func TestAwsLambdaHandler_GetAdapter(t *testing.T) {
	type test struct {
		name    string
		mode    string
		request any
	}

	tests := []test{
		{
			name: "APIGatewayV2 event handler",
			mode: "APIGatewayV2",
			request: events.APIGatewayV2HTTPRequest{
				RequestContext: events.APIGatewayV2HTTPRequestContext{
					HTTP: events.APIGatewayV2HTTPRequestContextHTTPDescription{
						Method: "GET",
						Path:   "/health",
					},
				},
				Headers: map[string]string{
					"Content-Type": "application/json",
				},
				Body: "",
			},
		},
		{
			name: "APIGatewayV1 event handler",
			mode: "APIGatewayV1",
			request: events.APIGatewayProxyRequest{
				HTTPMethod: "GET",
				Path:       "/health",
				RequestContext: events.APIGatewayProxyRequestContext{
					Path:       "/health",
					HTTPMethod: "GET",
				},
				Headers: map[string]string{
					"Content-Type": "application/json",
				},
				Body: "",
			},
		},
		{
			name: "ALB event handler",
			mode: "ALB",
			request: events.ALBTargetGroupRequest{
				HTTPMethod: "GET",
				Path:       "/health",
				Headers: map[string]string{
					"Content-Type": "application/json",
				},
				Body: "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			z, err := zap.NewProduction()
			require.NoError(t, err)
			c := &config.Config{
				StartAsAwsLambda: true,
				AwsLambdaAdapter: tt.mode,
				CommonFlagSet: config.CommonFlagSet{
					Retrievers: &[]retrieverconf.RetrieverConf{
						{
							Kind: "file",
							Path: "../../../testdata/flag-config.yaml",
						},
					},
				},
			}
			flagsetManager, err := service.NewFlagsetManager(c, z, []notifier.Notifier{}, nil, nil)
			require.NoError(t, err)
			apiServer := New(c, service.Services{
				MonitoringService: service.NewMonitoring(flagsetManager),
				WebsocketService:  stream.NewWebsocketService(),
				FlagsetManager:    flagsetManager,
				Metrics:           metric.Metrics{},
			}, z)

			reqJSON, err := json.Marshal(tt.request)
			require.NoError(t, err)

			// Create a Lambda handler
			handler := lambda.NewHandler(apiServer.lambdaHandler())

			// Invoke the handler with the mock event
			response, err := handler.Invoke(context.Background(), reqJSON)
			require.NoError(t, err)

			switch strings.ToLower(tt.mode) {
			case "apigatewayv2":
				var res events.APIGatewayV2HTTPResponse
				err = json.Unmarshal(response, &res)
				require.NoError(t, err)
				require.Equal(t, 200, res.StatusCode)
			case "apigatewayv1":
				var res events.APIGatewayProxyResponse
				err = json.Unmarshal(response, &res)
				require.NoError(t, err)
				require.Equal(t, 200, res.StatusCode)
			case "alb":
				var res events.ALBTargetGroupResponse
				err = json.Unmarshal(response, &res)
				require.NoError(t, err)
				require.Equal(t, 200, res.StatusCode)
			default:
				require.Fail(t, "not implemented")
			}
		})
	}
}

func TestAwsLambdaHandler_BasePathSupport(t *testing.T) {
	tests := []struct {
		name         string
		basePath     string
		requestPath  string
		expectedCode int
	}{
		{
			name:         "Health endpoint with /api base path",
			basePath:     "/api",
			requestPath:  "/api/health",
			expectedCode: 200,
		},
		{
			name:         "Health endpoint with /api/feature-flags base path",
			basePath:     "/api/feature-flags",
			requestPath:  "/api/feature-flags/health",
			expectedCode: 200,
		},
		{
			name:         "Info endpoint with base path",
			basePath:     "/dev",
			requestPath:  "/dev/info",
			expectedCode: 200,
		},
		{
			name:         "No base path configured - direct path",
			basePath:     "",
			requestPath:  "/health",
			expectedCode: 200,
		},
		{
			name:         "No base path configured - direct path",
			basePath:     "",
			requestPath:  "/health",
			expectedCode: 200,
		},
	}

	z, err := zap.NewProduction()
	require.NoError(t, err)

	flagsetManager, err := service.NewFlagsetManager(&config.Config{
		CommonFlagSet: config.CommonFlagSet{
			Retrievers: &[]retrieverconf.RetrieverConf{
				{
					Kind: "file",
					Path: "../../../testdata/flag-config.yaml",
				},
			},
		},
	}, z, nil, nil, nil)
	require.NoError(t, err)

	commonServices := service.Services{
		MonitoringService: service.NewMonitoring(flagsetManager),
		WebsocketService:  stream.NewWebsocketService(),
		FlagsetManager:    flagsetManager,
		Metrics:           metric.Metrics{},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &config.Config{
				StartAsAwsLambda:      true,
				AwsLambdaAdapter:      "APIGatewayV2",
				AwsApiGatewayBasePath: tt.basePath,
			}
			apiServer := New(c, commonServices, z)

			request := events.APIGatewayV2HTTPRequest{
				RequestContext: events.APIGatewayV2HTTPRequestContext{
					HTTP: events.APIGatewayV2HTTPRequestContextHTTPDescription{
						Method: "GET",
						Path:   tt.requestPath,
					},
				},
				Headers: map[string]string{
					"Content-Type": "application/json",
				},
				Body: "",
			}

			reqJSON, err := json.Marshal(request)
			require.NoError(t, err)

			// Create a Lambda handler
			handler := lambda.NewHandler(apiServer.lambdaHandler())

			// Invoke the handler with the mock event
			response, err := handler.Invoke(context.Background(), reqJSON)
			require.NoError(t, err)

			var res events.APIGatewayV2HTTPResponse
			err = json.Unmarshal(response, &res)
			require.NoError(t, err)
			require.Equal(t, tt.expectedCode, res.StatusCode)
		})
	}
}

// streamPaths are the routes of the flag change streams.
var streamPaths = []string{"/stream/v1/sse/flag/change", "/stream/v1/ws/flag/change", "/ws/v1/flag/change"}

// TestServer_StreamRoutes checks that the flag change streams are not routed in lambda mode, where a
// response is only sent once the handler has returned.
func TestServer_StreamRoutes(t *testing.T) {
	tests := []struct {
		name       string
		config     *config.Config
		wantRouted bool
	}{
		{name: "http mode", config: &config.Config{}, wantRouted: true},
		{
			name:       "unix socket mode",
			config:     &config.Config{Server: config.Server{Mode: config.ServerModeUnixSocket}},
			wantRouted: true,
		},
		{
			name:   "lambda mode with server.mode",
			config: &config.Config{Server: config.Server{Mode: config.ServerModeLambda}},
		},
		{name: "lambda mode with startAsAwsLambda", config: &config.Config{StartAsAwsLambda: true}},
	}
	z := zap.NewNop()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sseService := stream.NewSSEService()
			defer sseService.Close()
			apiServer := New(tt.config, service.Services{
				WebsocketService: stream.NewWebsocketService(),
				SSEService:       sseService,
			}, z)
			for _, path := range streamPaths {
				_, err := apiServer.apiEcho.Router().Routes().FindByMethodPath(http.MethodGet, path)
				assert.Equal(t, tt.wantRouted, err == nil, "route %s", path)
			}
		})
	}
}

// TestAwsLambdaHandler_StreamRoutesNotServed checks that a stream request answers 404 right away
// with every lambda adapter, instead of holding the function until its timeout.
func TestAwsLambdaHandler_StreamRoutesNotServed(t *testing.T) {
	tests := []struct {
		adapter string
		request func(path string) any
	}{
		{
			adapter: "APIGatewayV1",
			request: func(path string) any {
				return events.APIGatewayProxyRequest{
					HTTPMethod:     http.MethodGet,
					Path:           path,
					RequestContext: events.APIGatewayProxyRequestContext{Path: path, HTTPMethod: http.MethodGet},
				}
			},
		},
		{
			adapter: "APIGatewayV2",
			request: func(path string) any {
				return events.APIGatewayV2HTTPRequest{
					RequestContext: events.APIGatewayV2HTTPRequestContext{
						HTTP: events.APIGatewayV2HTTPRequestContextHTTPDescription{Method: http.MethodGet, Path: path},
					},
				}
			},
		},
		{
			adapter: "ALB",
			request: func(path string) any {
				return events.ALBTargetGroupRequest{HTTPMethod: http.MethodGet, Path: path}
			},
		},
	}
	z := zap.NewNop()
	flagsetManager, err := service.NewFlagsetManager(&config.Config{
		CommonFlagSet: config.CommonFlagSet{
			Retrievers: &[]retrieverconf.RetrieverConf{{Kind: "file", Path: "../../../testdata/flag-config.yaml"}},
		},
	}, z, nil, nil, nil)
	require.NoError(t, err)
	defer flagsetManager.Close()
	sseService := stream.NewSSEService()
	defer sseService.Close()
	services := service.Services{
		MonitoringService: service.NewMonitoring(flagsetManager),
		WebsocketService:  stream.NewWebsocketService(),
		SSEService:        sseService,
		FlagsetManager:    flagsetManager,
	}

	for _, tt := range tests {
		for _, path := range streamPaths {
			t.Run(tt.adapter+" "+path, func(t *testing.T) {
				reqJSON, err := json.Marshal(tt.request(path))
				require.NoError(t, err)
				// The deadline stands for the function timeout: nothing else ends an invocation.
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				conf := &config.Config{Server: config.Server{Mode: config.ServerModeLambda, LambdaAdapter: tt.adapter}}
				apiServer := New(conf, services, z)
				handler := lambda.NewHandler(apiServer.lambdaHandler())
				response, err := handler.Invoke(ctx, reqJSON)
				require.NoError(t, err)
				require.NoError(t, ctx.Err(), "the request was only ended by the function timeout")

				var res struct {
					StatusCode int `json:"statusCode"`
				}
				require.NoError(t, json.Unmarshal(response, &res))
				assert.Equal(t, http.StatusNotFound, res.StatusCode)
			})
		}
	}
}
