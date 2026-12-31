// Package unleash compares with the official Go SDK of Unleash.
//
//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package unleash

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/Unleash/unleash-go-sdk/v5"
	"github.com/Unleash/unleash-go-sdk/v5/api"
	sdkcontext "github.com/Unleash/unleash-go-sdk/v5/context"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// Reference is the official Go SDK.
type Reference struct{}

var (
	_ prove.Reference = Reference{}
	_ prove.Sender    = Reference{}
	_ prove.Skipper   = (*evaluator)(nil)
)

// Sends implements prove.Sender: Unleash only knows texts.
func (Reference) Sends(place []string, value any) bool {
	if _, ok := value.(string); !ok {
		return false
	}
	if len(place) == 1 {
		return slices.Contains(
			[]string{"userId", "sessionId", "remoteAddress", "environment", "appName", "currentTime"}, place[0])
	}
	return len(place) == 2 && place[0] == "properties"
}

// Vendor implements prove.Reference.
func (Reference) Vendor() string { return "unleash" }

// Version implements prove.Reference.
func (Reference) Version() string { return "unleash-go-sdk 5.1.0" }

type evaluator struct {
	client *sdk.Client
	doc    *document
}

// New starts the SDK on a document instead of a server.
func (Reference) New(raw []byte) (prove.Evaluator, error) {
	doc, err := readDocument(raw)
	if err != nil {
		return nil, err
	}
	if raw, err = complete(raw, doc); err != nil {
		return nil, err
	}
	l := &listener{ready: make(chan struct{}), failed: make(chan error, 1)}
	client, err := sdk.NewClient(
		sdk.WithUrl("http://unleash.invalid/api/"), sdk.WithAppName("prove"), sdk.WithEnvironment(""),
		sdk.WithHttpClient(&http.Client{Transport: document200(raw)}), sdk.WithDisableMetrics(true),
		sdk.WithRefreshInterval(24*time.Hour), sdk.WithStorage(&memory{}), sdk.WithListener(l),
	)
	if err != nil {
		return nil, err
	}
	select {
	case <-l.ready:
	case err := <-l.failed:
		_ = client.Close()
		return nil, err
	case <-time.After(time.Minute):
		_ = client.Close()
		return nil, errors.New("the Unleash SDK did not read the document")
	}
	return &evaluator{client: client, doc: doc}, nil
}

// Close implements prove.Evaluator.
func (ev *evaluator) Close() { _ = ev.client.Close() }

// document200 answers every request with the same document.
type document200 []byte

func (d document200) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{}, Request: r, Body: io.NopCloser(bytes.NewReader(d)),
	}, nil
}

// memory stores the flags without writing them on the disk.
type memory struct{ data map[string]any }

func (m *memory) Init(string, string)                  {}
func (m *memory) Load() error                          { return nil }
func (m *memory) Persist() error                       { return nil }
func (m *memory) Reset(d map[string]any, _ bool) error { m.data = d; return nil }
func (m *memory) List() []any                          { return slices.Collect(maps.Values(m.data)) }
func (m *memory) Get(key string) (any, bool)           { v, ok := m.data[key]; return v, ok }

type listener struct {
	ready  chan struct{}
	failed chan error
}

func (l *listener) OnReady()        { close(l.ready) }
func (l *listener) OnUpdate()       {}
func (l *listener) OnWarning(error) {}
func (l *listener) OnError(err error) {
	select {
	case l.failed <- err:
	default:
	}
}

// complete adds flags to the document: the probes of Skip, and the missing parents. The SDK prints a line for each
// evaluation of a flag that depends on a missing one. A parent with a parent has the same effect, silently: the
// dependency is never satisfied.
func complete(raw []byte, doc *document) ([]byte, error) {
	more, err := doc.probes()
	if err != nil {
		return nil, err
	}
	missing := map[string]bool{}
	for _, f := range doc.flags {
		for _, d := range f.Dependencies {
			if doc.flags[d.Feature] == nil && !missing[d.Feature] {
				missing[d.Feature] = true
				data, err := json.Marshal(flag{Name: d.Feature, Dependencies: []dependency{{Feature: d.Feature}}})
				if err != nil {
					return nil, err
				}
				more = append(more, data)
			}
		}
	}
	var tree map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	var features []json.RawMessage
	if err := json.Unmarshal(tree["features"], &features); err != nil {
		return nil, err
	}
	if tree["features"], err = json.Marshal(append(features, more...)); err != nil {
		return nil, err
	}
	return json.Marshal(tree)
}

// disabledVariant protects a variable shared by all the clients of the SDK, that the SDK modifies when the variants of
// a flag have no weight. Without it, two applications in the same process read it while it changes.
var disabledVariant sync.RWMutex //nolint:gochecknoglobals

// Evaluate implements prove.Evaluator.
func (ev *evaluator) Evaluate(flag string, user map[string]any) (out prove.Outcome) {
	if ev.doc.reachesWeightless(flag) {
		disabledVariant.Lock()
		defer disabledVariant.Unlock()
	} else {
		disabledVariant.RLock()
		defer disabledVariant.RUnlock()
	}
	defer func() {
		if r := recover(); r != nil {
			out = prove.Outcome{Reason: fmt.Sprintf("the SDK panics: %v", r)}
		}
	}()
	ctx := toContext(user)
	on := ev.client.IsEnabled(flag, sdk.WithContext(ctx))
	v := ev.client.GetVariant(flag, sdk.WithVariantContext(ctx))
	if v == api.DISABLED_VARIANT { // see disabledVariant: its content cannot be trusted
		return outcome(on, "", false, on, nil)
	}
	var payload map[string]any
	if v.Payload != (api.Payload{}) {
		payload = map[string]any{"type": v.Payload.Type, "value": v.Payload.Value}
	}
	return outcome(on, v.Name, v.Enabled, v.FeatureEnabled, payload)
}

// outcome writes what isEnabled and getVariant answer.
func outcome(on bool, name string, enabled, featureEnabled bool, payload map[string]any) prove.Outcome {
	if name == "" && !enabled {
		name = "disabled"
	}
	variant := map[string]any{"name": name, "enabled": enabled, "feature_enabled": featureEnabled}
	if payload != nil {
		variant["payload"] = payload
	}
	variation := "disabled"
	if on {
		variation = "enabled"
	}
	if enabled {
		variation += ", variant " + name
	}
	return prove.Outcome{Value: map[string]any{"enabled": on, "variant": variant}, Variation: variation}
}

// Normalize implements prove.Reference.
func (Reference) Normalize(_ *flagfile.File, _ string, a engine.Answer) prove.Outcome {
	value, _ := a.Value.(map[string]any)
	on, _ := value["enabled"].(bool)
	variant, _ := value["variant"].(map[string]any)
	if !on || variant == nil {
		return outcome(on, "", false, on, nil)
	}
	name, _ := variant["name"].(string)
	payload, _ := variant["payload"].(map[string]any)
	return outcome(true, name, true, true, payload)
}

func toContext(user map[string]any) sdkcontext.Context {
	ctx := sdkcontext.Context{Properties: map[string]string{}}
	set := func(k string, v any) {
		s, ok := toText(v)
		if !ok {
			return
		}
		switch k {
		case "userId":
			ctx.UserId = s
		case "sessionId":
			ctx.SessionId = s
		case "remoteAddress":
			ctx.RemoteAddress = s
		case "environment":
			ctx.Environment = s
		case "appName":
			ctx.AppName = s
		case "currentTime":
			ctx.CurrentTime = s
		default:
			ctx.Properties[k] = s
		}
	}
	if props, ok := user["properties"].(map[string]any); ok {
		for k, v := range props {
			set(k, v)
		}
	}
	for k, v := range user {
		set(k, v)
	}
	return ctx
}

func toText(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case bool:
		return strconv.FormatBool(t), true
	case float64:
		s := strconv.FormatFloat(t, 'f', -1, 64)
		if len(strings.TrimPrefix(s, "-")) > 21 && !strings.Contains(s, ".") {
			s = strconv.FormatFloat(t, 'g', -1, 64)
		}
		return s, true
	case int:
		return strconv.Itoa(t), true
	}
	return "", false
}
