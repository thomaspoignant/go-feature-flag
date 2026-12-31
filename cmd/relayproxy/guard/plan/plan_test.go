package plan_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"gopkg.in/yaml.v3"
)

func prometheusErrors() plan.Metric {
	return plan.Metric{Name: "errors", Type: engine.KindErrors, Total: "requests_total", Bad: `requests_total{code="500"}`}
}

func traceErrors() plan.Metric {
	return plan.Metric{Name: "trace errors", Type: engine.KindErrors, Traces: &plan.Traces{}}
}

func TestGuardedRollout_Validate(t *testing.T) {
	tests := []struct {
		name    string
		change  func(g *plan.GuardedRollout)
		wantErr string
	}{
		{name: "prometheus errors", change: func(*plan.GuardedRollout) {}},
		{name: "traces", change: func(g *plan.GuardedRollout) { g.Metrics = []plan.Metric{traceErrors()} }},
		{
			name:    "unknown variation",
			change:  func(g *plan.GuardedRollout) { g.To = "other" },
			wantErr: `variation "other" does not exist`,
		},
		{
			name:    "same variation",
			change:  func(g *plan.GuardedRollout) { g.To = g.From },
			wantErr: "from and to are the same variation",
		},
		{
			name:    "no metric",
			change:  func(g *plan.GuardedRollout) { g.Metrics = nil },
			wantErr: "at least one metric is required",
		},
		{
			name:    "steps that do not reach 100",
			change:  func(g *plan.GuardedRollout) { g.Steps = []float64{1, 50} },
			wantErr: "the last one must be 100",
		},
		{
			name:    "errors without bad",
			change:  func(g *plan.GuardedRollout) { g.Metrics[0].Bad = "" },
			wantErr: "total and bad are required",
		},
		{
			name: "conversion without converted",
			change: func(g *plan.GuardedRollout) {
				g.Metrics = []plan.Metric{{Name: "sales", Type: engine.KindConversion, Total: "visits_total"}}
			},
			wantErr: "total and converted are required",
		},
		{
			name: "conversion from traces without converted",
			change: func(g *plan.GuardedRollout) {
				g.Metrics = []plan.Metric{{Name: "sales", Type: engine.KindConversion, Traces: &plan.Traces{}}}
			},
			wantErr: "traces.converted is required",
		},
		{
			name: "latency without histogram",
			change: func(g *plan.GuardedRollout) {
				g.Metrics = []plan.Metric{{Name: "latency", Type: engine.KindLatency}}
			},
			wantErr: "histogram is required",
		},
		{
			name:    "unknown type",
			change:  func(g *plan.GuardedRollout) { g.Metrics[0].Type = "cpu" },
			wantErr: `unknown type "cpu"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := plan.GuardedRollout{From: "old", To: "new", Metrics: []plan.Metric{prometheusErrors()}}
			tt.change(&g)
			err := g.Validate(map[string]bool{"old": true, "new": true})
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestGuardedRollout_Engine(t *testing.T) {
	tests := []struct {
		name           string
		metrics        []plan.Metric
		wantPerUser    bool
		wantTraces     bool
		wantPrometheus bool
	}{
		{name: "traces count users", metrics: []plan.Metric{traceErrors()}, wantPerUser: true, wantTraces: true},
		{name: "counters do not", metrics: []plan.Metric{prometheusErrors()}, wantPrometheus: true},
		{
			name:       "one counter is enough to lose the users",
			metrics:    []plan.Metric{traceErrors(), prometheusErrors()},
			wantTraces: true, wantPrometheus: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := plan.GuardedRollout{StepDuration: plan.Duration(time.Minute), Metrics: tt.metrics}
			got := g.Engine()
			assert.Equal(t, tt.wantPerUser, got.PerUser)
			assert.Equal(t, time.Minute, got.StepDuration)
			assert.Len(t, got.Metrics, len(tt.metrics))
			assert.Equal(t, tt.wantTraces, g.FromTraces())
			assert.Equal(t, tt.wantPrometheus, g.FromPrometheus())
		})
	}
}

func TestDuration(t *testing.T) {
	want := plan.GuardedRollout{From: "old", To: "new", StepDuration: plan.Duration(90 * time.Second),
		Metrics: []plan.Metric{prometheusErrors()}}

	asJSON, err := json.Marshal(want)
	require.NoError(t, err)
	assert.Contains(t, string(asJSON), `"stepDuration":"1m30s"`)
	var fromJSON plan.GuardedRollout
	require.NoError(t, json.Unmarshal(asJSON, &fromJSON))
	assert.Equal(t, want, fromJSON)

	asYAML, err := yaml.Marshal(want)
	require.NoError(t, err)
	var fromYAML plan.GuardedRollout
	require.NoError(t, yaml.Unmarshal(asYAML, &fromYAML))
	assert.Equal(t, want, fromYAML)

	require.Error(t, json.Unmarshal([]byte(`{"stepDuration":"fast"}`), &fromJSON))
}
