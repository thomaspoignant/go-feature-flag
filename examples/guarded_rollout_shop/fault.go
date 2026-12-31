package main

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"strconv"
	"strings"
	"time"
)

// The kinds of faults.
const (
	faultNone       = "none"
	faultError      = "error"      // the new code answers 500
	faultLatency    = "latency"    // the new code is slower, size multiplies the duration
	faultHang       = "hang"       // the new code never answers, the client gives up
	faultCrash      = "crash"      // the process of the new code dies (size and share of 1), or drops the connection
	faultConversion = "conversion" // the new code answers 200 but loses the purchase
	faultDependency = "dependency" // the payment service fails for the calls of the new code
	faultShared     = "shared"     // the new code keeps connections of the inventory, everybody waits for one
)

const headerFault = "X-Bug" // the gateway tells the code under test which bug it has for this request

// Scenario is a release and what goes wrong with it.
type Scenario struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Size is the probability that an affected request suffers, or the multiplier of the duration for latency.
	Size float64 `json:"size"`
	// Share is the share of the users who are affected, 0 is everybody.
	Share float64 `json:"share"`
	// Onset and Ramp are in seconds. The onset is counted from the first request served by the new variation.
	Onset float64 `json:"onset"`
	Ramp  float64 `json:"ramp"`
	RPS   float64 `json:"rps"`
	// Swing is the amplitude of the traffic over a minute, 0.3 goes from 70% to 130%.
	Swing float64 `json:"swing"`
	// Both is an incident that has nothing to do with the release: both variations have the fault.
	Both bool `json:"both,omitempty"`
}

// Harmful is true when the release has to be undone.
func (s Scenario) Harmful() bool { return s.Kind != faultNone && s.Kind != "" && !s.Both }

func (s Scenario) validate() error {
	switch s.Kind {
	case "", faultNone, faultError, faultLatency, faultHang, faultCrash, faultConversion, faultDependency, faultShared:
	default:
		return fmt.Errorf("unknown kind of fault %q", s.Kind)
	}
	if s.Kind == faultLatency && s.Size < 1 {
		return fmt.Errorf("the size of a latency fault is a multiplier, got %v", s.Size)
	}
	return nil
}

func readScenarios(path string) ([]Scenario, error) {
	content, err := os.ReadFile(path) //nolint:gosec // the path is given by the person who runs the bench
	if err != nil {
		return nil, err
	}
	var out []Scenario
	if err := json.Unmarshal(content, &out); err != nil {
		return nil, err
	}
	for i := range out {
		if err := out[i].validate(); err != nil {
			return nil, fmt.Errorf("scenario %d: %w", i, err)
		}
		if out[i].RPS == 0 {
			out[i].RPS = 60
		}
	}
	return out, nil
}

// bug is the effect of the fault on one request. The zero value does nothing.
type bug struct {
	kind string
	size float64
}

// bugFor returns the effect of the fault on a request at the given time since the first exposure.
func (s Scenario) bugFor(user, variation string, since time.Duration) bug {
	elapsed := since.Seconds() - s.Onset
	if s.Kind == faultNone || s.Kind == "" || elapsed < 0 || (variation != variationNew && !s.Both) {
		return bug{}
	}
	if s.Share > 0 && s.Share < 1 && draw(user, "affected") >= s.Share {
		return bug{}
	}
	progress := 1.0
	if s.Ramp > 0 {
		progress = min(1, elapsed/s.Ramp)
	}
	if s.Kind == faultLatency {
		return bug{kind: s.Kind, size: 1 + (s.Size-1)*progress}
	}
	return bug{kind: s.Kind, size: s.Size * progress}
}

func (b bug) String() string {
	if b.kind == "" {
		return ""
	}
	return b.kind + ";" + strconv.FormatFloat(b.size, 'g', 6, 64)
}

func parseBug(s string) bug {
	kind, size, ok := strings.Cut(s, ";")
	if !ok {
		return bug{}
	}
	v, _ := strconv.ParseFloat(size, 64)
	return bug{kind: kind, size: v}
}

// draw returns a stable number in [0, 1) for a user.
func draw(user, salt string) float64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(salt + "/" + user))
	x := h.Sum64()
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return float64(x>>11) / (1 << 53)
}
