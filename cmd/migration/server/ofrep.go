package server

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// maxContext bounds the size of an evaluation context.
const maxContext = 1 << 20

// ContextConverter is implemented by vendors whose context is not the flat map of OpenFeature.
type ContextConverter interface {
	// FromOpenFeature converts an OpenFeature context the way the OpenFeature provider of the vendor does.
	FromOpenFeature(ctx map[string]any) map[string]any
}

// AnswerConverter is implemented by vendors whose answers are not only a value.
type AnswerConverter interface {
	// ToOpenFeature gives the value and the variant that the OpenFeature provider of the vendor gives.
	ToOpenFeature(a engine.Answer) (value any, variant string)
}

// OffAnswerer is implemented by vendors whose SDKs say that a flag is off when nothing in it gives an answer. For the
// others, the application then uses its default value.
type OffAnswerer interface {
	// NothingServed gives the value and the variant of a flag that is off.
	NothingServed() (value any, variant string)
}

// RequestFinder is implemented by vendors whose requests say more than a key to choose an environment.
type RequestFinder interface {
	// FindRequest gives the environment that a request can evaluate on the vendor's own routes, or nil.
	FindRequest(r *http.Request, envs vendors.Environments) vendors.Served
}

type ofrepAnswer struct {
	Key          string         `json:"key"`
	Value        any            `json:"value,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	Variant      string         `json:"variant,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	ErrorCode    string         `json:"errorCode,omitempty"`
	ErrorDetails string         `json:"errorDetails,omitempty"`
}

// ofrepRoutes serves the OpenFeature Remote Evaluation Protocol. An application using OpenFeature can then run its
// current provider and this service side by side with the multi-provider before leaving the vendor's SDK.
func (s *Server) ofrepRoutes() {
	s.mux.HandleFunc("POST /ofrep/v1/evaluate/flags/{key...}", s.ofrepOne)
	s.mux.HandleFunc("POST /ofrep/v1/evaluate/flags", s.ofrepAll)
}

// findServer finds the environment of a request, whatever the vendor. The keys that are exactly the one of an
// environment come first, because a RequestFinder can have an environment open to everybody.
func (s *Server) findServer(r *http.Request) *environment {
	key := r.Header.Get("X-API-Key")
	if rest, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && key == "" {
		key = rest
	}
	var finders []RequestFinder
	for _, name := range vendors.Names() {
		if v, err := vendors.Get(name); err == nil {
			if f, ok := v.(RequestFinder); ok {
				finders = append(finders, f)
				continue
			}
		}
		if e, ok := s.Find(name, vendors.ServerKey, key).(*environment); ok {
			return e
		}
	}
	for _, f := range finders {
		if e, ok := f.FindRequest(r, s).(*environment); ok {
			return e
		}
	}
	return nil
}

// ofrepRequest reads the request; it has already answered when ok is false.
func (s *Server) ofrepRequest(w http.ResponseWriter, r *http.Request, flag string) (
	env *environment, snap *vendors.Snapshot, ctx map[string]any, ok bool,
) {
	env = s.findServer(r)
	if env == nil {
		writeJSON(w, http.StatusUnauthorized, ofrepAnswer{Key: flag, ErrorCode: "GENERAL", ErrorDetails: "unknown key"})
		return nil, nil, nil, false
	}
	if snap = env.Current(); snap == nil {
		writeJSON(w, http.StatusServiceUnavailable,
			ofrepAnswer{Key: flag, ErrorCode: "PROVIDER_NOT_READY", ErrorDetails: "flags are not loaded yet"})
		return nil, nil, nil, false
	}
	var body struct {
		Context map[string]any `json:"context"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxContext)).Decode(&body); err != nil {
		code := http.StatusBadRequest
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			code = http.StatusRequestEntityTooLarge
		}
		writeJSON(w, code, ofrepAnswer{Key: flag, ErrorCode: "PARSE_ERROR", ErrorDetails: "the body is not valid"})
		return nil, nil, nil, false
	}
	ctx = body.Context
	if ctx == nil {
		ctx = map[string]any{}
	}
	if c, converts := env.vendor.(ContextConverter); converts {
		ctx = c.FromOpenFeature(ctx)
	}
	return env, snap, ctx, true
}

func (s *Server) ofrepOne(w http.ResponseWriter, r *http.Request) {
	flag := r.PathValue("key")
	env, snap, ctx, ok := s.ofrepRequest(w, r, flag)
	if !ok {
		return
	}
	answer, code := toOFREP(env.vendor, flag, snap.Engine.Evaluate(flag, ctx))
	writeJSON(w, code, answer)
}

func (s *Server) ofrepAll(w http.ResponseWriter, r *http.Request) {
	env, snap, ctx, ok := s.ofrepRequest(w, r, "")
	if !ok {
		return
	}
	flags := snap.Engine.File.Flags
	list := make([]ofrepAnswer, 0, len(flags))
	for _, key := range slices.Sorted(maps.Keys(flags)) {
		answer, _ := toOFREP(env.vendor, key, snap.Engine.Evaluate(key, ctx))
		list = append(list, answer)
	}
	writeJSON(w, http.StatusOK, map[string]any{"flags": list})
}

func toOFREP(v vendors.Vendor, key string, a engine.Answer) (ofrepAnswer, int) {
	out := ofrepAnswer{Key: key}
	off, offAnswers := v.(OffAnswerer)
	switch {
	case a.Reason == engine.ReasonNotFound:
		out.ErrorCode, out.ErrorDetails = "FLAG_NOT_FOUND", "the flag does not exist"
		return out, http.StatusNotFound
	case a.Reason == engine.ReasonError:
		out.ErrorCode, out.ErrorDetails = "GENERAL", a.Error
		return out, http.StatusBadRequest
	case a.Variation == "" && !offAnswers:
		// OFREP has no portable way to say "use the default value of the application" without an error.
		out.ErrorCode, out.ErrorDetails = "FLAG_NOT_FOUND", "the flag serves the default value of the application"
		return out, http.StatusNotFound
	}
	out.Value, out.Variant = a.Value, a.Variation
	if a.Variation == "" {
		out.Value, out.Variant = off.NothingServed()
	} else if c, converts := v.(AnswerConverter); converts {
		out.Value, out.Variant = c.ToOpenFeature(a)
	}
	switch a.Reason {
	case engine.ReasonOff, engine.ReasonRequirement:
		out.Reason = "DISABLED"
	case engine.ReasonRule:
		out.Reason = "TARGETING_MATCH"
		out.Metadata = map[string]any{}
		if a.RuleName != "" {
			out.Metadata["rule"] = a.RuleName
		}
	default:
		out.Reason = "DEFAULT"
	}
	return out, http.StatusOK
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
