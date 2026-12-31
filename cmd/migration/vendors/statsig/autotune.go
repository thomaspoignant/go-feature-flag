package statsig

import (
	"errors"
	"math"
	"math/rand/v2"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// An Autotune AI experiment (a contextual bandit, "cmab" in the documents) becomes a flag with one split. Each bucket
// is a group, and its extra fields hold what Statsig learned about it. Before the first training the groups are
// shared evenly. After it, a share of the users (sampleRate) explores the groups AT RANDOM, in Statsig too, and the
// others get the group with the best score.

// autotuneSettings are the extra fields of the split.
type autotuneSettings struct {
	SampleRate     float64 `json:"sampleRate,omitempty"`
	HigherIsBetter bool    `json:"higherIsBetter,omitempty"`
	Trained        bool    `json:"trained,omitempty"`
}

// autotuneGroup are the extra fields of a bucket.
type autotuneGroup struct {
	ID        string           `json:"id"`
	GroupName string           `json:"groupName"`
	Stats     *nativeGroupStat `json:"stats,omitempty"`
}

// autotuneSplitter sets InExperiment for the users that explore: their rule id ends with ":explore".
func autotuneSplitter(s *flagfile.Split, scope engine.Scope) (engine.Splitter, error) {
	if len(s.Buckets) == 0 {
		return nil, errors.New("an autotune split needs groups")
	}
	var settings autotuneSettings
	if err := fromExtra(s.Extra, &settings); err != nil {
		return nil, err
	}
	groups := make([]autotuneGroup, len(s.Buckets))
	for i := range s.Buckets {
		if err := fromExtra(s.Buckets[i].Extra, &groups[i]); err != nil {
			return nil, err
		}
	}
	salt := s.Salt
	if salt == "" {
		_, salt = splitKey(scope.Flag)
	}
	//nolint:unparam // the results of a Splitter
	pick := func(i int, explore bool) (engine.Outcome, bool, error) {
		return engine.Outcome{Variation: s.Buckets[i].Variation, InExperiment: explore}, true, nil
	}
	return func(e *engine.Eval) (engine.Outcome, bool, error) {
		u := prepared(e)
		h := float64(hash(salt+"."+u.unit(s.Attribute)) % 10000)
		if !settings.Trained {
			return pick(int(h/(10000/float64(len(groups)))), true)
		}
		if h < settings.SampleRate*10000 {
			e.Unstable()
			if i := sample(groups); i >= 0 {
				return pick(i, true)
			}
		}
		i, drawn := best(groups, u, settings.HigherIsBetter)
		if drawn {
			e.Unstable()
		}
		return pick(i, false)
	}, nil
}

// sample draws a group: the less a group was tried, the more often it is drawn. -1 means no group.
func sample(groups []autotuneGroup) int {
	count := func(g autotuneGroup) float64 {
		if g.Stats == nil {
			return 1
		}
		return 1 + float64(g.Stats.Records)
	}
	total := 0.0
	for _, g := range groups {
		total += 1 / count(g)
	}
	sum, value := 0.0, rand.Float64() // #nosec G404 -- not for security
	for i, g := range groups {
		sum += 1 / (count(g) / total)
		if value < sum {
			return i
		}
	}
	return -1
}

// best gives the group with the best score. It is drawn at random when no group has one.
func best(groups []autotuneGroup, u *user, higher bool) (group int, drawn bool) {
	found, bestScore := -1, math.Inf(1)
	for i, g := range groups {
		if g.Stats == nil || len(g.Stats.WeightsNumerical)+len(g.Stats.WeightsCategorical) == 0 {
			continue
		}
		score := g.Stats.Alpha + g.Stats.Intercept
		for name, weights := range g.Stats.WeightsCategorical {
			if v, ok := u.field(name).(string); ok && v != "" {
				score += weights[v]
			}
		}
		for name, weight := range g.Stats.WeightsNumerical {
			if v, ok := u.field(name).(float64); ok {
				score += v * weight
			}
		}
		if found < 0 || (higher && score > bestScore) || (!higher && score < bestScore) {
			found, bestScore = i, score
		}
	}
	if found < 0 {
		return rand.IntN(len(groups)), true // #nosec G404 -- like the SDK
	}
	return found, false
}
