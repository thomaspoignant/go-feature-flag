package source_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/source"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

const flagKey = "checkout"

type sp = tracepb.Span

func attrs(kv ...any) []*commonpb.KeyValue {
	var out []*commonpb.KeyValue
	for i := 0; i < len(kv); i += 2 {
		v := &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{}}
		switch x := kv[i+1].(type) {
		case string:
			v.Value = &commonpb.AnyValue_StringValue{StringValue: x}
		case int:
			v.Value = &commonpb.AnyValue_IntValue{IntValue: int64(x)}
		}
		out = append(out, &commonpb.KeyValue{Key: kv[i].(string), Value: v})
	}
	return out
}

func event(name string, kv ...any) *tracepb.Span_Event {
	return &tracepb.Span_Event{Name: name, Attributes: attrs(kv...)}
}

// evaluated is the event of the OpenTelemetry hook of OpenFeature.
func evaluated(variant, user string) *tracepb.Span_Event {
	return event("feature_flag.evaluation", "feature_flag.key", flagKey,
		"feature_flag.result.variant", variant, "feature_flag.context.id", user)
}

func root(events ...*tracepb.Span_Event) *sp {
	return &sp{Name: "GET /", StartTimeUnixNano: 1, EndTimeUnixNano: 1 + 50e6, Events: events}
}

func child(s *sp) *sp { s.ParentSpanId = []byte("12345678"); return s }

func id(n int) []byte { return binary.BigEndian.AppendUint64(make([]byte, 8), uint64(n)) }

func export(service string, trace int, spans ...*sp) *tracepb.ResourceSpans {
	for _, s := range spans {
		s.TraceId = id(trace)
	}
	return &tracepb.ResourceSpans{Resource: &resourcepb.Resource{Attributes: attrs("service.name", service)},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}}}
}

// bench is a receiver with a clock.
type bench struct {
	t      *testing.T
	mu     sync.Mutex
	now    time.Time
	traces *source.Traces
	source guard.Source
}

func newBench(t *testing.T, opts source.TracesOptions, metrics ...plan.Metric) *bench {
	b := &bench{t: t, now: time.Unix(1000, 0)}
	opts.Now = func() time.Time { b.mu.Lock(); defer b.mu.Unlock(); return b.now }
	b.traces = source.NewTraces(opts)
	b.source = b.traces.Source("", flagKey, plan.GuardedRollout{From: "a", To: "b", Metrics: metrics})
	t.Cleanup(b.source.Close)
	assert.Empty(t, b.poll(0).Samples, "the first poll opens the period")
	return b
}

func (b *bench) send(all ...*tracepb.ResourceSpans) {
	body, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: all})
	require.NoError(b.t, err)
	require.Equal(b.t, http.StatusOK, post(b.traces, "application/x-protobuf", "", body).Code)
}

func (b *bench) poll(after time.Duration) engine.Observation {
	b.mu.Lock()
	b.now = b.now.Add(after)
	now := b.now
	b.mu.Unlock()
	o, err := b.source.Poll(context.Background(), now)
	require.NoError(b.t, err)
	return o
}

func post(t *source.Traces, contentType, encoding string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("Content-Encoding", encoding)
	w := httptest.NewRecorder()
	t.Handler("").ServeHTTP(w, r)
	return w
}

func metricOf(kind engine.Kind, t plan.Traces) plan.Metric {
	return plan.Metric{Name: "m", Type: kind, Traces: &t}
}

func arms(ct, cb, tt, tb float64) engine.Sample {
	return engine.Sample{Control: engine.Arm{Total: ct, Bad: cb}, Treatment: engine.Arm{Total: tt, Bad: tb}}
}

func TestTraces_Attribution(t *testing.T) {
	isError := &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	both := func(ec, et, rc, rt float64) [2]engine.Exposures {
		return [2]engine.Exposures{{Control: ec, Treatment: et}, {Control: rc, Treatment: rt}}
	}
	tests := []struct {
		name   string
		metric plan.Metric
		spans  []*tracepb.ResourceSpans
		wait   time.Duration
		want   engine.Sample
		counts [2]engine.Exposures // exposures, reports
	}{
		{"both variations", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("web", 1, root(evaluated("a", "u1"))), export("web", 2, root(evaluated("b", "u2")))},
			2 * time.Second, arms(1, 0, 1, 0), both(1, 1, 1, 1)},
		{"an error in a service that ignores the flag, before the evaluation", metricOf(engine.KindErrors, plan.Traces{}),
			[]*tracepb.ResourceSpans{export("db", 1, child(&sp{Status: isError})), export("web", 1, root(evaluated("b", "u")))},
			2 * time.Second, arms(0, 0, 1, 1), both(0, 1, 0, 1)},
		{"legacy attributes on a span", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("api", 1, child(&sp{Attributes: attrs("feature_flag.key", flagKey, "feature_flag.variant", "b")})),
			export("web", 1, &sp{Attributes: attrs("http.status_code", 503)})},
			2 * time.Second, arms(0, 0, 1, 1), both(0, 1, 0, 1)},
		{"rpc error", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("web", 1, root(evaluated("a", "u")), child(&sp{Attributes: attrs("rpc.grpc.status_code", 14)}))},
			2 * time.Second, arms(1, 1, 0, 0), both(1, 0, 1, 0)},
		{"not the fault of the server", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("web", 1, root(evaluated("a", "u")), child(&sp{Attributes: attrs("rpc.grpc.status_code", 5,
				"http.response.status_code", "404", "http.status_code", true)}))},
			2 * time.Second, arms(1, 0, 0, 0), both(1, 0, 1, 0)},
		{"other flag, other variation, no variation", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("web", 1, root(event("feature_flag", "feature_flag.key", "other", "feature_flag.variant", "a"))),
			export("web", 2, root(evaluated("c", "u"))), export("web", 3, root()),
			export("web", 4, root(event("feature_flag", "feature_flag.key", flagKey)))},
			2 * time.Second, arms(0, 0, 0, 0), both(0, 0, 0, 0)},
		{"several variations in a trace", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("web", 1, root(evaluated("a", "u"), evaluated("b", "u")))},
			2 * time.Second, arms(0, 0, 0, 0), both(0, 0, 0, 0)},
		{"not quiet yet", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("web", 1, root(evaluated("a", "u")))}, time.Second, arms(0, 0, 0, 0), both(0, 0, 0, 0)},
		{"hung request", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("web", 1, child(root(evaluated("b", "u"))))}, 31 * time.Second, arms(0, 0, 0, 0), both(0, 1, 0, 0)},
		{"failed without root", metricOf(engine.KindErrors, plan.Traces{}), []*tracepb.ResourceSpans{
			export("web", 1, child(&sp{Status: isError, Events: []*tracepb.Span_Event{evaluated("b", "u")}}))},
			31 * time.Second, arms(0, 0, 1, 1), both(0, 1, 0, 1)},
		{"chosen span", metricOf(engine.KindErrors, plan.Traces{Span: "pay"}), []*tracepb.ResourceSpans{
			export("web", 1, child(&sp{Name: "pay"}), child(&sp{Name: "x", Status: isError}), root(evaluated("a", "u"))),
			export("web", 2, child(&sp{Name: "pay", Status: isError}), child(root(evaluated("b", "v"))))},
			2 * time.Second, arms(1, 0, 1, 1), both(1, 1, 1, 1)},
		{"chosen service", metricOf(engine.KindErrors, plan.Traces{Service: "api"}), []*tracepb.ResourceSpans{
			export("web", 1, root(evaluated("a", "u")), child(&sp{Status: isError})),
			export("api", 1, child(&sp{Kind: tracepb.Span_SPAN_KIND_SERVER})),
			export("api", 2, child(&sp{Flags: 0x301, Status: isError, Events: []*tracepb.Span_Event{evaluated("b", "v")}}))},
			2 * time.Second, arms(1, 0, 1, 1), both(1, 1, 1, 1)},
		{"conversions", metricOf(engine.KindConversion, plan.Traces{Converted: "order"}), []*tracepb.ResourceSpans{
			export("web", 1, root(evaluated("a", "u"))), export("web", 2, root(evaluated("a", "u"), event("order"))),
			export("web", 3, root(evaluated("b", "u")), child(&sp{Name: "order"}))},
			2 * time.Second, arms(2, 1, 1, 1), both(2, 1, 2, 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBench(t, source.TracesOptions{}, tt.metric, plan.Metric{Name: "prometheus"})
			for _, s := range tt.spans { // one batch per service
				b.send(s)
			}
			o := b.poll(tt.wait)
			o.Samples["m"] = withoutUsers(o.Samples["m"])
			assert.Equal(t, map[string]engine.Sample{"m": tt.want}, o.Samples)
			assert.Equal(t, tt.counts, [2]engine.Exposures{*o.Exposures, *o.Reports})

			b.send(tt.spans...) // the exporters retry
			if tt.wait == 2*time.Second {
				assert.Equal(t, engine.Exposures{}, *b.poll(tt.wait).Exposures, "a trace is counted once")
			}
		})
	}
}

// withoutUsers leaves the arms, see TestTraces_Users.
func withoutUsers(s engine.Sample) engine.Sample {
	s.Users = nil
	return s
}

func TestTraces_PerUser(t *testing.T) {
	b := newBench(t, source.TracesOptions{}, metricOf(engine.KindErrors, plan.Traces{}),
		plan.Metric{Name: "latency", Type: engine.KindLatency, Traces: &plan.Traces{}})
	next := 0
	request := func(status int, user ...any) {
		next++
		r := root(event("feature_flag", append(user, "feature_flag.key", flagKey, "feature_flag.variant", "b")...))
		r.Attributes = attrs("http.response.status_code", status)
		b.send(export("web", next, r))
	}
	tests := []struct {
		name            string
		after           time.Duration
		do              func()
		total, bad      float64
		timed, reported float64
	}{
		{"fails", 0, func() { request(500, "enduser.id", "u") }, 1, 1, 1, 1},
		{"not counted twice", 0, func() { request(500, "enduser.id", "u"); request(200, "enduser.id", "u") }, 0, 0, 0, 2},
		{"another user", 0, func() { request(200, "user.id", "v"); request(200, "user.id", "v") }, 2, 0, 1, 2},
		{"timed again", 16 * time.Second, func() { request(200, "enduser.id", "u"); request(200, "session.id", "v") }, 1, 0, 2, 2},
		{"counted again", time.Minute, func() { request(200, "enduser.id", "u") }, 1, 0, 1, 1},
		{"anonymous", 0, func() { request(500); request(500) }, 2, 2, 2, 2},
	}
	for _, tt := range tests {
		b.poll(tt.after)
		tt.do()
		o := b.poll(2 * time.Second)
		assert.Equal(t, arms(0, 0, tt.total, tt.bad), withoutUsers(o.Samples["m"]), tt.name)
		assert.Equal(t, tt.timed, o.Samples["latency"].Treatment.Total, tt.name)
		assert.Equal(t, tt.reported, o.Reports.Treatment, tt.name)
	}
}

func TestTraces_Users(t *testing.T) {
	b := newBench(t, source.TracesOptions{}, metricOf(engine.KindConversion, plan.Traces{Converted: "order"}),
		plan.Metric{Name: "latency", Type: engine.KindLatency, Traces: &plan.Traces{}},
		plan.Metric{Name: "errors", Type: engine.KindErrors, Traces: &plan.Traces{}})
	next := 0
	visit := func(variant, user string, events ...*tracepb.Span_Event) {
		next++
		b.send(export("web", next, root(append(events, evaluated(variant, user))...)))
	}
	b.poll(0)
	visit("a", "u", event("order"))
	visit("a", "u")
	visit("b", "v")
	samples := b.poll(2 * time.Second).Samples
	users := map[uint64]engine.Outcome{}
	for _, o := range samples["m"].Users {
		sum := users[o.User]
		users[o.User] = engine.Outcome{Treatment: o.Treatment, Total: sum.Total + o.Total, Bad: sum.Bad + o.Bad}
	}
	assert.ElementsMatch(t, []engine.Outcome{{Total: 2, Bad: 1}, {Treatment: true, Total: 1}},
		slices.Collect(maps.Values(users)), "every visit counts for its user")
	assert.Len(t, samples["latency"].Users, 2, "a user is timed once")
	for _, o := range samples["latency"].Users {
		assert.Positive(t, o.Seconds)
	}
	for range 2 {
		next++
		r := root(evaluated("b", "w"))
		r.Attributes = attrs("http.response.status_code", 500)
		b.send(export("web", next, r))
	}
	visit("b", "")
	failed, all := b.poll(2 * time.Second).Samples["errors"], map[uint64]engine.Outcome{}
	assert.Equal(t, 1.0, failed.Treatment.Bad, "a failing user is counted once")
	for _, o := range failed.Users {
		sum := all[o.User]
		all[o.User] = engine.Outcome{Treatment: o.Treatment, Total: sum.Total + o.Total, Bad: sum.Bad + o.Bad}
	}
	assert.Equal(t, engine.Outcome{Treatment: true, Total: 1}, all[0], "nobody knows this user")
	delete(all, 0)
	assert.Equal(t, []engine.Outcome{{Treatment: true, Total: 2, Bad: 2}}, slices.Collect(maps.Values(all)), "all their requests")

	assert.Empty(t, b.poll(time.Minute).Samples["m"].Users)
	for range 5 {
		visit("a", "")
	}
	got := b.poll(2 * time.Second).Samples["m"]
	assert.Equal(t, 5.0, got.Control.Total)
	assert.Nil(t, got.Users, "most of the visits do not say who they are from")
}

// A deployment can lose the attribute that says who the user is.
func TestTraces_UsersAreNotSentAnymore(t *testing.T) {
	b := newBench(t, source.TracesOptions{}, metricOf(engine.KindConversion, plan.Traces{Converted: "order"}))
	next := 0
	visits := func(count int, user string) engine.Sample {
		for range count {
			next++
			b.send(export("web", next, root(evaluated("a", user))))
		}
		return b.poll(2 * time.Second).Samples["m"]
	}
	for range 5 {
		assert.Len(t, visits(100, "u").Users, 100)
	}
	got := visits(10, "")
	assert.Equal(t, 10.0, got.Control.Total)
	assert.NotNil(t, got.Users, "most of the visits still have a user")
	assert.Empty(t, got.Users, "a visit without a user is not one more user")
	assert.Nil(t, visits(50, "").Users)
	assert.Nil(t, b.poll(2 * time.Second).Samples["m"].Users, "nor when nobody comes")
	assert.Len(t, visits(60, "u").Users, 60)
}

// The shapes of the traces of the OpenTelemetry Demo 3.2.0.
func TestTraces_OpenTelemetryDemo(t *testing.T) {
	legacy := func(name string, kv ...any) *tracepb.Span_Event {
		return event(name, append(kv, "feature_flag.key", flagKey, "feature_flag.variant", "b")...)
	}
	on := func(kv ...any) *sp { return child(&sp{Attributes: attrs(kv...)}) }
	// Each case is two failed requests of the same user: only one failure is counted when the user is recognized.
	tests := []struct {
		name  string
		spans func() []*sp
		bad   float64
	}{
		{"current event", func() []*sp { return []*sp{root(evaluated("b", "u"))} }, 1},
		{"older event", func() []*sp { return []*sp{root(legacy("feature_flag", "feature_flag.context.id", "u"))} }, 1},
		{"older attributes in the current event", func() []*sp {
			return []*sp{root(legacy("feature_flag.evaluation", "feature_flag.context.id", "u"))}
		}, 1},
		{"empty context id, enduser.id on a later span", func() []*sp {
			return []*sp{root(evaluated("b", "")), on("enduser.id", "u")}
		}, 1},
		{"no context id, user.id on an earlier span", func() []*sp {
			return []*sp{on("user.id", "u"), root(legacy("feature_flag"))}
		}, 1},
		{"enduser.id wins over user.id", func() []*sp {
			return []*sp{on("user.id", fmt.Sprint(time.Now().UnixNano())), root(evaluated("b", "")), on("enduser.id", "u")}
		}, 1},
		{"the context id of another flag is not the user", func() []*sp {
			return []*sp{on("feature_flag.key", "other", "feature_flag.variant", "x", "feature_flag.context.id", "shared"),
				root(evaluated("b", ""))}
		}, 2},
		{"every id is empty", func() []*sp { return []*sp{root(evaluated("b", "")), on("enduser.id", "")} }, 2},
		{"evaluated by the service and by a gateway", func() []*sp {
			gateway := on()
			gateway.Events = []*tracepb.Span_Event{legacy("feature_flag", "feature_flag.context.id", "")}
			return []*sp{gateway, root(evaluated("b", "u"), evaluated("b", "u"))}
		}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBench(t, source.TracesOptions{}, metricOf(engine.KindErrors, plan.Traces{}))
			for i := range 2 {
				// A refused payment is a 422 whose status is ERROR.
				payment := on("http.response.status_code", 422)
				payment.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
				for _, s := range append(tt.spans(), payment) {
					b.send(export("shop", i+1, s))
				}
			}
			o := b.poll(2 * time.Second)
			assert.Equal(t, arms(0, 0, tt.bad, tt.bad), withoutUsers(o.Samples["m"]))
			assert.Equal(t, engine.Exposures{Treatment: 2}, *o.Exposures, "one exposure per trace")
			assert.Equal(t, engine.Exposures{Treatment: 2}, *o.Reports)
		})
	}

	t.Run("422 with the status ERROR up to the browser", func(t *testing.T) {
		for _, m := range []plan.Traces{{}, {Span: "GET /"}, {Service: "browser"}} {
			b := newBench(t, source.TracesOptions{}, metricOf(engine.KindErrors, m))
			r := root(evaluated("b", "u"))
			r.Attributes = attrs("http.response.status_code", 422)
			r.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
			b.send(export("browser", 1, r))
			assert.Equal(t, arms(0, 0, 1, 1), withoutUsers(b.poll(2 * time.Second).Samples["m"]))
		}
	})
}

func TestTraces_Latency(t *testing.T) {
	b := newBench(t, source.TracesOptions{}, metricOf(engine.KindLatency, plan.Traces{}))
	for i, d := range []time.Duration{0, 50 * time.Millisecond, time.Second, 5 * time.Minute} {
		b.send(export("web", i+1, &sp{StartTimeUnixNano: 5, EndTimeUnixNano: 5 + uint64(d),
			Events: []*tracepb.Span_Event{evaluated("a", fmt.Sprint(i))}}))
	}
	s := b.poll(2 * time.Second).Samples["m"]
	assert.Equal(t, 4.0, s.Control.Total)
	assert.InDelta(t, 0.001, s.Bounds[0], 1e-9)
	assert.GreaterOrEqual(t, s.Bounds[len(s.Bounds)-1], 60.0)
	for i, bound := range s.Bounds {
		want := 1.0
		if bound >= 0.05 {
			want++
		}
		if bound >= 1 {
			want++
		}
		assert.Equal(t, want, s.Control.Buckets[i], bound)
	}
	assert.Equal(t, s.Bounds, b.poll(time.Second).Samples["m"].Bounds)
}

func TestTraces_Flood(t *testing.T) {
	const flood = 3000
	b := newBench(t, source.TracesOptions{MaxTraces: 400, MaxUsers: 10}, metricOf(engine.KindErrors, plan.Traces{}))
	for i := range flood {
		variant := "a"
		if i%2 == 0 {
			variant = "b"
		}
		r := root(evaluated(variant, fmt.Sprint(i)))
		r.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
		b.send(export("web", i+1, r))
	}
	o := b.poll(2 * time.Second)
	assert.LessOrEqual(t, o.Reports.Control+o.Reports.Treatment, 400.0)
	assert.Greater(t, o.Reports.Control, 40.0, "a sample is kept")
	assert.Greater(t, o.Reports.Treatment, 40.0, "whatever the variation")

	for range 5 { // the traces expire, then everything is kept again
		b.poll(31 * time.Second)
	}
	for i := range 100 {
		b.send(export("web", flood+i+1, root(evaluated("a", "u"))))
	}
	assert.Equal(t, 100.0, b.poll(2*time.Second).Reports.Control)
}

func TestTraces_JSON(t *testing.T) {
	const body = `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"web"}}]},
		"scopeSpans":[{"spans":[{"traceId":"5B8EFFF798038103D269B633813FC60C","spanId":"EEE19B7EC3C1B174","unknown":1,
		"parentSpanId":"%s","name":"GET /","kind":2,"startTimeUnixNano":"1000000000","endTimeUnixNano":"1200000000",
		"attributes":[{"key":"http.response.status_code","value":{"intValue":"500"}}],
		"events":[{"name":"feature_flag.evaluation","attributes":[
			{"key":"feature_flag.key","value":{"stringValue":"checkout"}},
			{"key":"feature_flag.result.variant","value":{"stringValue":"b"}}]}]}]}]}]}`
	tests := []struct {
		name, parent string
		want         engine.Sample
	}{
		{"no parent", "", arms(0, 0, 1, 1)},
		{"zero parent", "0000000000000000", arms(0, 0, 1, 1)},
		{"parent", "eee19b7ec3c1b173", arms(0, 0, 0, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBench(t, source.TracesOptions{}, metricOf(engine.KindErrors, plan.Traces{}))
			w := post(b.traces, "application/json; charset=utf-8", "", fmt.Appendf(nil, body, tt.parent))
			assert.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, `{}`, w.Body.String())
			assert.Equal(t, tt.want, withoutUsers(b.poll(2 * time.Second).Samples["m"]))
		})
	}

	t.Run("the same trace with both formats", func(t *testing.T) {
		b := newBench(t, source.TracesOptions{}, metricOf(engine.KindErrors, plan.Traces{}))
		post(b.traces, "application/json", "", fmt.Appendf(nil, body, "eee19b7ec3c1b173"))
		r := export("web", 1, root())
		r.ScopeSpans[0].Spans[0].TraceId = []byte("\x5b\x8e\xff\xf7\x98\x03\x81\x03\xd2\x69\xb6\x33\x81\x3f\xc6\x0c")
		b.send(r)
		assert.Equal(t, arms(0, 0, 1, 1), withoutUsers(b.poll(2 * time.Second).Samples["m"]))
	})
}

func compressed(body []byte) []byte {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	_, _ = w.Write(body)
	_ = w.Close()
	return out.Bytes()
}

func TestTraces_HTTP(t *testing.T) {
	valid, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{
		export("web", 1, root(evaluated("a", "u"))), export("web", 0, root(evaluated("a", "u"))),
		{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*sp{{TraceId: []byte("short")}, {TraceId: bytes.Repeat([]byte{1}, 24)}}}}}}})
	require.NoError(t, err)
	const pb = "application/x-protobuf"
	tests := []struct {
		name, contentType, encoding string
		body                        []byte
		status                      int
		traces                      float64
	}{
		{"protobuf", pb, "", valid, 200, 1},
		{"gzip", pb, "gzip", compressed(valid), 200, 1},
		{"empty", pb, "", nil, 200, 0},
		{"content type", "text/plain", "", valid, 415, 0},
		{"encoding", pb, "br", valid, 400, 0},
		{"not gzip", pb, "gzip", valid, 400, 0},
		{"cut gzip", pb, "gzip", compressed(valid)[:40], 400, 0},
		{"malformed protobuf", pb, "", []byte("nope"), 400, 0},
		{"malformed json", "application/json", "", []byte("{"), 400, 0},
		{"too big", pb, "", make([]byte, 5000), 413, 0},
		{"zip bomb", pb, "gzip", compressed(make([]byte, 1<<20)), 413, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBench(t, source.TracesOptions{MaxBody: 4000}, metricOf(engine.KindErrors, plan.Traces{}))
			assert.Equal(t, tt.status, post(b.traces, tt.contentType, tt.encoding, tt.body).Code)
			assert.Equal(t, tt.traces, b.poll(2 * time.Second).Samples["m"].Control.Total)
		})
	}

	t.Run("method", func(t *testing.T) {
		w := httptest.NewRecorder()
		source.NewTraces(source.TracesOptions{}).Handler("").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	})
	t.Run("nobody listens", func(t *testing.T) {
		b := newBench(t, source.TracesOptions{}, metricOf(engine.KindErrors, plan.Traces{}))
		b.source.Close()
		b.send(export("web", 1, root(evaluated("a", "u"))))
		assert.Zero(t, b.poll(2 * time.Second).Samples["m"].Control.Total)
	})
}

func TestTraces_Busy(t *testing.T) {
	traces := source.NewTraces(source.TracesOptions{})
	var clients sync.WaitGroup
	pipes := make([]*io.PipeWriter, 0, 4)
	for range 4 { // slow clients take all the places
		reader, writer := io.Pipe()
		pipes = append(pipes, writer)
		r := httptest.NewRequest(http.MethodPost, "/", reader)
		r.Header.Set("Content-Type", "application/json")
		clients.Go(func() { traces.Handler("").ServeHTTP(httptest.NewRecorder(), r) })
		_, _ = writer.Write([]byte("{")) // returns once the handler reads
	}
	w := post(traces, "application/json", "", []byte("{}"))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "1", w.Header().Get("Retry-After"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	traces.Handler("").ServeHTTP(httptest.NewRecorder(), r)
	for _, p := range pipes {
		_ = p.Close()
	}
	clients.Wait()
	assert.Equal(t, http.StatusOK, post(traces, "application/json", "", []byte("{}")).Code)
}

func TestTraces_Concurrent(t *testing.T) {
	b := newBench(t, source.TracesOptions{}, metricOf(engine.KindErrors, plan.Traces{}))
	other := b.traces.Source("", "other", plan.GuardedRollout{})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 50 {
				b.send(export("web", 1+g*50+i, root(evaluated("a", fmt.Sprint(g)))))
			}
		})
	}
	sum := 0.0
	for range 20 {
		sum += b.poll(100 * time.Millisecond).Reports.Control
	}
	other.Close()
	wg.Wait()
	assert.Equal(t, 400.0, sum+b.poll(2*time.Second).Reports.Control)
}

func FuzzTraces(f *testing.F) {
	valid, _ := proto.Marshal(export("web", 1, root(evaluated("a", "u"))))
	f.Add(append([]byte{0x0a, byte(len(valid))}, valid...), false)
	f.Add([]byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"5B8EFFF798038103D269B633813FC60C"}]}]}]}`), true)
	traces := source.NewTraces(source.TracesOptions{MaxTraces: 10, MaxBody: 1 << 16})
	s := traces.Source("", flagKey, plan.GuardedRollout{From: "a", To: "b", Metrics: []plan.Metric{
		metricOf(engine.KindErrors, plan.Traces{}), metricOf(engine.KindLatency, plan.Traces{})}})
	f.Fuzz(func(t *testing.T, body []byte, asJSON bool) {
		contentType := "application/x-protobuf"
		if asJSON {
			contentType = "application/json"
		}
		status := post(traces, contentType, "", body).Code
		assert.Contains(t, []int{200, 400, 413}, status)
		_, err := s.Poll(context.Background(), time.Now().Add(time.Hour))
		assert.NoError(t, err)
	})
}

type stub struct {
	o      engine.Observation
	err    error
	closed bool
}

func (s *stub) Poll(context.Context, time.Time) (engine.Observation, error) { return s.o, s.err }
func (s *stub) Close()                                                      { s.closed = true }

func TestCombine(t *testing.T) {
	sample := func(name string) map[string]engine.Sample { return map[string]engine.Sample{name: arms(1, 0, 0, 0)} }
	prom := &stub{o: engine.Observation{Samples: sample("p"), Exposures: &engine.Exposures{Control: 1}}}
	traces := &stub{o: engine.Observation{Samples: sample("t"), Exposures: &engine.Exposures{Control: 2},
		Reports: &engine.Exposures{Control: 3}}}
	broken := &stub{err: assert.AnError}
	now := time.Unix(5, 0)
	tests := []struct {
		name      string
		sources   []guard.Source
		samples   int
		exposures *engine.Exposures
		reports   *engine.Exposures
		wantErr   assert.ErrorAssertionFunc
	}{
		{"the source with reports wins", []guard.Source{prom, traces}, 2, traces.o.Exposures, traces.o.Reports, assert.NoError},
		{"in any order", []guard.Source{traces, prom}, 2, traces.o.Exposures, traces.o.Reports, assert.NoError},
		{"one is broken", []guard.Source{broken, prom}, 1, prom.o.Exposures, nil, assert.NoError},
		{"all are broken", []guard.Source{broken, broken}, 0, nil, nil, assert.Error},
		{"nothing", nil, 0, nil, nil, assert.NoError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := source.Combine(tt.sources...)
			o, err := c.Poll(context.Background(), now)
			tt.wantErr(t, err)
			assert.Equal(t, now, o.At)
			assert.Len(t, o.Samples, tt.samples)
			assert.Equal(t, tt.exposures, o.Exposures)
			assert.Equal(t, tt.reports, o.Reports)
			c.Close()
		})
	}
	assert.True(t, broken.closed)
	assert.Same(t, prom, source.Combine(prom))
}

// The same flag can exist in two flagsets, like staging and production.
func TestTraces_Flagsets(t *testing.T) {
	b := newBench(t, source.TracesOptions{}, metricOf(engine.KindErrors, plan.Traces{}))
	body, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{
		export("web", 1, root(evaluated("b", "u1")))}})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/x-protobuf")
	b.traces.Handler("staging").ServeHTTP(httptest.NewRecorder(), r)
	assert.Zero(t, b.poll(2 * time.Second).Samples["m"].Treatment.Total)
}
