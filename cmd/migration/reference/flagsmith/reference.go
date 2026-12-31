// Package flagsmith runs the open source evaluators of Flagsmith, to compare their answers with ours: the one of the
// Go SDK, or the Python core used by the server of Flagsmith when an interpreter is available (see PythonEnv).
//
//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package flagsmith

import (
	"bufio"
	"bytes"
	_ "embed" // the Python script
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/engine_eval"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/environments"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/features"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/segments"
	"github.com/Flagsmith/flagsmith-go-client/v5/trait"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// PythonEnv is the environment variable naming a Python interpreter where the package "flagsmith" is installed
// (pip install flagsmith). Users are then compared with the answers of the server of Flagsmith, which every SDK in
// remote evaluation gets. Without it they are compared with the answers of the Go SDK in local evaluation.
const PythonEnv = "MIGRATION_FLAGSMITH_PYTHON"

// Reference implements prove.Reference.
type Reference struct{}

var (
	_ prove.Reference  = Reference{}
	_ prove.ReasonText = Reference{}
	_ prove.Peer       = Reference{}
	_ prove.Sender     = Reference{}
)

// Sends implements prove.Sender: a trait is a text, a number or a boolean.
func (Reference) Sends(place []string, value any) bool {
	_, isText := value.(string)
	switch {
	case len(place) == 1:
		return isText && place[0] == "identifier" // the SDK has no way to give the key of an identity
	case len(place) != 2 || place[0] != "traits": //nolint:mnd // "traits" and the name of one
		return false
	}
	_, isNumber := value.(float64)
	_, isBool := value.(bool)
	return isText || isNumber || isBool
}

// Peer implements prove.Peer. The Go SDK and the Python core do not agree on the users whose place is exactly the
// limit of a percentage, for example. By default our engine answers like the Python core, for the SDKs in remote
// evaluation.
func (Reference) Peer(user map[string]any) map[string]any {
	user = maps.Clone(user)
	if user == nil {
		user = map[string]any{}
	}
	if user["engine"] = "go"; python() != "" {
		delete(user, "engine")
	}
	return user
}

// ReasonIsText implements prove.ReasonText: the reason has the name of the segment, as people read it.
func (Reference) ReasonIsText() {}

func python() string { return os.Getenv(PythonEnv) }

// Vendor implements prove.Reference.
func (Reference) Vendor() string { return "flagsmith" }

// Version implements prove.Reference.
func (Reference) Version() string {
	if python() != "" {
		return "flagsmith-flag-engine (Python core, remote evaluation)"
	}
	return "github.com/Flagsmith/flagsmith-go-client/v5 (Go SDK, local evaluation). " +
		"Set " + PythonEnv + " to compare with the core of the server"
}

// New implements prove.Reference.
func (Reference) New(raw []byte) (prove.Evaluator, error) {
	if python() != "" {
		return newPythonEvaluator(python(), raw)
	}
	var env environments.EnvironmentModel
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	e := &evaluator{evaluate: evaluateGo(&env)}
	if canSplit(raw, &env) {
		alone := map[string]func(user map[string]any) (map[string]prove.Outcome, error){}
		e.alone = func(flag string, user map[string]any) (map[string]prove.Outcome, error) {
			if alone[flag] == nil {
				alone[flag] = evaluateGo(only(&env, flag))
			}
			return alone[flag](user)
		}
	}
	return e, nil
}

// canSplit tells if the answer of a feature only depends on its own states: no segment reads another feature.
func canSplit(raw []byte, env *environments.EnvironmentModel) bool {
	if env.Project == nil || bytes.Contains(raw, []byte("$.f")) || bytes.Contains(raw, []byte("$[")) {
		return false
	}
	known := map[int]bool{}
	for _, s := range env.Project.Segments {
		if known[s.ID] {
			return false // the last one with a number wins
		}
		known[s.ID] = true
	}
	return true
}

// only keeps what decides of one feature.
func only(env *environments.EnvironmentModel, flag string) *environments.EnvironmentModel {
	other := func(fs *features.FeatureStateModel) bool { return fs.Feature == nil || fs.Feature.Name != flag }
	out, project := *env, *env.Project
	out.FeatureStates = slices.DeleteFunc(slices.Clone(env.FeatureStates), other)
	project.Segments = slices.DeleteFunc(slices.Clone(project.Segments), func(s *segments.SegmentModel) bool {
		return !slices.ContainsFunc(s.FeatureStates, func(fs *features.FeatureStateModel) bool { return !other(fs) })
	})
	out.Project = &project
	return &out
}

// evaluateGo answers with the Go SDK.
func evaluateGo(env *environments.EnvironmentModel) func(user map[string]any) (map[string]prove.Outcome, error) {
	context := engine_eval.MapEnvironmentDocumentToEvaluationContext(env)
	without := engine_eval.RemoveIdentityFromContext(&context)
	return func(user map[string]any) (map[string]prove.Outcome, error) {
		ec := without
		if id, ok := user["identifier"].(string); ok {
			var traits []*trait.Trait //nolint:prealloc // nil without traits, like an application does
			list, _ := user["traits"].(map[string]any)
			for k, v := range list {
				traits = append(traits, &trait.Trait{TraitKey: k, TraitValue: v})
			}
			ec = engine_eval.MapContextAndIdentityDataToContext(context, id, traits)
			if key, ok := user["key"].(string); ok {
				ec.Identity.Key = key
			}
		}
		out := map[string]prove.Outcome{}
		for name, f := range flagengine.GetEvaluationResult(&ec).Flags {
			out[name] = outcome(f.Enabled, f.Value, f.Variant, f.Reason)
		}
		return out, nil
	}
}

// evaluator remembers the last user, because both cores evaluate all the flags at once.
type evaluator struct {
	evaluate func(user map[string]any) (map[string]prove.Outcome, error)
	// alone answers for one flag, and nil when it is not possible.
	alone   func(flag string, user map[string]any) (map[string]prove.Outcome, error)
	close   func()
	last    map[string]any
	answers map[string]prove.Outcome
	err     error
}

// Evaluate implements prove.Evaluator.
func (e *evaluator) Evaluate(flag string, user map[string]any) prove.Outcome {
	if e.last == nil || reflect.ValueOf(e.last).Pointer() != reflect.ValueOf(user).Pointer() {
		e.last = user
		e.answers, e.err = e.evaluate(user)
	}
	if e.err != nil {
		return prove.Outcome{Reason: "ERROR " + e.err.Error()}
	}
	return found(e.answers, flag)
}

func found(answers map[string]prove.Outcome, flag string) prove.Outcome {
	if out, ok := answers[flag]; ok {
		return out
	}
	return prove.Outcome{Reason: "NOT_FOUND"}
}

// Alone implements prove.Loner.
func (e *evaluator) Alone() bool { return e.alone != nil }

// EvaluateAlone implements prove.Loner.
func (e *evaluator) EvaluateAlone(flag string, user map[string]any) prove.Outcome {
	answers, err := e.alone(flag, user)
	if err != nil {
		return prove.Outcome{Reason: "ERROR " + err.Error()}
	}
	return found(answers, flag)
}

// Close implements prove.Evaluator.
func (e *evaluator) Close() {
	if e.close != nil {
		e.close()
	}
}

// outcome writes an answer. Without the user, the engine of this service cannot say if the default state is a
// "control" variant, nor if it was served because nobody is targeted: those details are compared through HTTP.
func outcome(enabled bool, value any, variant, reason string) prove.Outcome {
	if variant == "control" {
		variant = ""
	}
	if reason == "STATIC" {
		reason = "DEFAULT"
	}
	if w, ok := strings.CutPrefix(reason, "SPLIT; weight="); ok {
		if f, err := strconv.ParseFloat(w, 64); err == nil {
			reason = fmt.Sprintf("SPLIT %g", f)
		}
	}
	return prove.Outcome{Value: map[string]any{"enabled": enabled, "value": value}, Variation: variant, Reason: reason}
}

// Normalize implements prove.Reference.
func (Reference) Normalize(file *flagfile.File, flag string, a engine.Answer) prove.Outcome {
	def := file.Flags[flag]
	v, ok := a.Value.(map[string]any)
	switch {
	case a.Reason == engine.ReasonNotFound:
		return prove.Outcome{Reason: "NOT_FOUND"}
	case a.Reason == engine.ReasonError || !ok || def == nil:
		return prove.Outcome{Reason: "ERROR " + a.Error}
	}
	enabled, _ := v["enabled"].(bool)
	if a.Reason == engine.ReasonOff { // disabled in the file: nothing else is left in the document
		return outcome(enabled, v["value"], "", "DEFAULT")
	}
	value, variant, reason := v["value"], "", "DEFAULT"
	rule := def.DefaultRule
	if a.Reason == engine.ReasonRule {
		rule = &def.Targeting[a.Rule]
		reason = "TARGETING_MATCH; segment=" + rule.Name
	}
	if rule.Kind == "identity" {
		reason = "TARGETING_MATCH; segment=identity_overrides"
	}
	if rule.Split != nil {
		for _, b := range rule.Split.Buckets[:len(rule.Split.Buckets)-1] {
			if b.Variation == a.Variation {
				variant, _ = b.Extra["key"].(string)
				reason = fmt.Sprintf("SPLIT; weight=%g", b.Weight)
			}
		}
	}
	return outcome(enabled, value, variant, reason)
}

//go:embed core.py
var script string

func newPythonEvaluator(interpreter string, raw []byte) (prove.Evaluator, error) {
	// #nosec G204 -- the interpreter is given by the operator
	//nolint:noctx // it lives as long as the evaluator, Close stops it
	cmd := exec.Command(interpreter, "-I", "-W", "ignore", "-c", script)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	out := bufio.NewReaderSize(pipe, 1<<16)
	stop := func() {
		_ = in.Close()
		_, _ = io.Copy(io.Discard, out)
		_ = cmd.Wait()
	}
	ask := func(v any) (map[string][]any, error) {
		line, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if _, err := in.Write(append(line, '\n')); err != nil {
			return nil, err
		}
		answer, err := out.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("the Python core stopped: %w", err)
		}
		var a struct {
			Error string           `json:"error"`
			Flags map[string][]any `json:"flags"`
		}
		if err := json.Unmarshal(answer, &a); err != nil {
			return nil, err
		}
		if a.Error != "" {
			return nil, errors.New(a.Error)
		}
		return a.Flags, nil
	}
	if _, err := ask(json.RawMessage(raw)); err != nil {
		stop()
		return nil, err
	}
	return &evaluator{close: stop, evaluate: func(user map[string]any) (map[string]prove.Outcome, error) {
		if user["engine"] != nil {
			user = maps.Clone(user)
			delete(user, "engine")
		}
		flags, err := ask(user)
		if err != nil {
			return nil, err
		}
		answers := make(map[string]prove.Outcome, len(flags))
		for name, f := range flags {
			enabled, _ := f[0].(bool)
			variant, _ := f[2].(string)
			reason, _ := f[3].(string)
			answers[name] = outcome(enabled, f[1], variant, reason)
		}
		return answers, nil
	}}, nil
}
