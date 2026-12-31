// Package flipt runs the evaluation engine of Flipt, embedded in its official Go client as WebAssembly, to compare its
// answers with ours.
//
//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package flipt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	client "go.flipt.io/flipt-client"
)

// Reference implements prove.Reference.
type Reference struct{}

var (
	_ prove.Reference = Reference{}
	_ prove.Peer      = Reference{}
	_ prove.Sender    = Reference{}
)

// Peer implements prove.Peer. The server of Flipt and the engine inside its SDKs do not always agree. By default our
// engine answers like the server, and here it is compared with the engine of the SDKs.
func (Reference) Peer(user map[string]any) map[string]any {
	out := map[string]any{}
	maps.Copy(out, user)
	out["engine"] = "client"
	return out
}

// Sends implements prove.Sender: Flipt only knows texts.
func (Reference) Sends(place []string, value any) bool {
	_, isText := value.(string)
	return isText && (len(place) == 1 && place[0] == "entityId" || len(place) == 2 && place[0] == "context")
}

// Vendor implements prove.Reference.
func (Reference) Vendor() string { return "flipt" }

// Version implements prove.Reference.
func (Reference) Version() string { return "go.flipt.io/flipt-client " + client.Version }

// document answers the only request of the client without any network.
type document []byte

// RoundTrip implements http.RoundTripper.
func (d document) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(d)), ContentLength: int64(len(d)), Request: req,
	}, nil
}

// New implements prove.Reference.
func (Reference) New(raw []byte) (prove.Evaluator, error) {
	var doc struct {
		Namespace struct {
			Key string `json:"key"`
		} `json:"namespace"`
		Flags []struct {
			Key string `json:"key"`
		} `json:"flags"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	c, err := client.NewClient(context.Background(), client.WithNamespace(doc.Namespace.Key),
		client.WithHTTPClient(&http.Client{Transport: document(raw)}), client.WithUpdateInterval(1000*time.Hour))
	if err != nil {
		return nil, err
	}
	e := &evaluator{client: c}
	for _, f := range doc.Flags {
		if !slices.Contains(e.keys, f.Key) {
			e.keys = append(e.keys, f.Key)
		}
	}
	return e, nil
}

const (
	reasonNotFound = "NOT_FOUND"
	reasonError    = "ERROR"
)

// evaluator answers every flag of a user at once: a call to the engine costs more than the evaluation.
type evaluator struct {
	client *client.Client
	keys   []string
	user   map[string]any // kept, so that no other user gets the same address
	cache  map[string]prove.Outcome
}

// Evaluate implements prove.Evaluator.
func (e *evaluator) Evaluate(flag string, user map[string]any) prove.Outcome {
	if e.cache == nil || reflect.ValueOf(user).Pointer() != reflect.ValueOf(e.user).Pointer() {
		e.user, e.cache = user, e.evaluate(user, e.keys)
	}
	if out, ok := e.cache[flag]; ok {
		return out
	}
	return prove.Outcome{Reason: reasonNotFound}
}

// Alone implements prove.Loner.
func (*evaluator) Alone() bool { return true }

// EvaluateAlone implements prove.Loner.
func (e *evaluator) EvaluateAlone(flag string, user map[string]any) prove.Outcome {
	if !slices.Contains(e.keys, flag) {
		return prove.Outcome{Reason: reasonNotFound}
	}
	return e.evaluate(user, []string{flag})[flag]
}

func (e *evaluator) evaluate(user map[string]any, keys []string) map[string]prove.Outcome {
	out := make(map[string]prove.Outcome, len(keys))
	id, _ := user["entityId"].(string)
	attributes := attributesOf(user["context"])
	requests := make([]*client.EvaluationRequest, len(keys))
	for i, key := range keys {
		requests[i] = &client.EvaluationRequest{FlagKey: key, EntityID: id, Context: attributes}
		out[key] = prove.Outcome{Reason: reasonError}
	}
	answers, err := e.client.EvaluateBatch(context.Background(), requests)
	if err != nil {
		return out
	}
	for _, r := range answers.Responses {
		if b := r.BooleanEvaluationResponse; b != nil {
			out[b.FlagKey] = prove.Outcome{Value: b.Enabled, Reason: b.Reason}
		} else if v := r.VariantEvaluationResponse; v != nil {
			out[v.FlagKey] = variant(v.Match, v.VariantKey, v.VariantAttachment, v.Reason)
		}
	}
	return out
}

// attributesOf also reads the users that come from JSON. Flipt only knows texts: an answer for a user with another type
// must not look like the one of a user without this attribute.
func attributesOf(v any) map[string]string {
	if texts, ok := v.(map[string]string); ok {
		return texts
	}
	values, _ := v.(map[string]any)
	out := make(map[string]string, len(values))
	for k, v := range values {
		if s, ok := v.(string); ok {
			out[k] = s
		} else {
			out[k] = fmt.Sprint(v)
		}
	}
	return out
}

func variant(match bool, key, attachment, reason string) prove.Outcome {
	return prove.Outcome{
		Value: map[string]any{"match": match, "variant": key, "attachment": attachment}, Variation: key, Reason: reason,
	}
}

// Normalize implements prove.Reference. The keys of the matched segments are not in the answers of the engine: they are
// compared by the tests of vendors/flipt.
func (Reference) Normalize(file *flagfile.File, flag string, a engine.Answer) prove.Outcome {
	f := file.Flags[flag]
	switch {
	case f == nil || a.Reason == engine.ReasonNotFound:
		return prove.Outcome{Reason: reasonNotFound}
	case a.Reason == engine.ReasonError:
		return prove.Outcome{Reason: reasonError}
	}
	matched := a.Reason == engine.ReasonRule
	if f.Extra["type"] == "BOOLEAN_FLAG_TYPE" {
		enabled, _ := a.Value.(bool)
		reason := "DEFAULT_EVALUATION_REASON"
		switch {
		case matched:
			reason = "MATCH_EVALUATION_REASON"
		case !enabled && (len(f.Targeting) == 0 || a.Reason == engine.ReasonOff): // the value says if the flag is enabled
			reason = "FLAG_DISABLED_EVALUATION_REASON"
		}
		return prove.Outcome{Value: enabled, Reason: reason}
	}
	key, _ := a.Value.(string)
	attachments, _ := f.Extra["attachments"].(map[string]any)
	attachment, _ := attachments[a.Variation].(string)
	reason := "UNKNOWN_EVALUATION_REASON"
	switch {
	case matched:
		reason = "MATCH_EVALUATION_REASON"
	case a.Reason == engine.ReasonOff:
		reason = "FLAG_DISABLED_EVALUATION_REASON"
	case a.Variation != "":
		reason = "DEFAULT_EVALUATION_REASON"
	}
	return variant(matched, key, attachment, reason)
}

// Close implements prove.Evaluator.
func (e *evaluator) Close() { _ = e.client.Close(context.Background()) }
