// Package vendors defines what each supported feature flag service provides, and lists them.
package vendors

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Vendor is a feature flag service whose SDKs can talk to this service.
type Vendor interface {
	Name() string
	// Dialect gives the evaluation rules of the vendor.
	Dialect() engine.Dialect
	// Import converts the native definition of ONE environment (the document its server SDKs download).
	Import(raw []byte) (*flagfile.File, []Warning, error)
	// Render is the reverse of Import: the document sent to the SDKs that evaluate locally. It only reads the flag
	// file, so that an edited file reaches the SDKs.
	Render(file *flagfile.File) ([]byte, error)
	// Fetch downloads the native definition of every environment the credentials give access to.
	Fetch(ctx context.Context, opts FetchOptions) ([]Environment, error)
	// Routes registers the HTTP API used by the official SDKs.
	Routes(mux *http.ServeMux, envs Environments)
}

// Warning is something the operator must know about an imported flag. A flag that cannot be exact gets a warning.
type Warning struct {
	Flag    string `json:"flag,omitempty"`
	Segment string `json:"segment,omitempty"`
	Message string `json:"message"`
}

// FetchOptions are the credentials given to the import command.
type FetchOptions struct {
	URL     string
	Token   string
	Keys    []string // one SDK key per environment, as name=key or key
	Project string
	// Version of the vendor's server, when the answers of its API depend on it and the server does not say it.
	Version  string
	Snapshot []byte // when set, use this instead of the network
	Client   *http.Client
}

// Environment is a downloaded environment.
type Environment struct {
	Project string
	Name    string
	Raw     []byte
}

// Snapshot is the state of a served environment at one point. It never changes.
type Snapshot struct {
	Engine *engine.Engine
	// Payload is the result of Vendor.Render.
	Payload []byte
	ETag    string
	// Revision grows at each change.
	Revision int64

	mu      sync.Mutex
	derived map[string]any
}

// Derived builds a value once per snapshot, whatever the number of SDKs that need it. build must not call it again.
func (s *Snapshot) Derived(name string, build func() any) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.derived[name]; ok {
		return v
	}
	if s.derived == nil {
		s.derived = map[string]any{}
	}
	v := build()
	s.derived[name] = v
	return v
}

// Cached builds a derived document once per snapshot, whatever the number of SDKs asking for it.
func (s *Snapshot) Cached(name string, build func() []byte) []byte {
	data, _ := s.Derived(name, func() any { return build() }).([]byte)
	return data
}

// NextRenderer is implemented by vendors whose SDKs only notice a change when a version number grows. previous is
// the document served until now, nil the first time.
type NextRenderer interface {
	RenderNext(file *flagfile.File, previous []byte) ([]byte, error)
}

// Disagreer is implemented by the vendors that keep, in a flag edited after the import, parts that their official SDKs
// do not read alike. The answers did not change with the edit, but the person who edits must know.
type Disagreer interface {
	Disagreements(file *flagfile.File) []Warning
}

// Simplifier is implemented by the vendors whose flags can be written in several ways that give the same answers.
// Simplify writes them in one way, to compare two files: the result is not a valid file. It must not change the file it
// receives.
type Simplifier interface {
	Simplify(file *flagfile.File) *flagfile.File
}

// Served is an environment served to SDKs.
type Served interface {
	Name() string
	Current() *Snapshot
	// Changed returns a channel closed at the next change. Call it BEFORE Current, or a change can be missed.
	Changed() <-chan struct{}
	// Forward sends a request made by an SDK (usage, registration, events) to the upstream server, if there is one.
	// It never blocks the SDK.
	Forward(path string, header http.Header, body []byte)
	// HasUpstream tells if the environment is a cache in front of the vendor's own server.
	HasUpstream() bool
}

// Encrypted is implemented by the environments that can encrypt what they send, for the vendors having it. The key is
// empty when it is not configured.
type Encrypted interface {
	DecryptionKey() string
}

// KeyChecker is implemented by the vendors that can encrypt what they send, see Encrypted. The error never contains the
// key.
type KeyChecker interface {
	CheckDecryptionKey(key string) error
}

// CheckDecryptionKey tells if an environment of a vendor can use a key. An empty key means no encryption.
func CheckDecryptionKey(vendor, key string) error {
	if key == "" {
		return nil
	}
	v, err := Get(vendor)
	if err != nil {
		return err
	}
	checker, ok := v.(KeyChecker)
	if !ok {
		return fmt.Errorf("decryptionKey is not possible: the SDKs of %s cannot decrypt the flags", vendor)
	}
	if err := checker.CheckDecryptionKey(key); err != nil {
		return fmt.Errorf("invalid decryptionKey: %w", err)
	}
	return nil
}

// KeyKind says what a key gives access to.
type KeyKind string

// Kinds of keys. Client keys are public and never give access to flag definitions.
const (
	ServerKey KeyKind = "server"
	ClientKey KeyKind = "client"
)

// Environments finds the environment a key belongs to.
type Environments interface {
	// Find returns nil when the key is unknown, or has not the expected kind. It compares keys in constant time.
	Find(vendor string, kind KeyKind, key string) Served
}

var registry = map[string]Vendor{} //nolint:gochecknoglobals

// Register adds a vendor. It is called by package vendors/all.
func Register(v Vendor) { registry[v.Name()] = v }

// Get returns a vendor by name.
func Get(name string) (Vendor, error) {
	if v, ok := registry[name]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("unknown vendor %q, expected one of %v", name, Names())
}

// Names lists the registered vendors.
func Names() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// NewEngine compiles a file with the dialect of the vendor it comes from.
func NewEngine(file *flagfile.File) (*engine.Engine, error) {
	v, err := Get(file.Source.Vendor)
	if err != nil {
		return nil, err
	}
	if _, ok := v.Dialect().(engine.Delegator); !ok {
		for key, f := range file.Flags {
			if f == nil {
				continue
			}
			delegates := func(r flagfile.Rule) bool { return r.Flag != "" }
			if slices.ContainsFunc(f.Targeting, delegates) || (f.DefaultRule != nil && delegates(*f.DefaultRule)) {
				return nil, fmt.Errorf("flag %q: a rule cannot serve another flag, the SDKs of %s have nothing like it", key,
					file.Source.Vendor)
			}
		}
	}
	return engine.New(file, v.Dialect())
}
