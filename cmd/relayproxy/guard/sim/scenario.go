// Package sim runs guarded releases against a simulated service, in simulated time. Requests are drawn one by one from
// a population of users, because what makes a canary hard to judge is that a few users send most of the requests.
package sim

import (
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

// The metrics of the simulated service.
const (
	metricErrors     = "errors"
	metricLatency    = "latency"
	metricConversion = "conversion"
)

// Service is the application the release is made on.
type Service struct {
	RPS         float64 `json:"rps"`         // average requests per second
	Users       int     `json:"users"`       // users active at the same time
	HeavyTail   float64 `json:"heavyTail"`   // sigma of the log-normal request rate of the users, 0 is uniform
	Churn       float64 `json:"churn"`       // share of the users replaced every second
	ErrorRate   float64 `json:"errorRate"`   // share of failed requests
	BrokenUsers float64 `json:"brokenUsers"` // share of the users whose requests fail 100 times more often
	LatencyMS   float64 `json:"latencyMs"`   // median duration
	Spread      float64 `json:"spread"`      // sigma of the log-normal duration
	Conversion  float64 `json:"conversion"`  // share of the requests that convert
	// Buyers is the sigma of the log-normal propensity of the users to convert, 0 is uniform.
	Buyers float64 `json:"buyers,omitempty"`
	// Visitors is the share of the users who never convert, the others convert more: the average stays the same.
	Visitors float64 `json:"visitors,omitempty"`
	// Flaky is the sigma of the log-normal propensity of the users to fail, 0 is uniform.
	Flaky float64 `json:"flaky,omitempty"`
	// SlowUsers is the share of the users whose requests take 3 times longer.
	SlowUsers float64 `json:"slowUsers,omitempty"`
	// UserSpeed is the sigma of the log-normal speed of the devices of the users. Default: 0.2
	UserSpeed float64 `json:"userSpeed,omitempty"`
	// Drift is how long the users keep their habits: how often they come, what they buy, how fast and how flaky they are
	// slowly become unrelated to what they were. 0 is forever.
	Drift Duration `json:"drift,omitempty"`
	// Sated is the average time during which a user who converted hardly converts again.
	Sated Duration `json:"sated,omitempty"`
	// Discovery is how long a new user hardly converts.
	Discovery Duration `json:"discovery,omitempty"`
	// Anonymous is the share of the users that the traces do not identify, because they are not logged in.
	Anonymous float64 `json:"anonymous,omitempty"`
	// ConversionDelay is the average time between a request and its conversion.
	ConversionDelay Duration `json:"conversionDelay,omitempty"`
	// ConversionShape is how that time is spread, see ShapeExponential. ConversionSpread is its sigma, and
	// ConversionLater the share of the conversions that do not come at once when there are two times.
	ConversionShape  string  `json:"conversionShape,omitempty"`
	ConversionSpread float64 `json:"conversionSpread,omitempty"`
	ConversionLater  float64 `json:"conversionLater,omitempty"`
	// ConversionSwing is how much its average changes over ConversionPeriod.
	ConversionSwing  float64  `json:"conversionSwing,omitempty"`
	ConversionPeriod Duration `json:"conversionPeriod,omitempty"`
	// ConversionJob is the average time between two runs of the job that reports the conversions, many together, and
	// ConversionJitter how irregular they are, from 0 to 1. ConversionJobTime is how long a run takes. 0 has no job.
	ConversionJob     Duration `json:"conversionJob,omitempty"`
	ConversionJitter  float64  `json:"conversionJitter,omitempty"`
	ConversionJobTime Duration `json:"conversionJobTime,omitempty"`
	// ConversionDirect is the share of them that does not wait for the job.
	ConversionDirect float64 `json:"conversionDirect,omitempty"`
	// ConversionBefore is true when the visits of before the release convert too.
	ConversionBefore bool `json:"conversionBefore,omitempty"`
}

// Effect is something that happens during the release.
type Effect struct {
	// At is counted from the first exposed user, Duration 0 lasts forever.
	At       Duration `json:"at"`
	Duration Duration `json:"duration"`
	// FromStart counts At from the start of the observation instead, before anybody gets the new variation.
	FromStart bool `json:"fromStart,omitempty"`
	// Ramp is the time the effect takes to reach its full size.
	Ramp Duration `json:"ramp"`
	// Both hits the two variations (an incident that the release does not cause).
	Both bool `json:"both"`
	// FromLoad only triggers once this percentage of the audience has the new variation. If Shared, both variations
	// suffer.
	FromLoad float64 `json:"fromLoad"`
	Shared   bool    `json:"shared"`
	// Buildup is how long the effect takes to be felt while it is caused, and Recovery how long it takes to fade out
	// afterwards, like a queue that fills up. Lasting is the share of it that never fades out.
	Buildup  Duration `json:"buildup,omitempty"`
	Recovery Duration `json:"recovery,omitempty"`
	Lasting  float64  `json:"lasting,omitempty"`
	// Echo is when the effect is felt a second time, half as strong, counted from its cause: the retries of what failed.
	Echo Duration `json:"echo,omitempty"`
	// Period repeats the effect: it starts again that long after it started. Duration is how long it lasts each time.
	Period Duration `json:"period,omitempty"`
	// Jitter delays each repetition by up to this share of the rest of the period, 0 is regular.
	Jitter float64 `json:"jitter,omitempty"`
	// Share of the users that are affected, 0 is everybody.
	Share float64 `json:"share"`
	// Only restricts the effect to OnlyAnonymous or OnlyNew users, empty is everybody.
	Only string `json:"only,omitempty"`

	Errors     float64 `json:"errors"`     // additional probability to fail
	Slower     float64 `json:"slower"`     // multiplies the duration, 0 does nothing
	Conversion float64 `json:"conversion"` // relative drop, 1 loses all of them
	Silent     float64 `json:"silent"`     // probability that a request never reports
	// Fallback is the probability that the flag cannot be evaluated: the old variation is served and nothing is counted.
	Fallback float64 `json:"fallback,omitempty"`
	Traffic  float64 `json:"traffic"` // multiplies the traffic (only with Both), 0 does nothing
}

// The users that an effect can be restricted to: the ones who are not logged in, and the ones who came after the start.
const (
	OnlyAnonymous = "anonymous"
	OnlyNew       = "new"
)

// Scenario is a release and what goes wrong with it.
type Scenario struct {
	Name    string  `json:"name"`
	Service Service `json:"service"`
	// Swing is the amplitude of the traffic over SwingPeriod, 0.5 goes from half to one and a half of the average.
	Swing       float64  `json:"swing"`
	SwingPeriod Duration `json:"swingPeriod"`
	// SwingStart is the share of the period that is over when the release starts.
	SwingStart float64 `json:"swingStart,omitempty"`
	// Scrape replaces the one of the setup for counters.
	Scrape  Duration `json:"scrape,omitempty"`
	Effects []Effect `json:"effects"`
	// Harmful is true when at least one effect is a reason to undo the release.
	Harmful bool `json:"harmful"`
	// Blackouts are when the metrics store does not answer, counted from the first exposed user.
	Blackouts []Window `json:"blackouts"`
}

// Window is a period of the release.
type Window struct {
	At       Duration `json:"at"`
	Duration Duration `json:"duration"`
}

// Setup is how the release is run.
type Setup struct {
	Steps        []float64     `json:"steps"`
	StepDuration time.Duration `json:"stepDuration"`
	// Baseline is how long the service is watched before the first step. 0 is the default of the plan.
	Baseline time.Duration `json:"baseline"`
	// Tick is the time between two reads of the telemetry, Lag the time a request needs to be readable.
	Tick time.Duration `json:"tick"`
	Lag  time.Duration `json:"lag"`
	// Scrape is the time between two updates of the telemetry, like the scrapes of Prometheus. Default: each tick.
	Scrape time.Duration `json:"scrape"`
	// Propagation is the time between a decision and the last evaluation of the previous percentage.
	Propagation time.Duration `json:"propagation"`
	// Withdrawal is the same for a lower percentage, when some relays read the flag file late. Default: Propagation
	Withdrawal time.Duration `json:"withdrawal"`
	// PerUser is true when the telemetry comes from traces that carry the user, false for plain counters.
	PerUser bool `json:"perUser"`
	// Relays is how many controllers run the release and share the flag file. Default: 1
	Relays int `json:"relays"`
	// Restart is when the first controller loses its memory, counted from the first probe. 0 never does.
	Restart time.Duration `json:"restart"`
	// RestartEvery is how often the first controller loses its memory. 0 never does.
	RestartEvery time.Duration `json:"restartEvery"`
	// Unnamed is for how long the traces do not say who the users are, at the end of each UnnamedEvery.
	Unnamed      time.Duration `json:"unnamed"`
	UnnamedEvery time.Duration `json:"unnamedEvery"`
	// Skew is how much the clock of each controller is ahead of the next one.
	Skew time.Duration `json:"skew"`
	// Dies is when the first controller stops for good, counted from the first probe. 0 never does.
	Dies time.Duration `json:"dies"`
	// Delay is the one of the conversions in the plan. 0 does not say it.
	Delay time.Duration `json:"delay"`
	// FalseRollback is passed to the plan.
	FalseRollback float64 `json:"falseRollback"`
}

// WithDefaults returns a setup with a value for every field.
func (s Setup) WithDefaults() Setup {
	if len(s.Steps) == 0 {
		s.Steps = []float64{1, 5, 25, 50, 100}
	}
	if s.StepDuration == 0 {
		s.StepDuration = 2 * time.Minute
	}
	if s.Tick == 0 {
		s.Tick = time.Second
	}
	if s.Lag == 0 {
		s.Lag = 2 * time.Second
	}
	if s.Propagation == 0 {
		s.Propagation = 2 * time.Second
	}
	if s.Withdrawal == 0 {
		s.Withdrawal = s.Propagation
	}
	return s
}

// Plan is the plan of the guarded release of a setup.
func (s Setup) Plan() engine.Plan {
	return engine.Plan{
		Steps: s.Steps, StepDuration: s.StepDuration, FalseRollback: s.FalseRollback, PerUser: s.PerUser,
		Baseline: s.Baseline,
		Metrics: []engine.MetricPlan{
			{Name: metricErrors, Kind: engine.KindErrors},
			{Name: metricLatency, Kind: engine.KindLatency},
			{Name: metricConversion, Kind: engine.KindConversion, Delay: s.Delay},
		},
	}.WithDefaults()
}

// Duration is a time.Duration written as a string in JSON.
type Duration time.Duration

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = Duration(v)
	return err
}
