package stream

import (
	"maps"
	"time"

	"github.com/thomaspoignant/go-feature-flag/notifier"
)

// defaultSSEHeartbeatInterval is the default interval between two SSE heartbeat comments.
const defaultSSEHeartbeatInterval = 30 * time.Second

// DefaultWriteTimeout is the default time given to a client to accept what is written to it.
const DefaultWriteTimeout = 10 * time.Second

type options struct {
	includeFlagDetails   bool
	sseHeartbeatInterval time.Duration
	writeTimeout         time.Duration
}

// Option configures flag change streams.
type Option func(*options)

// WithFlagDetails controls whether stream payloads include flag definitions.
func WithFlagDetails(include bool) Option {
	return func(options *options) {
		options.includeFlagDetails = include
	}
}

// WithSSEHeartbeatInterval sets the interval between two SSE heartbeat comments,
// sent to keep idle connections open through proxies. A value <= 0 disables the heartbeat.
func WithSSEHeartbeatInterval(interval time.Duration) Option {
	return func(options *options) {
		options.sseHeartbeatInterval = interval
	}
}

// WithWriteTimeout sets the time given to a WebSocket or SSE client to accept what is written
// to it, the client is disconnected when it is exceeded. A value <= 0 keeps the default.
func WithWriteTimeout(timeout time.Duration) Option {
	return func(options *options) {
		if timeout > 0 {
			options.writeTimeout = timeout
		}
	}
}

func newOptions(opts ...Option) options {
	options := options{
		includeFlagDetails:   true,
		sseHeartbeatInterval: defaultSSEHeartbeatInterval,
		writeTimeout:         DefaultWriteTimeout,
	}
	for _, opt := range opts {
		opt(&options)
	}
	return options
}

type flagChangeNames struct {
	Deleted map[string]struct{} `json:"deleted"`
	Added   map[string]struct{} `json:"added"`
	Updated map[string]struct{} `json:"updated"`
}

func flagChangePayload(diff notifier.DiffCache, includeFlagDetails bool) any {
	diff.Updated = updatedWithDependents(diff)
	if includeFlagDetails {
		return diff
	}
	return flagChangeNames{
		Deleted: mapKeys(diff.Deleted),
		Added:   mapKeys(diff.Added),
		Updated: mapKeys(diff.Updated),
	}
}

// updatedWithDependents reports the dependents as updated: clients such as the web provider
// only fetch the flags listed in the message and would keep an outdated value for the others.
// It returns a copy because the diff is shared with the other notifiers.
func updatedWithDependents(diff notifier.DiffCache) map[string]notifier.DiffUpdated {
	if len(diff.Dependents) == 0 {
		return diff.Updated
	}
	updated := make(map[string]notifier.DiffUpdated, len(diff.Updated)+len(diff.Dependents))
	maps.Copy(updated, diff.Updated)
	for key, f := range diff.Dependents {
		updated[key] = notifier.DiffUpdated{Before: f, After: f}
	}
	return updated
}

func mapKeys[T any](values map[string]T) map[string]struct{} {
	keys := make(map[string]struct{}, len(values))
	for key := range values {
		keys[key] = struct{}{}
	}
	return keys
}
