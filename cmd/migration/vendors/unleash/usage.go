package unleash

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	defaultFlush = 10 * time.Second
	pathBulk     = "/api/client/metrics/bulk"
	// maxGroups sends the usage before the end of the interval, to bound the memory.
	maxGroups = 10000
	// maxAge is the oldest usage kept with its own time.
	maxAge = 24 * time.Hour
)

// sdkMetrics is what an SDK sends at each interval.
type sdkMetrics struct {
	AppName       string            `json:"appName"`
	ImpactMetrics []json.RawMessage `json:"impactMetrics"`
	Bucket        *struct {
		Start   string                `json:"start"`
		Toggles map[string]flagCounts `json:"toggles"`
	} `json:"bucket"`
}

type flagCounts struct {
	Yes      int64            `json:"yes"`
	No       int64            `json:"no"`
	Variants map[string]int64 `json:"variants"`
}

func (c flagCounts) valid() bool {
	for _, n := range c.Variants {
		if n < 0 {
			return false
		}
	}
	return c.Yes >= 0 && c.No >= 0
}

var errMetrics = errors.New("the metrics need an appName and a bucket with the counts of each flag")

func parseMetrics(body []byte) (*sdkMetrics, error) {
	var m sdkMetrics
	if json.Unmarshal(body, &m) != nil || m.AppName == "" || m.Bucket == nil {
		return nil, errMetrics
	}
	for _, c := range m.Bucket.Toggles {
		if !c.valid() {
			return nil, errMetrics
		}
	}
	return &m, nil
}

type usageKey struct {
	app, flag string
	hour      time.Time
}

// usage groups what all the SDKs report, as thousands of browsers would otherwise mean thousands of requests to the
// upstream server. What was not sent yet is lost when the service stops: at most one interval.
type usage struct {
	every  time.Duration
	mu     sync.Mutex
	groups map[vendors.Served]map[usageKey]*flagCounts
}

func newUsage(every time.Duration) *usage {
	if every <= 0 {
		every = defaultFlush
	}
	return &usage{every: every, groups: map[vendors.Served]map[usageKey]*flagCounts{}}
}

func (u *usage) add(env vendors.Served, m *sdkMetrics, now time.Time) {
	if !env.HasUpstream() || len(m.Bucket.Toggles) == 0 {
		return
	}
	// Unleash stores the usage by hour.
	at, err := time.Parse(time.RFC3339, m.Bucket.Start)
	if err != nil || at.After(now) || now.Sub(at) > maxAge {
		at = now
	}
	hour := at.UTC().Truncate(time.Hour)
	u.mu.Lock()
	groups := u.groups[env]
	if groups == nil {
		groups = map[usageKey]*flagCounts{}
		u.groups[env] = groups
		time.AfterFunc(u.every, func() { u.flush(env) })
	}
	for flag, c := range m.Bucket.Toggles {
		k := usageKey{m.AppName, flag, hour}
		sum := groups[k]
		if sum == nil {
			sum = &flagCounts{Variants: map[string]int64{}}
			groups[k] = sum
		}
		sum.Yes += c.Yes
		sum.No += c.No
		for name, n := range c.Variants {
			sum.Variants[name] += n
		}
	}
	full := len(groups) >= maxGroups
	u.mu.Unlock()
	if full {
		u.flush(env)
	}
}

type bulkMetric struct {
	FeatureName string    `json:"featureName"`
	AppName     string    `json:"appName"`
	Environment string    `json:"environment"`
	Timestamp   time.Time `json:"timestamp"`
	flagCounts
}

func (u *usage) flush(env vendors.Served) {
	u.mu.Lock()
	groups := u.groups[env]
	delete(u.groups, env)
	u.mu.Unlock()
	if len(groups) == 0 {
		return
	}
	name := env.Name()
	if s := env.Current(); s != nil && s.Engine.File.Source.Environment != "" {
		name = s.Engine.File.Source.Environment
	}
	list := make([]bulkMetric, 0, len(groups))
	for k, c := range groups {
		list = append(list, bulkMetric{k.flag, k.app, name, k.hour, *c})
	}
	body, err := json.Marshal(map[string]any{"applications": []any{}, "metrics": list})
	if err != nil {
		return
	}
	env.Forward(pathBulk, http.Header{"Content-Type": {jsonType}}, body)
}

// usageHeaders keeps the headers that describe the SDK. The token is replaced by the one of the upstream server.
func usageHeaders(r *http.Request) http.Header {
	out := http.Header{"Content-Type": {jsonType}}
	for k, v := range r.Header {
		if k == "User-Agent" || strings.HasPrefix(k, "Unleash-") || strings.HasPrefix(k, "X-Unleash-") {
			out[k] = v
		}
	}
	return out
}
