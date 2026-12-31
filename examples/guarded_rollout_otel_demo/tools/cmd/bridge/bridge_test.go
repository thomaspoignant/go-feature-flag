package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"buf.build/gen/go/open-feature/flagd/connectrpc/go/flagd/evaluation/v2/evaluationv2connect"
	v2 "buf.build/gen/go/open-feature/flagd/protocolbuffers/go/flagd/evaluation/v2"
	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/protobuf/types/known/structpb"
)

// TestResolveFloat checks which targeting key the relay proxy receives, and how its answers reach a flagd client.
func TestResolveFloat(t *testing.T) {
	const traceparent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	tests := []struct {
		name       string
		header     map[string]string
		contextKey string
		status     int
		answer     string
		wantKey    string // a prefix
		wantValue  float64
		wantCode   connect.Code
	}{
		{
			name:       "the user of the baggage goes before the key of the service",
			header:     map[string]string{"baggage": "session.id=s1,enduser.id=u1", "traceparent": traceparent},
			contextKey: "order-1", status: 200, answer: `{"value":0.5,"variant":"half","reason":"SPLIT"}`,
			wantKey: "u1", wantValue: 0.5,
		},
		{
			name:       "the key of the service without baggage",
			contextKey: "order-1", status: 200, answer: `{"value":0,"variant":"off"}`, wantKey: "order-1",
		},
		{
			name:   "the trace without a user",
			header: map[string]string{"traceparent": traceparent}, status: 200, answer: `{"value":1}`,
			wantKey: "0af7651916cd43dd8448eb211c80319c", wantValue: 1,
		},
		{name: "nothing", status: 200, answer: `{"value":1}`, wantKey: "no-user-", wantValue: 1},
		{
			name: "unknown flag", contextKey: "u1", status: 404, answer: `{"errorCode":"FLAG_NOT_FOUND"}`,
			wantKey: "u1", wantCode: connect.CodeNotFound,
		},
		{
			name: "wrong type", contextKey: "u1", status: 200, answer: `{"value":"text"}`,
			wantKey: "u1", wantCode: connect.CodeInvalidArgument,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotKey string
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Context map[string]any `json:"context"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				gotKey, _ = body.Context["targetingKey"].(string)
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.answer))
			}))
			defer relay.Close()
			b := newBridge(relay.URL, strings.Split(defaultKeySources, ","), noop.NewTracerProvider().Tracer(""))
			mux := http.NewServeMux()
			mux.Handle(evaluationv2connect.NewServiceHandler(&serviceV2{b}))
			server := httptest.NewServer(mux)
			defer server.Close()

			evalCtx, err := structpb.NewStruct(map[string]any{"targetingKey": tt.contextKey})
			if err != nil {
				t.Fatal(err)
			}
			req := connect.NewRequest(&v2.ResolveFloatRequest{FlagKey: "f", Context: evalCtx})
			for k, v := range tt.header {
				req.Header().Set(k, v)
			}
			resp, err := evaluationv2connect.NewServiceClient(server.Client(), server.URL).
				ResolveFloat(context.Background(), req)
			if !strings.HasPrefix(gotKey, tt.wantKey) {
				t.Errorf("targeting key = %q, want %q", gotKey, tt.wantKey)
			}
			if tt.wantCode != 0 {
				if connect.CodeOf(err) != tt.wantCode {
					t.Errorf("error = %v, want the code %v", err, tt.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if resp.Msg.GetValue() != tt.wantValue {
				t.Errorf("value = %v, want %v", resp.Msg.GetValue(), tt.wantValue)
			}
		})
	}
}
