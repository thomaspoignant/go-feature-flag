package source

import (
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	contentJSON     = "application/json"
	contentProtobuf = "application/x-protobuf"

	// maxDecoding is how many requests are read at the same time, the others wait for at most queueTimeout.
	maxDecoding  = 4
	queueTimeout = time.Second
	readTimeout  = 10 * time.Second
)

var errTooBig = errors.New("the request is too big")

// traceID identifies a trace.
type traceID [16]byte

// span is what the releases need to know about a span.
type span struct {
	trace         traceID
	name, service string
	// root has no parent, entry is the first span of a service.
	root, entry bool
	failed      bool
	duration    float64 // seconds
	events      []string
	evaluations []evaluation
	user        identity
}

// evaluation is a flag evaluation recorded by the OpenTelemetry hook of OpenFeature.
type evaluation struct {
	flag, variant string
	user          identity
}

// identity is a user, and how sure we are that it is the one the flag was evaluated for: the lowest rank wins.
type identity struct {
	id   string
	rank int
}

// userAttributes are ordered by rank.
var userAttributes = []string{"feature_flag.context.id", "enduser.id", "user.id", "session.id"}

// The error codes that are the fault of the server: UNKNOWN, DEADLINE_EXCEEDED, UNIMPLEMENTED, INTERNAL, UNAVAILABLE
// and DATA_LOSS.
var rpcFailures = []string{"2", "4", "12", "13", "14", "15",
	"UNKNOWN", "DEADLINE_EXCEEDED", "UNIMPLEMENTED", "INTERNAL", "UNAVAILABLE", "DATA_LOSS"}

// serveHTTP receives the traces, it is the OTLP/HTTP endpoint POST /v1/traces.
func (t *Traces) serveHTTP(flagset string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "POST is expected", http.StatusMethodNotAllowed)
		return
	}
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != contentJSON && contentType != contentProtobuf {
		http.Error(w, "unsupported Content-Type", http.StatusUnsupportedMediaType)
		return
	}
	select {
	case t.decoding <- struct{}{}:
		defer func() { <-t.decoding }()
	case <-r.Context().Done():
		return
	case <-time.After(queueTimeout):
		w.Header().Set("Retry-After", "1")
		http.Error(w, "too many requests", http.StatusServiceUnavailable)
		return
	}
	// A slow client must not keep its place. Not every ResponseWriter supports it, which is fine.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(readTimeout))
	body, err := t.read(w, r)
	if err != nil {
		status := http.StatusBadRequest
		if tooBig := (*http.MaxBytesError)(nil); errors.Is(err, errTooBig) || errors.As(err, &tooBig) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, "the body cannot be read", status)
		return
	}
	if receivers := t.receivers(flagset); len(receivers) > 0 {
		spans, err := decode(body, contentType)
		if err != nil {
			http.Error(w, "invalid traces", http.StatusBadRequest)
			return
		}
		for _, s := range receivers {
			s.add(t.opts.Now(), spans)
		}
	}
	w.Header().Set("Content-Type", contentType)
	if contentType == contentJSON {
		_, _ = w.Write([]byte("{}"))
	}
}

func (t *Traces) read(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	var body io.Reader = http.MaxBytesReader(w, r.Body, t.opts.MaxBody)
	switch r.Header.Get("Content-Encoding") {
	case "gzip":
		zip, err := gzip.NewReader(body)
		if err != nil {
			return nil, err
		}
		body = zip
	case "", "identity":
	default:
		return nil, errors.New("unsupported Content-Encoding")
	}
	content, err := io.ReadAll(io.LimitReader(body, t.opts.MaxBody+1))
	if err == nil && int64(len(content)) > t.opts.MaxBody {
		return nil, errTooBig
	}
	return content, err
}

// decode reads an ExportTraceServiceRequest, which has the same format as TracesData.
func decode(body []byte, contentType string) ([]span, error) {
	var data tracepb.TracesData
	var err error
	if contentType == contentJSON {
		err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, &data)
	} else {
		err = proto.Unmarshal(body, &data)
	}
	if err != nil {
		return nil, err
	}
	var out []span
	for _, resource := range data.GetResourceSpans() {
		service := attribute(resource.GetResource().GetAttributes(), "service.name")
		for _, scope := range resource.GetScopeSpans() {
			for _, s := range scope.GetSpans() {
				if id, ok := toTraceID(s.GetTraceId()); ok {
					out = append(out, toSpan(id, service, s))
				}
			}
		}
	}
	return out, nil
}

// toTraceID also accepts the ids of OTLP/JSON: they are written in hexadecimal, but protojson read them as base64.
func toTraceID(raw []byte) (traceID, bool) {
	if len(raw) == base64.StdEncoding.DecodedLen(2*len(traceID{})) {
		decoded, err := hex.DecodeString(base64.StdEncoding.EncodeToString(raw))
		if err != nil {
			return traceID{}, false
		}
		raw = decoded
	}
	if len(raw) != len(traceID{}) {
		return traceID{}, false
	}
	id := traceID(raw)
	return id, id != traceID{}
}

func toSpan(id traceID, service string, s *tracepb.Span) span {
	attributes := s.GetAttributes()
	out := span{trace: id, name: s.GetName(), service: service, root: isRoot(s), failed: failed(s),
		user: user(attributes, 1)} // the context id of a span may be the one of another flag, see evaluate
	out.entry = out.root || remoteParent(s) ||
		s.GetKind() == tracepb.Span_SPAN_KIND_SERVER || s.GetKind() == tracepb.Span_SPAN_KIND_CONSUMER
	if s.GetEndTimeUnixNano() > s.GetStartTimeUnixNano() {
		out.duration = float64(s.GetEndTimeUnixNano()-s.GetStartTimeUnixNano()) / float64(time.Second)
	}
	out.evaluate(attributes)
	for _, e := range s.GetEvents() {
		out.events = append(out.events, e.GetName())
		out.evaluate(e.GetAttributes())
	}
	return out
}

func (s *span) evaluate(attributes []*commonpb.KeyValue) {
	flag := attribute(attributes, "feature_flag.key")
	variant := attribute(attributes, "feature_flag.result.variant")
	if variant == "" {
		variant = attribute(attributes, "feature_flag.variant")
	}
	if flag != "" && variant != "" {
		s.evaluations = append(s.evaluations, evaluation{flag: flag, variant: variant, user: user(attributes, 0)})
	}
}

func isRoot(s *tracepb.Span) bool {
	parent := s.GetParentSpanId()
	if len(parent) == base64.StdEncoding.DecodedLen(16) { // hexadecimal read as base64, see toTraceID
		return base64.StdEncoding.EncodeToString(parent) == strings.Repeat("0", 16)
	}
	return !slices.ContainsFunc(parent, func(b byte) bool { return b != 0 })
}

func remoteParent(s *tracepb.Span) bool {
	const remote = uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_HAS_IS_REMOTE_MASK |
		tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_IS_REMOTE_MASK)
	return s.GetFlags()&remote == remote
}

func failed(s *tracepb.Span) bool {
	if s.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR {
		return true
	}
	for _, a := range s.GetAttributes() {
		switch a.GetKey() {
		case "http.response.status_code", "http.status_code":
			if code, err := strconv.Atoi(text(a.GetValue())); err == nil && code >= http.StatusInternalServerError {
				return true
			}
		case "rpc.grpc.status_code", "rpc.response.status_code":
			if slices.Contains(rpcFailures, text(a.GetValue())) {
				return true
			}
		}
	}
	return false
}

// user finds the user in the attributes, from is the first rank to consider. An empty id is a missing one.
func user(attributes []*commonpb.KeyValue, from int) identity {
	for i, key := range userAttributes[from:] {
		if id := attribute(attributes, key); id != "" {
			return identity{id: id, rank: from + i}
		}
	}
	return identity{rank: len(userAttributes)}
}

func attribute(attributes []*commonpb.KeyValue, key string) string {
	for _, a := range attributes {
		if a.GetKey() == key {
			return text(a.GetValue())
		}
	}
	return ""
}

func text(v *commonpb.AnyValue) string {
	switch v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return v.GetStringValue()
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(v.GetIntValue(), 10)
	}
	return ""
}
