package metric

import (
	prom "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	versioncollector "github.com/prometheus/client_golang/prometheus/collectors/version"
)

const (
	flagNameLabel  = "flag_name"
	variationLabel = "variation"
	outcomeLabel   = "outcome"
)

// Outcomes of a call to the validate flags endpoint.
const (
	// ValidateFlagsOutcomeValid is used when all the flags of the file are valid.
	ValidateFlagsOutcomeValid = "valid"
	// ValidateFlagsOutcomeInvalid is used when at least one flag of the file is invalid.
	ValidateFlagsOutcomeInvalid = "invalid"
	// ValidateFlagsOutcomeError is used when the file could not be validated (bad content type, too large, unparseable).
	ValidateFlagsOutcomeError = "error"
)

// FlagNotFoundLabelValue is the value of the flag_name label used for the evaluation of flags that do not exist.
const FlagNotFoundLabelValue = "FLAG_NOT_FOUND"

type MetricsOpts struct {
	// enables per-flag metrics for bulk evaluation endpoints
	EnableBulkMetricFlagNames bool
	// enables the counter of evaluations per variation, used as the exposures of the guarded rollouts
	EnableVariations bool
}

// GOFFSubSystem is the name of the prefix we are using for all the metrics
const GOFFSubSystem = "gofeatureflag"

// NewMetrics is the constructor for the custom metrics
// nolint:funlen
func NewMetrics(opts ...MetricsOpts) (Metrics, error) {
	// default opts
	mo := &MetricsOpts{
		EnableBulkMetricFlagNames: false,
	}

	if len(opts) > 0 {
		mo = &opts[0]
	}
	customRegistry := prom.NewRegistry()

	// counts the number of flag evaluations
	flagEvaluationCounter := prom.NewCounterVec(prom.CounterOpts{
		Name:      "flag_evaluations_total",
		Help:      "Counter events for number of flag evaluation.",
		Subsystem: GOFFSubSystem,
	}, []string{flagNameLabel})

	// counts the number of evaluations of each variation
	flagVariationCounter := prom.NewCounterVec(prom.CounterOpts{
		Name:      "flag_variation_total",
		Help:      "Counter events for number of evaluations per flag and variation.",
		Subsystem: GOFFSubSystem,
	}, []string{flagNameLabel, variationLabel})

	// counts the number of call to the all flag endpoint
	allFlagCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "all_flag_evaluations_total",
		Help:      "Counter events for number of all flags requests.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of bulk evaluations along with flag
	allFlagCounterWithFlag := prom.NewCounterVec(prom.CounterOpts{
		Name:      "all_flags_evaluations_total_with_flag",
		Help:      "Counter events for all flags bulk evaluations with individual flag names",
		Subsystem: GOFFSubSystem,
	}, []string{flagNameLabel})

	// counts the number of tracking events collected through the API
	collectEvalDataCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "collect_eval_data_total",
		Help:      "Counter events for data collector.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of flag changes (create, update, delete) from your configuration
	flagChange := prom.NewCounter(prom.CounterOpts{
		Name:      "flag_changes_total",
		Help:      "Counter that counts the number of flag changes.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of new flag created from your configuration
	flagCreateCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "flag_create_total",
		Help:      "Counter that counts the number of flag created.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of flag deleted from your configuration
	flagDeleteCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "flag_delete_total",
		Help:      "Counter that counts the number of flag deleted.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of flag updated from your configuration
	flagUpdateCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "flag_update_total",
		Help:      "Counter that counts the number of flag updated.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of update per flag
	flagUpdateCounterVec := prom.NewCounterVec(prom.CounterOpts{
		Name:      "flag_update",
		Help:      "Counter events for number of update per flag.",
		Subsystem: GOFFSubSystem,
	}, []string{flagNameLabel})

	// counts the number of delete per flag
	flagDeleteCounterVec := prom.NewCounterVec(prom.CounterOpts{
		Name:      "flag_delete",
		Help:      "Counter events for number of delete per flag.",
		Subsystem: GOFFSubSystem,
	}, []string{flagNameLabel})

	// flagCreateCounterVec counts the number of create per flag
	flagCreateCounterVec := prom.NewCounterVec(prom.CounterOpts{
		Name:      "flag_create",
		Help:      "Counter events for number of create per flag.",
		Subsystem: GOFFSubSystem,
	}, []string{flagNameLabel})

	// counts the number of flag updated from your configuration
	forceRefreshCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "force_refresh",
		Help:      "Counter that counts the number of force refresh.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of call to the validate flags endpoint per outcome
	validateFlagsCounterVec := prom.NewCounterVec(prom.CounterOpts{
		Name:      "validate_flags_total",
		Help:      "Counter events for number of calls to the validate flags endpoint, per outcome.",
		Subsystem: GOFFSubSystem,
	}, []string{outcomeLabel})

	// counts the number of call to the flag configuration endpoint
	flagConfigurationCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "flag_configuration_total",
		Help:      "Counter events for number of configuration api requests.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of calls to the flag change endpoint (flag_changes_total counts the changes of the flags)
	flagChangeRequestCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "flag_change_requests_total",
		Help:      "Counter events for number of flag change api requests.",
		Subsystem: GOFFSubSystem,
	})

	// counts the number of calls to the manifest endpoint
	getManifestCounter := prom.NewCounter(prom.CounterOpts{
		Name:      "get_manifest_total",
		Help:      "Counter events for number of getManifest api requests.",
		Subsystem: GOFFSubSystem,
	})

	metricToRegister := []prom.Collector{
		flagEvaluationCounter,
		flagVariationCounter,
		allFlagCounter,
		allFlagCounterWithFlag,
		collectEvalDataCounter,
		flagChange,
		flagCreateCounter,
		flagDeleteCounter,
		flagUpdateCounter,
		flagUpdateCounterVec,
		flagDeleteCounterVec,
		flagCreateCounterVec,
		forceRefreshCounter,
		validateFlagsCounterVec,
		flagConfigurationCounter,
		flagChangeRequestCounter,
		getManifestCounter,
		versioncollector.NewCollector(GOFFSubSystem),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		collectors.NewGoCollector(),
	}

	// register all the metric in the custom registry
	for _, metric := range metricToRegister {
		if err := customRegistry.Register(metric); err != nil {
			return Metrics{}, err
		}
	}

	return Metrics{
		opts:                     *mo,
		flagEvaluationCounter:    *flagEvaluationCounter,
		flagVariationCounter:     *flagVariationCounter,
		allFlagCounter:           allFlagCounter,
		allFlagCounterWithFlag:   *allFlagCounterWithFlag,
		collectEvalDataCounter:   collectEvalDataCounter,
		flagChange:               flagChange,
		flagCreateCounter:        flagCreateCounter,
		flagDeleteCounter:        flagDeleteCounter,
		flagUpdateCounter:        flagUpdateCounter,
		flagUpdateCounterVec:     *flagUpdateCounterVec,
		flagDeleteCounterVec:     *flagDeleteCounterVec,
		flagCreateCounterVec:     *flagCreateCounterVec,
		forceRefreshCounter:      forceRefreshCounter,
		validateFlagsCounterVec:  *validateFlagsCounterVec,
		flagConfigurationCounter: flagConfigurationCounter,
		flagChangeRequestCounter: flagChangeRequestCounter,
		getManifestCounter:       getManifestCounter,
		Registry:                 customRegistry,
	}, nil
}

// Metrics is a struct containing all custom prometheus metrics
type Metrics struct {
	opts                     MetricsOpts
	Registry                 *prom.Registry
	flagEvaluationCounter    prom.CounterVec
	flagVariationCounter     prom.CounterVec
	allFlagCounter           prom.Counter
	allFlagCounterWithFlag   prom.CounterVec
	collectEvalDataCounter   prom.Counter
	flagChange               prom.Counter
	flagCreateCounter        prom.Counter
	flagDeleteCounter        prom.Counter
	flagUpdateCounter        prom.Counter
	forceRefreshCounter      prom.Counter
	validateFlagsCounterVec  prom.CounterVec
	flagConfigurationCounter prom.Counter
	flagChangeRequestCounter prom.Counter
	flagUpdateCounterVec     prom.CounterVec
	flagDeleteCounterVec     prom.CounterVec
	flagCreateCounterVec     prom.CounterVec
	getManifestCounter       prom.Counter
}

func (m *Metrics) IncFlagEvaluation(flagName string) {
	if m.flagEvaluationCounter.MetricVec != nil {
		labels := prom.Labels{flagNameLabel: flagName}
		m.flagEvaluationCounter.With(labels).Inc()
	}
}

// IncFlagVariation increment the number of evaluations of a variation.
func (m *Metrics) IncFlagVariation(flagName, variation string) {
	if m.opts.EnableVariations && m.flagVariationCounter.MetricVec != nil {
		m.flagVariationCounter.With(prom.Labels{flagNameLabel: flagName, variationLabel: variation}).Inc()
	}
}

// IncFlagNotFoundEvaluation increment the number of evaluation of flags that do not exist.
// We are not using the flag key as label, because every unknown key sent by a client would create
// a new time series that is never deleted.
func (m *Metrics) IncFlagNotFoundEvaluation() {
	m.IncFlagEvaluation(FlagNotFoundLabelValue)
}

// IncAllFlag increment the number call to AllFlag
func (m *Metrics) IncAllFlag(flagNames ...string) {
	if m.allFlagCounter != nil {
		m.allFlagCounter.Inc()
	}

	if m.ShouldCollectBulkMetrics() {
		for _, flagName := range flagNames {
			m.allFlagCounterWithFlag.With(prom.Labels{flagNameLabel: flagName}).Inc()
		}
	}
}

// IncForceRefresh increment the number call to ForceRefresh
func (m *Metrics) IncForceRefresh() {
	if m.forceRefreshCounter != nil {
		m.forceRefreshCounter.Inc()
	}
}

// IncValidateFlags increment the number of call to the validate flags endpoint for the given outcome
// (ValidateFlagsOutcomeValid, ValidateFlagsOutcomeInvalid or ValidateFlagsOutcomeError).
func (m *Metrics) IncValidateFlags(outcome string) {
	if m.validateFlagsCounterVec.MetricVec != nil {
		m.validateFlagsCounterVec.With(prom.Labels{outcomeLabel: outcome}).Inc()
	}
}

// IncCollectEvalData is collecting the number of events collected through the API.
func (m *Metrics) IncCollectEvalData(numberEvents float64) {
	if m.collectEvalDataCounter != nil {
		m.collectEvalDataCounter.Add(numberEvents)
	}
}

// IncFlagUpdated is incrementing the counters when a flag is updated.
func (m *Metrics) IncFlagUpdated(flagName string) {
	if m.flagUpdateCounterVec.MetricVec != nil {
		m.flagUpdateCounterVec.With(prom.Labels{flagNameLabel: flagName}).Inc()
		m.flagUpdateCounter.Inc()
	}
}

// IncFlagDeleted is incrementing the counters when a flag is deleted.
func (m *Metrics) IncFlagDeleted(flagName string) {
	if m.flagDeleteCounterVec.MetricVec != nil {
		m.flagDeleteCounterVec.With(prom.Labels{flagNameLabel: flagName}).Inc()
		m.flagDeleteCounter.Inc()
	}
}

// IncFlagCreated is incrementing the counters when a flag is created.
func (m *Metrics) IncFlagCreated(flagName string) {
	if m.flagCreateCounterVec.MetricVec != nil {
		m.flagCreateCounterVec.With(prom.Labels{flagNameLabel: flagName}).Inc()
		m.flagCreateCounter.Inc()
	}
}

// IncFlagChange is incrementing the counters when a flag is created, updated or deleted.
func (m *Metrics) IncFlagChange() {
	if m.flagChange != nil {
		m.flagChange.Inc()
	}
}

// IncFlagConfigurationCall is incrementing the counters when the flag configuration endpoint is called.
func (m *Metrics) IncFlagConfigurationCall() {
	if m.flagConfigurationCounter != nil {
		m.flagConfigurationCounter.Inc()
	}
}

// IncFlagChangeCall is incrementing the counters when the flag change endpoint is called.
func (m *Metrics) IncFlagChangeCall() {
	if m.flagChangeRequestCounter != nil {
		m.flagChangeRequestCounter.Inc()
	}
}

// IncGetManifestCall is incrementing the counters when the manifest endpoint is called.
func (m *Metrics) IncGetManifestCall() {
	if m.getManifestCounter != nil {
		m.getManifestCounter.Inc()
	}
}

func (m *Metrics) ShouldCollectBulkMetrics() bool {
	return m.opts.EnableBulkMetricFlagNames && m.allFlagCounterWithFlag.MetricVec != nil
}
