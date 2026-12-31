// Package guard runs the guarded rollouts: it reads the telemetry of each variation, asks the engine what to do
// and writes the decision to the flag file.
package guard

import (
	"context"
	"errors"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
)

// Source reads the telemetry of one guarded rollout. An implementation keeps what it needs between two calls (the last
// value of the counters), so there is one Source per release.
type Source interface {
	// Poll returns what happened since the previous call. A metric that could not be read is absent from
	// Observation.Samples; the first call only opens the period and returns no sample.
	Poll(ctx context.Context, now time.Time) (engine.Observation, error)
	Close()
}

// SourceFactory opens the source of a guarded rollout.
type SourceFactory func(flagset, flagKey string, p plan.GuardedRollout) (Source, error)

// ErrConflict is returned by Store.Write when the content changed since it was read.
var ErrConflict = errors.New("the flag file changed since it was read")

// Store is where the flag file lives. It must be the location read by the retriever.
type Store interface {
	// Read returns the content and an opaque revision (hash, ETag, commit sha...).
	Read(ctx context.Context) (content []byte, revision string, err error)
	// Write replaces the content only if the revision is still the current one, or returns ErrConflict.
	// message explains the change, for the stores that keep a history.
	Write(ctx context.Context, content []byte, revision, message string) error
}
