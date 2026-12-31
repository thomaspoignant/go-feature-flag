package main

import (
	"context"
	"fmt"
	"log/slog"

	v1 "buf.build/gen/go/open-feature/flagd/protocolbuffers/go/flagd/evaluation/v1"
	v2 "buf.build/gen/go/open-feature/flagd/protocolbuffers/go/flagd/evaluation/v2"
	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"
)

// request is what all the Resolve requests of flagd have in common.
type request interface {
	GetFlagKey() string
	GetContext() *structpb.Struct
}

// value is one typed answer.
type value[T any] struct {
	value    T
	reason   string
	variant  string
	metadata *structpb.Struct
}

// resolve evaluates the flag and checks the type of its value. JSON has one type of number: toType converts it.
func resolve[T any, R any, P interface {
	*R
	request
}](ctx context.Context, b *bridge, req *connect.Request[R], toType func(any) (T, bool)) (value[T], error) {
	msg := P(req.Msg)
	res, err := b.evaluate(ctx, req.Header(), msg.GetFlagKey(), msg.GetContext().AsMap())
	if err != nil {
		return value[T]{}, err
	}
	typed, ok := toType(res.Value)
	if !ok {
		return value[T]{}, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("TYPE_MISMATCH: the value of %q is a %T", msg.GetFlagKey(), res.Value))
	}
	return value[T]{value: typed, reason: reason(res.Reason), variant: res.Variant, metadata: metadata(res.Metadata)}, nil
}

// reason hides the reason STATIC: the flagd providers keep such an answer in a cache that has no user in its key, and
// the bridge may have found the user where the provider does not look.
func reason(r string) string {
	if r == "STATIC" {
		return "DEFAULT"
	}
	return r
}

func metadata(m map[string]any) *structpb.Struct {
	if len(m) == 0 {
		return nil
	}
	s, err := structpb.NewStruct(m)
	if err != nil {
		slog.Warn("the metadata of the flag is ignored", "error", err)
		return nil
	}
	return s
}

func toBool(v any) (bool, bool)     { b, ok := v.(bool); return b, ok }
func toString(v any) (string, bool) { s, ok := v.(string); return s, ok }
func toFloat(v any) (float64, bool) { f, ok := v.(float64); return f, ok }

func toInt(v any) (int64, bool) {
	f, ok := v.(float64)
	return int64(f), ok && f == float64(int64(f))
}

func toObject(v any) (*structpb.Struct, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	s, err := structpb.NewStruct(m)
	return s, err == nil
}

func eventData(data map[string]any) *structpb.Struct {
	s, _ := structpb.NewStruct(data) // only strings and maps
	return s
}

type serviceV1 struct{ *bridge }

func (s *serviceV1) ResolveAll(
	ctx context.Context, req *connect.Request[v1.ResolveAllRequest],
) (*connect.Response[v1.ResolveAllResponse], error) {
	results, err := s.evaluateAll(ctx, req.Header(), req.Msg.GetContext().AsMap())
	if err != nil {
		return nil, err
	}
	flags := make(map[string]*v1.AnyFlag, len(results))
	for _, r := range results {
		if r.ErrorCode != "" {
			continue
		}
		f := &v1.AnyFlag{Reason: reason(r.Reason), Variant: r.Variant, Metadata: metadata(r.Metadata)}
		switch v := r.Value.(type) {
		case bool:
			f.Value = &v1.AnyFlag_BoolValue{BoolValue: v}
		case string:
			f.Value = &v1.AnyFlag_StringValue{StringValue: v}
		case float64:
			f.Value = &v1.AnyFlag_DoubleValue{DoubleValue: v}
		case map[string]any:
			object, _ := toObject(v)
			f.Value = &v1.AnyFlag_ObjectValue{ObjectValue: object}
		}
		flags[r.Key] = f
	}
	return connect.NewResponse(&v1.ResolveAllResponse{Flags: flags}), nil
}

func (s *serviceV1) ResolveBoolean(
	ctx context.Context, req *connect.Request[v1.ResolveBooleanRequest],
) (*connect.Response[v1.ResolveBooleanResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toBool)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ResolveBooleanResponse{
		Value: v.value, Reason: v.reason, Variant: v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV1) ResolveString(
	ctx context.Context, req *connect.Request[v1.ResolveStringRequest],
) (*connect.Response[v1.ResolveStringResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toString)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ResolveStringResponse{
		Value: v.value, Reason: v.reason, Variant: v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV1) ResolveFloat(
	ctx context.Context, req *connect.Request[v1.ResolveFloatRequest],
) (*connect.Response[v1.ResolveFloatResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toFloat)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ResolveFloatResponse{
		Value: v.value, Reason: v.reason, Variant: v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV1) ResolveInt(
	ctx context.Context, req *connect.Request[v1.ResolveIntRequest],
) (*connect.Response[v1.ResolveIntResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toInt)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ResolveIntResponse{
		Value: v.value, Reason: v.reason, Variant: v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV1) ResolveObject(
	ctx context.Context, req *connect.Request[v1.ResolveObjectRequest],
) (*connect.Response[v1.ResolveObjectResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toObject)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ResolveObjectResponse{
		Value: v.value, Reason: v.reason, Variant: v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV1) EventStream(
	ctx context.Context, _ *connect.Request[v1.EventStreamRequest], stream *connect.ServerStream[v1.EventStreamResponse],
) error {
	return s.stream(ctx, func(event string, data map[string]any) error {
		return stream.Send(&v1.EventStreamResponse{Type: event, Data: eventData(data)})
	})
}

type serviceV2 struct{ *bridge }

func (s *serviceV2) ResolveBoolean(
	ctx context.Context, req *connect.Request[v2.ResolveBooleanRequest],
) (*connect.Response[v2.ResolveBooleanResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toBool)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v2.ResolveBooleanResponse{
		Value: &v.value, Reason: v.reason, Variant: &v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV2) ResolveString(
	ctx context.Context, req *connect.Request[v2.ResolveStringRequest],
) (*connect.Response[v2.ResolveStringResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toString)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v2.ResolveStringResponse{
		Value: &v.value, Reason: v.reason, Variant: &v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV2) ResolveFloat(
	ctx context.Context, req *connect.Request[v2.ResolveFloatRequest],
) (*connect.Response[v2.ResolveFloatResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toFloat)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v2.ResolveFloatResponse{
		Value: &v.value, Reason: v.reason, Variant: &v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV2) ResolveInt(
	ctx context.Context, req *connect.Request[v2.ResolveIntRequest],
) (*connect.Response[v2.ResolveIntResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toInt)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v2.ResolveIntResponse{
		Value: &v.value, Reason: v.reason, Variant: &v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV2) ResolveObject(
	ctx context.Context, req *connect.Request[v2.ResolveObjectRequest],
) (*connect.Response[v2.ResolveObjectResponse], error) {
	v, err := resolve(ctx, s.bridge, req, toObject)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v2.ResolveObjectResponse{
		Value: v.value, Reason: v.reason, Variant: &v.variant, Metadata: v.metadata,
	}), nil
}

func (s *serviceV2) EventStream(
	ctx context.Context, _ *connect.Request[v2.EventStreamRequest], stream *connect.ServerStream[v2.EventStreamResponse],
) error {
	return s.stream(ctx, func(event string, data map[string]any) error {
		return stream.Send(&v2.EventStreamResponse{Type: event, Data: eventData(data)})
	})
}
