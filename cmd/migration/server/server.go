// Package server is the HTTP service the official SDKs of the vendors connect to.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Server serves every configured environment.
type Server struct {
	cfg  *Config
	log  *slog.Logger
	envs []*environment
	keys []key
	mux  *http.ServeMux
}

type key struct {
	vendor string
	kind   vendors.KeyKind
	hash   [sha256.Size]byte
	env    *environment
}

var _ vendors.Environments = (*Server)(nil)

// New prepares the service. Nothing is loaded before Run.
func New(cfg *Config, log *slog.Logger) (*Server, error) {
	s := &Server{cfg: cfg, log: log, mux: http.NewServeMux()}
	for _, ec := range cfg.Environments {
		if err := vendors.CheckDecryptionKey(ec.Vendor, ec.DecryptionKey); err != nil {
			return nil, fmt.Errorf("environment %q: %w", ec.Name, err)
		}
		e, err := newEnvironment(ec, log)
		if err != nil {
			return nil, err
		}
		s.envs = append(s.envs, e)
		for _, k := range ec.ServerKeys {
			s.keys = append(s.keys, key{ec.Vendor, vendors.ServerKey, sha256.Sum256([]byte(k)), e})
		}
		for _, k := range ec.ClientKeys {
			s.keys = append(s.keys, key{ec.Vendor, vendors.ClientKey, sha256.Sum256([]byte(k)), e})
		}
	}
	for _, name := range vendors.Names() {
		v, err := vendors.Get(name)
		if err != nil {
			return nil, err
		}
		v.Routes(s.mux, s)
	}
	s.ofrepRoutes()
	s.mux.HandleFunc("GET /migration/health", s.health)
	return s, nil
}

// Find implements vendors.Environments.
func (s *Server) Find(vendor string, kind vendors.KeyKind, k string) vendors.Served {
	hash := sha256.Sum256([]byte(k))
	var found *environment
	for i := range s.keys {
		same := subtle.ConstantTimeCompare(hash[:], s.keys[i].hash[:]) == 1
		if same && s.keys[i].vendor == vendor && s.keys[i].kind == kind {
			found = s.keys[i].env
		}
	}
	if found == nil {
		return nil // a nil *environment in the interface would not be nil
	}
	return found
}

// Handler is the HTTP API.
func (s *Server) Handler() http.Handler { return &compressor{next: s.mux} }

// Start loads the flags and keeps them up to date until ctx is done. One invalid flag file does not stop the other
// environments: its own SDKs get an error, and the health check fails until it is fixed.
func (s *Server) Start(ctx context.Context) (wait func(), err error) {
	var wg sync.WaitGroup
	failed := make([]error, 0, len(s.envs))
	for _, e := range s.envs {
		if err := e.start(ctx, s.cfg.PollingInterval, &wg); err != nil {
			e.log.Error("environment not served until its flag file is fixed", "error", err)
			failed = append(failed, err)
		}
	}
	if len(failed) == len(s.envs) {
		return wg.Wait, errors.Join(failed...)
	}
	return wg.Wait, nil
}

// Run serves until ctx is done.
func (s *Server) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	wait, err := s.Start(ctx)
	defer wait()
	defer cancel()
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr: s.cfg.Listen, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second,
		// Streams end with the service.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	s.log.Info("ready", "address", s.cfg.Listen, "environments", len(s.envs))
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stop, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	if err := srv.Shutdown(stop); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	type status struct {
		Name   string `json:"name"`
		Vendor string `json:"vendor"`
		Ready  bool   `json:"ready"`
		Flags  int    `json:"flags"`
		// Refused tells that the flags served are not the last ones, which are invalid. The reason is in the log only,
		// because this page is public.
		Refused bool `json:"lastChangeRefused,omitempty"`
	}
	list, code := make([]status, 0, len(s.envs)), http.StatusOK
	for _, e := range s.envs {
		st := status{Name: e.cfg.Name, Vendor: e.cfg.Vendor, Refused: e.refused.Load()}
		if c := e.Current(); c != nil {
			st.Ready, st.Flags = true, len(c.Engine.File.Flags)
		} else {
			code = http.StatusServiceUnavailable
		}
		list = append(list, st)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"environments": list})
}
