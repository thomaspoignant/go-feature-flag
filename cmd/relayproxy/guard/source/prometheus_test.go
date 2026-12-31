package source_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/source"
)

// series is the last sample of a series of the fake Prometheus.
type series struct {
	role   string
	labels string // a=1,b=2
	at     float64
	value  string
}

type fakeProm struct {
	mu     sync.Mutex
	series map[string][]series // by a word of the query
	header http.Header
	server *httptest.Server
}

func newFakeProm(t *testing.T) *fakeProm {
	f := &fakeProm{series: map[string][]series{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeProm) set(word string, s ...series) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.series[word] = s
}

func (f *fakeProm) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.header = r.Header.Clone()
	result := []any{}
	for word, all := range f.series {
		if !strings.Contains(r.FormValue("query"), word) {
			continue
		}
		for _, s := range all {
			stamp := strconv.FormatFloat(s.at, 'f', 3, 64)
			result = append(result,
				map[string]any{"metric": labels(s, "", "x_total"), "value": []any{1.5, s.value}},
				map[string]any{"metric": labels(s, "_ts", ""), "value": []any{1.5, stamp}})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "success",
		"data": map[string]any{"resultType": "vector", "result": result}})
}

func labels(s series, suffix, name string) map[string]string {
	out := map[string]string{"__goff_role": s.role + suffix}
	if name != "" {
		out["__name__"] = name
	}
	for l := range strings.SplitSeq(s.labels, ",") {
		k, v, _ := strings.Cut(l, "=")
		out[k] = v
	}
	return out
}

func total(labels string, at, v float64) series { return series{"total", labels, at, fmt.Sprint(v)} }
func bad(labels string, at, v float64) series   { return series{"bad", labels, at, fmt.Sprint(v)} }

var errorsPlan = plan.GuardedRollout{From: "a", To: "b", Metrics: []plan.Metric{
	{Name: "errors", Type: engine.KindErrors, Total: "requests_total", Bad: "failures_total"}}}

func TestPrometheus_Errors(t *testing.T) {
	const a1, a2, b1 = "variation=a,instance=1", "variation=a,instance=2", "variation=b,instance=1"
	type tick struct {
		name   string
		series []series
		want   *engine.Sample
	}
	arms := func(ct, cb, tt, tb float64) *engine.Sample {
		return &engine.Sample{Control: engine.Arm{Total: ct, Bad: cb}, Treatment: engine.Arm{Total: tt, Bad: tb}}
	}
	tests := []struct {
		name  string
		ticks []tick
	}{
		{"increase of the counters", []tick{
			{"opens the period", []series{total(a1, 1, 1000), bad(a1, 1, 10)}, nil},
			{"both variations", []series{total(a1, 2, 1100), bad(a1, 2, 11), total(b1, 2, 5), bad(b1, 2, 2)}, arms(100, 1, 5, 2)},
			{"no new scrape", []series{total(a1, 2, 1100), bad(a1, 2, 11), total(b1, 2, 5), bad(b1, 2, 2)}, nil},
			{"scraped without traffic", []series{total(a1, 3, 1100), bad(a1, 3, 11), total(b1, 3, 5), bad(b1, 3, 2)}, arms(0, 0, 0, 0)},
			{"the target stopped", nil, nil},
			{"it is back", []series{total(a1, 9, 1105), bad(a1, 9, 11), total(b1, 9, 6), bad(b1, 9, 2)}, arms(5, 0, 1, 0)},
		}},
		{"resets and new instances", []tick{
			{"opens the period", []series{total(a1, 1, 1000), bad(a1, 1, 10)}, nil},
			{"reset", []series{total(a1, 2, 20), bad(a1, 2, 1)}, arms(20, 1, 0, 0)},
			{"new instance", []series{total(a1, 3, 30), bad(a1, 3, 1), total(a2, 3, 7), bad(a2, 3, 3)}, arms(17, 3, 0, 0)},
			{"only one is scraped", []series{total(a1, 3, 30), bad(a1, 3, 1), total(a2, 4, 8), bad(a2, 4, 3)}, arms(1, 0, 0, 0)},
			{"late replica", []series{total(a1, 2.5, 25), bad(a1, 2.5, 1), total(a2, 5, 9), bad(a2, 5, 3)}, arms(1, 0, 0, 0)},
			{"after the late replica", []series{total(a1, 6, 31), bad(a1, 6, 1), total(a2, 6, 9), bad(a2, 6, 3)}, arms(1, 0, 0, 0)},
		}},
		{"never more failures than outcomes", []tick{
			{"opens the period", []series{total(b1, 1, 10), bad(b1, 1, 1)}, nil},
			{"failures first", []series{total(b1, 2, 11), bad(b1, 2, 4)}, arms(0, 0, 1, 1)},
			{"then the total", []series{total(b1, 3, 14), bad(b1, 3, 4)}, arms(0, 0, 3, 2)},
			{"permanent excess", []series{total(b1, 4, 15), bad(b1, 4, 9)}, arms(0, 0, 1, 1)},
			{"does not pile up", []series{total(b1, 5, 16), bad(b1, 5, 9)}, arms(0, 0, 1, 1)},
			{"is forgotten", []series{total(b1, 6, 36), bad(b1, 6, 9)}, arms(0, 0, 20, 0)},
		}},
		{"nothing to open", []tick{
			{"empty", nil, nil},
			{"opens the period", []series{total(a1, 2, 1000)}, nil},
			{"ignores the other variations", []series{total(a1, 3, 1001), total("variation=c", 3, 5)}, arms(1, 0, 0, 0)},
			{"ignores NaN", []series{{"total", a1, 4, "NaN"}, total(b1, 4, 1)}, arms(0, 0, 1, 0)},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeProm(t)
			s, err := source.NewPrometheus(source.PrometheusConfig{URL: f.server.URL}, errorsPlan)
			require.NoError(t, err)
			defer s.Close()
			for _, k := range tt.ticks {
				f.set("requests_total", k.series...)
				o, err := s.Poll(context.Background(), time.Unix(100, 0))
				require.NoError(t, err, k.name)
				got, ok := o.Samples["errors"]
				require.Equal(t, k.want != nil, ok, k.name)
				if ok {
					assert.Equal(t, *k.want, got, k.name)
				}
				assert.Nil(t, o.Exposures)
				assert.Nil(t, o.Reports)
			}
		})
	}
}

func TestPrometheus_Latency(t *testing.T) {
	bucket := func(v, le string, at, n float64) series {
		return series{"bucket", "version=" + v + ",le=" + le, at, fmt.Sprint(n)}
	}
	f := newFakeProm(t)
	s, err := source.NewPrometheus(source.PrometheusConfig{URL: f.server.URL + "/"}, plan.GuardedRollout{From: "a", To: "b",
		Metrics: []plan.Metric{{Name: "latency", Type: engine.KindLatency, Histogram: "d_bucket", Label: "version"}}})
	require.NoError(t, err)
	poll := func(all ...series) engine.Observation {
		f.set("d_bucket", all...)
		o, err := s.Poll(context.Background(), time.Now())
		require.NoError(t, err)
		return o
	}
	assert.Empty(t, poll(bucket("a", "0.1", 1, 50), bucket("a", "1", 1, 90), bucket("a", "+Inf", 1, 100)).Samples)

	o := poll(bucket("a", "0.1", 2, 55), bucket("a", "1", 2, 99), bucket("a", "+Inf", 2, 110),
		bucket("b", "0.5", 2, 3), bucket("b", "+Inf", 2, 4))
	assert.Equal(t, engine.Sample{Bounds: []float64{0.1, 0.5, 1},
		Control:   engine.Arm{Total: 10, Buckets: []float64{5, 5, 9}},
		Treatment: engine.Arm{Total: 4, Buckets: []float64{0, 3, 3}}}, o.Samples["latency"])

	// The count of the first bucket did not decrease, but its histogram has been reset.
	o = poll(bucket("a", "0.1", 3, 56), bucket("a", "1", 3, 60), bucket("a", "+Inf", 3, 61))
	assert.Equal(t, engine.Arm{Total: 61, Buckets: []float64{56, 56, 60}}, o.Samples["latency"].Control)

	f.set("d_bucket", series{"bucket", "version=a", 4, "1"})
	_, err = s.Poll(context.Background(), time.Now())
	assert.ErrorContains(t, err, "le label")
}

func TestPrometheus_ConversionAndExposures(t *testing.T) {
	f := newFakeProm(t)
	s, err := source.NewPrometheus(source.PrometheusConfig{URL: f.server.URL, Exposures: "flag_total",
		Headers: map[string]string{"X-Scope-OrgID": "me", "Host": "prom"}},
		plan.GuardedRollout{From: "a", To: "b", Metrics: []plan.Metric{
			{Name: "sales", Type: engine.KindConversion, Total: "visits_total", Converted: "sales_total"},
			{Name: "ignored", Type: engine.KindErrors, Traces: &plan.Traces{}}}})
	require.NoError(t, err)
	now := time.Unix(1000, 0)
	poll := func(after time.Duration) engine.Observation {
		now = now.Add(after)
		o, err := s.Poll(context.Background(), now)
		require.NoError(t, err)
		return o
	}
	f.set("visits_total", total("variation=a", 1, 5))
	assert.Nil(t, poll(0).Exposures, "never seen")
	assert.Equal(t, "me", f.header.Get("X-Scope-OrgID"))

	f.set("flag_total", total("variation=a", 1, 100))
	assert.Nil(t, poll(time.Second).Exposures, "opens the period")

	f.set("visits_total", total("variation=a", 2, 15), bad("variation=a", 2, 3))
	f.set("flag_total", total("variation=a", 2, 120), total("variation=b", 2, 3))
	o := poll(time.Second)
	assert.Equal(t, engine.Arm{Total: 10, Bad: 3}, o.Samples["sales"].Control)
	assert.Equal(t, &engine.Exposures{Control: 20, Treatment: 3}, o.Exposures)

	o = poll(time.Second)
	assert.Empty(t, o.Samples)
	assert.Equal(t, &engine.Exposures{}, o.Exposures, "no new scrape")
	assert.Nil(t, poll(3*time.Minute).Exposures, "stopped")
	assert.NotContains(t, poll(2*time.Hour).Samples, "sales")
}

func TestPrometheus_Failures(t *testing.T) {
	vector := `{"status":"success","data":{"resultType":"vector","result":[%s]}}`
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"rejected", answer(400, `{"status":"error","error":"parse error"}`), "parse error"},
		{"proxy", answer(502, `bad gateway`), "status 502"},
		{"not json", answer(200, `<html>`), "invalid answer"},
		{"matrix", answer(200, `{"data":{"resultType":"matrix","result":[]}}`), "instead of a vector"},
		{"native histogram", answer(200, fmt.Sprintf(vector, `{"metric":{},"histogram":[1,{}]}`)), "native histograms"},
		{"slow", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, "deadline exceeded"},
		{"cut", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Length", "10") }, "EOF"},
		{"malformed samples", answer(200, fmt.Sprintf(vector,
			`{"metric":{},"value":[1]},{"metric":{},"value":[1,2]},{"metric":{},"value":[1,"x"]},{"metric":{},"value":[1,"2"]}`)), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(drained(tt.handler))
			defer server.Close()
			var told atomic.Int32
			s, err := source.NewPrometheus(source.PrometheusConfig{URL: server.URL, Timeout: 100 * time.Millisecond,
				OnError: func(metric string, _ error) { assert.Equal(t, "errors", metric); told.Add(1) }}, errorsPlan)
			require.NoError(t, err)
			o, err := s.Poll(context.Background(), time.Now())
			assert.Empty(t, o.Samples)
			if tt.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.want)
			assert.EqualValues(t, 1, told.Load())
		})
	}
}

// drained reads the body, without it the server does not notice that the client is gone.
func drained(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { _ = r.ParseForm(); h(w, r) }
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = w.Write([]byte(body)) }
}

func TestPrometheus_OneMetricFails(t *testing.T) {
	f := newFakeProm(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.FormValue("query"), "broken") {
			answer(422, `{"error":"too many samples"}`)(w, r)
			return
		}
		f.serve(w, r)
	}))
	defer server.Close()
	p := errorsPlan
	p.Metrics = append([]plan.Metric{{Name: "broken", Type: engine.KindLatency, Histogram: "broken"}}, p.Metrics...)
	s, err := source.NewPrometheus(source.PrometheusConfig{URL: server.URL}, p)
	require.NoError(t, err)
	for i := range 2 {
		f.set("requests_total", total("variation=a", float64(i+1), float64(i)))
		o, err := s.Poll(context.Background(), time.Now())
		require.NoError(t, err)
		assert.Len(t, o.Samples, i)
	}
}

func TestNewPrometheus_Invalid(t *testing.T) {
	tests := []struct {
		name, url string
		metric    plan.Metric
		want      string
	}{
		{"no scheme", "prometheus:9090", errorsPlan.Metrics[0], "invalid Prometheus URL"},
		{"malformed", "http://a b", errorsPlan.Metrics[0], "invalid Prometheus URL"},
		{"no selector", "http://a", plan.Metric{Name: "x", Type: engine.KindErrors, Total: "a"}, "selector is missing"},
		{"traces only", "http://a", plan.Metric{Traces: &plan.Traces{}}, "no metric"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := source.NewPrometheus(source.PrometheusConfig{URL: tt.url},
				plan.GuardedRollout{Metrics: []plan.Metric{tt.metric}})
			assert.ErrorContains(t, err, tt.want)
		})
	}
}
