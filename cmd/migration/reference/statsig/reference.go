// Package statsig runs the official Statsig Go SDK, to compare its answers with ours.
//
//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package statsig

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/statsig-io/go-sdk"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// Reference implements prove.Reference.
type Reference struct{}

var (
	_ prove.Reference = Reference{}
	_ prove.Sender    = Reference{}
	_ prove.Skipper   = (*evaluator)(nil)
)

// Sends implements prove.Sender: only "custom" and "privateAttributes" have values of every type.
func (Reference) Sends(place []string, value any) bool {
	_, isText := value.(string)
	switch place[0] {
	case "custom", "privateAttributes":
		return len(place) > 1
	case "customIDs", "statsigEnvironment":
		return isText && len(place) == 2
	case "userID", "email", "ip", "userAgent", "country", "locale", "appVersion":
		return isText && len(place) == 1
	}
	return false
}

// Vendor implements prove.Reference.
func (Reference) Vendor() string { return "statsig" }

// Version implements prove.Reference.
func (Reference) Version() string { return "github.com/statsig-io/go-sdk v1.40.1" }

// adapter gives the document and the id lists to the SDK, which does not use the network.
type adapter struct{ data map[string]string }

func (a *adapter) Get(key string) string                      { return a.data[key] }
func (*adapter) Set(string, string)                           {}
func (*adapter) Initialize()                                  {}
func (*adapter) Shutdown()                                    {}
func (*adapter) ShouldBeUsedForQueryingUpdates(_ string) bool { return false }

type evaluator struct {
	client *sdk.Client
	quick  *quickClient    // nil for most of the documents, see clientFor
	doc    *loadedDocument // nil when the client reads its document from somewhere else
}

//nolint:gochecknoglobals
var quiet = sync.OnceFunc(func() {
	// Without a global logger, the SDK crashes instead of recovering from its own errors.
	sdk.InitializeGlobalOutputLogger(sdk.OutputLoggerOptions{LogCallback: func(string, error) {}}, nil)
})

// NewClient starts the SDK with a document that also has "id_list_contents".
func NewClient(raw []byte) (*sdk.Client, error) { return newClient(raw, sdk.EvaluationCallbacks{}) }

func newClient(raw []byte, callbacks sdk.EvaluationCallbacks) (*sdk.Client, error) {
	quiet()
	var d map[string]json.RawMessage
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	var lists map[string][]string
	if c, ok := d["id_list_contents"]; ok {
		if err := json.Unmarshal(c, &lists); err != nil {
			return nil, err
		}
	}
	delete(d, "id_list_contents")
	delete(d, "hashed_sdk_key_used") // the SDK refuses a document made for another key
	specs, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	a := &adapter{data: map[string]string{sdk.CONFIG_SPECS_KEY: string(specs)}}
	index := map[string]any{}
	for name, ids := range lists {
		content := ""
		if len(ids) > 0 {
			content = "+" + strings.Join(ids, "\n+") + "\n"
		}
		a.data[sdk.ID_LISTS_KEY+"::"+name] = content
		index[name] = map[string]any{
			"name": name, "size": len(content), "creationTime": 1, "url": "http://unused", "fileID": "file",
		}
	}
	data, err := json.Marshal(index)
	if err != nil {
		return nil, err
	}
	a.data[sdk.ID_LISTS_KEY] = string(data)
	client, details := sdk.NewClientWithDetails("secret-reference", &sdk.Options{
		LocalMode: true, DataAdapter: a, ConfigSyncInterval: time.Second, IDListSyncInterval: time.Second,
		StatsigLoggerOptions: sdk.StatsigLoggerOptions{DisableAllLogging: true, DisableApiDiagnostics: true},
		EvaluationCallbacks:  callbacks,
		// Loading the tables is slow, do it only when they are used.
		IPCountryOptions: sdk.IPCountryOptions{Disabled: !uses(specs, "ip_based")},
		UAParserOptions:  sdk.UAParserOptions{Disabled: !uses(specs, "ua_based")},
	})
	a.data = nil // the SDK keeps the adapter after its shutdown
	if !details.Success {
		client.Shutdown()
		return nil, errors.New("the Statsig SDK refuses the document")
	}
	return client, nil
}

func uses(specs []byte, condition string) bool {
	return strings.Contains(strings.ToLower(string(specs)), condition)
}

// New implements prove.Reference.
func (Reference) New(raw []byte) (prove.Evaluator, error) {
	c, err := NewClient(raw)
	if err != nil {
		return nil, err
	}
	quick, err := newQuick(raw)
	if err != nil {
		quick = nil // the answers are the same, only slower
	}
	return &evaluator{client: c, quick: quick, doc: parseDocument(raw)}, nil
}

// NewEvaluator reads the answers of a client of the SDK, whatever it is connected to.
func NewEvaluator(c *sdk.Client) prove.Evaluator { return &evaluator{client: c} }

// Size reads an environment variable that makes the tests bigger.
func Size(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}

// Close implements prove.Evaluator.
func (e *evaluator) Close() {
	e.client.Shutdown()
	if e.quick != nil {
		e.quick.Shutdown()
	}
}

// ParseUser reads the JSON format of a user. A field with a wrong type is left out: applications in Go cannot have one.
func ParseUser(m map[string]any) sdk.User {
	texts := func(key string) map[string]string {
		all, ok := m[key].(map[string]any)
		if !ok {
			return nil
		}
		out := map[string]string{}
		for k, v := range all {
			if s, ok := v.(string); ok {
				out[k] = s
			}
		}
		return out
	}
	str := func(key string) string { s, _ := m[key].(string); return s }
	u := sdk.User{
		UserID: str("userID"), Email: str("email"), IpAddress: str("ip"), UserAgent: str("userAgent"),
		Country: str("country"), Locale: str("locale"), AppVersion: str("appVersion"),
		StatsigEnvironment: texts("statsigEnvironment"), CustomIDs: texts("customIDs"),
	}
	u.Custom, _ = m["custom"].(map[string]any)
	u.PrivateAttributes, _ = m["privateAttributes"].(map[string]any)
	return u
}

// Evaluate implements prove.Evaluator. The variation is the name of the group, the reason has the rule.
func (e *evaluator) Evaluate(flag string, ctx map[string]any) prove.Outcome {
	user, client := ParseUser(ctx), e.clientFor(flag, ctx)
	kind, name, _ := strings.Cut(flag, ":")
	switch kind {
	case "gate":
		g := client.GetGateWithExposureLoggingDisabled(user, name)
		return prove.Outcome{Value: g.Value, Variation: g.GroupName, Reason: reason(g.RuleID, g.IDType, "")}
	case "layer":
		l := client.GetLayerWithExposureLoggingDisabled(user, name)
		return prove.Outcome{
			Value: object(l.Value), Variation: l.GroupName, Reason: reason(l.RuleID, l.IDType, l.AllocatedExperimentName),
		}
	}
	c := client.GetExperimentWithExposureLoggingDisabled(user, name)
	return prove.Outcome{Value: object(c.Value), Variation: c.GroupName, Reason: reason(c.RuleID, c.IDType, "")}
}

// object makes no difference between a missing value and an empty one: the SDK has no way to tell.
func object(v map[string]any) any {
	if v == nil {
		return map[string]any{}
	}
	return v
}

// reason has everything else that an application can read. The name of the experiment is left out when the SDK has no
// rule: it only sets it, for the exposure events, when the experiment has an unsupported condition.
func reason(rule, idType, experiment string) string {
	parts := []string{"rule=" + rule, "id=" + idType}
	if experiment != "" && rule+idType != "" {
		parts = append(parts, "experiment="+experiment)
	}
	return strings.Join(parts, " ")
}

// Normalize implements prove.Reference.
func (Reference) Normalize(file *flagfile.File, flag string, a engine.Answer) prove.Outcome {
	gate := strings.HasPrefix(flag, "gate:")
	out := prove.Outcome{Value: a.Value}
	if gate {
		out.Value = a.Value == true
	} else if a.Value == nil {
		out.Value = map[string]any{}
	}
	experiment := ""
	key := flag
	if a.Delegate != nil && strings.HasPrefix(flag, "layer:") {
		experiment = strings.TrimPrefix(a.DelegateFlag, "config:")
	}
	for a.Delegate != nil {
		key, a = a.DelegateFlag, *a.Delegate
	}
	def := file.Flags[key]
	if a.Reason == engine.ReasonError || def == nil {
		out.Reason = reason("", "", "")
		return out
	}
	str := func(m map[string]any, name string) string { s, _ := m[name].(string); return s }
	rule, idType := "default", str(def.Extra, "idType")
	autotune := strings.HasPrefix(key, "autotune:")
	switch {
	case a.Reason == engine.ReasonOff && autotune:
		rule = "prestart"
	case a.Reason == engine.ReasonOff:
		rule = "disabled"
	case def.Disable: // offVariation is true
		rule = "disabled"
	case a.Reason == engine.ReasonRule && autotune:
		rule = a.RuleKind
	case a.Reason == engine.ReasonRule:
		extra := def.Targeting[a.Rule].Extra
		rule, out.Variation = str(extra, "id"), str(extra, "groupName")
	case autotune:
		buckets := def.DefaultRule.Split.Buckets
		i := slices.IndexFunc(buckets, func(b flagfile.Bucket) bool { return b.Variation == a.Variation })
		rule, out.Variation = str(buckets[i].Extra, "id"), str(buckets[i].Extra, "groupName")
		if a.InExperiment {
			rule += ":explore"
		}
	}
	if autotune && def.DefaultRule != nil {
		idType = def.DefaultRule.Split.Attribute
	}
	out.Reason = reason(rule, idType, experiment)
	return out
}
