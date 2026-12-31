// Package configcat runs the official ConfigCat Go SDK, to compare its answers with ours.
//
//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package configcat

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"reflect"

	sdk "github.com/configcat/go-sdk/v9"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// Reference implements prove.Reference.
type Reference struct{}

var _ prove.Reference = Reference{}

// Vendor implements prove.Reference.
func (Reference) Vendor() string { return "configcat" }

// Version implements prove.Reference.
func (Reference) Version() string { return "github.com/configcat/go-sdk/v9" }

// document is an HTTP transport that always answers the same config JSON: the SDK has no other way to load one.
type document []byte

// RoundTrip implements http.RoundTripper.
func (d document) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{},
		Body: io.NopCloser(bytes.NewReader(d)), ContentLength: int64(len(d)), Request: r,
	}, nil
}

type evaluator struct {
	client *sdk.Client
	// The flags are evaluated one after the other for the same user.
	user     map[string]any
	snapshot *sdk.Snapshot
}

// New implements prove.Reference.
func (Reference) New(raw []byte) (prove.Evaluator, error) {
	client := sdk.NewCustomClient(sdk.Config{
		SDKKey: "configcat-proxy/reference", BaseURL: "http://localhost", Transport: document(raw),
		PollingMode: sdk.Manual, LogLevel: sdk.LogLevelNone,
	})
	if err := client.Refresh(context.Background()); err != nil {
		client.Close()
		return nil, err
	}
	return &evaluator{client: client}, nil
}

// Close implements prove.Evaluator.
func (e *evaluator) Close() { e.client.Close() }

// Evaluate implements prove.Evaluator.
func (e *evaluator) Evaluate(flag string, user map[string]any) prove.Outcome {
	if e.snapshot == nil || reflect.ValueOf(user).Pointer() != reflect.ValueOf(e.user).Pointer() {
		e.user, e.snapshot = user, e.client.Snapshot(sdkUser(user))
	}
	d := e.snapshot.GetValueDetails(flag)
	if d.Data.Error != nil {
		return prove.Outcome{Reason: "ERROR"}
	}
	out := prove.Outcome{Variation: d.Data.VariationID, Reason: "DEFAULT"}
	if d.Data.MatchedTargetingRule != nil {
		out.Reason = "RULE"
	}
	if d.Data.MatchedPercentageOption != nil {
		out.Reason += " PERCENTAGE"
	}
	switch v := d.Value.(type) {
	case int:
		out.Value = float64(v)
		out.Reason += " int"
	default:
		out.Value = v
	}
	return out
}

// sdkUser builds what an application gives to the SDK.
func sdkUser(user map[string]any) sdk.User {
	if user == nil {
		return nil
	}
	custom := make(map[string]any, len(user))
	for k, v := range user {
		custom[k] = v
		if list, ok := v.([]any); ok {
			custom[k] = texts(list)
		}
	}
	u := &sdk.UserData{Custom: custom}
	for name, field := range map[string]*string{
		"Identifier": &u.Identifier, "Email": &u.Email, "Country": &u.Country,
	} {
		if v := user[name]; v != nil {
			s, ok := v.(string)
			if !ok {
				return custom // the only form of user that accepts another type
			}
			*field = s
		}
	}
	return u
}

// texts gives a list the only type that the SDK reads. A list with something else is kept.
func texts(list []any) any {
	out := make([]string, len(list))
	for i, v := range list {
		s, ok := v.(string)
		if !ok {
			return list
		}
		out[i] = s
	}
	return out
}

// Normalize implements prove.Reference.
func (Reference) Normalize(file *flagfile.File, flag string, a engine.Answer) prove.Outcome {
	def := file.Flags[flag]
	if def == nil || a.Variation == "" {
		return prove.Outcome{Reason: "ERROR"}
	}
	ids, _ := def.Extra["variationIds"].(map[string]any)
	id, _ := ids[a.Variation].(string)
	out := prove.Outcome{Value: a.Value, Variation: id, Reason: "DEFAULT"}
	if a.Reason == engine.ReasonRule {
		rule := def.Targeting[a.Rule]
		if rule.Kind != "percentageOptions" {
			out.Reason = "RULE"
		}
		if rule.Split != nil {
			out.Reason += " PERCENTAGE"
		}
	}
	if _, ok := flagfile.Rounded(a.Value).(float64); ok {
		types, _ := def.Extra["valueTypes"].(map[string]any)
		kind, ok := types[a.Variation]
		if !ok {
			kind = def.Extra["type"]
		}
		if kind == "int" {
			out.Reason += " int"
		}
	}
	return out
}
