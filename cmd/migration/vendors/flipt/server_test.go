package flipt_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flipt"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flipt"
)

// official is a real server. MIGRATION_FLIPT_SERVER gives its program and MIGRATION_FLIPT_VERSION its version, since a
// program built by hand does not know it.
type official struct {
	program, version string
	first            bool // Flipt 1.38: fewer operators, and snapshots with errors
	second           bool // Flipt 2
}

func newOfficial(t *testing.T) official {
	t.Helper()
	o := official{program: os.Getenv("MIGRATION_FLIPT_SERVER"), version: os.Getenv("MIGRATION_FLIPT_VERSION")}
	if o.program == "" {
		t.Skip("MIGRATION_FLIPT_SERVER is not set")
	}
	o.first, o.second = strings.HasPrefix(o.version, "1.38"), strings.HasPrefix(o.version, "2")
	return o
}

// TestOfficialServer compares the evaluation API with a real server.
// The flags follow the whole way: a file of Flipt, its server, our import, our server.
func TestOfficialServer(t *testing.T) {
	o := newOfficial(t)
	environments, users, first := 10, 200, 0
	for name, n := range map[string]*int{
		"MIGRATION_ENVIRONMENTS": &environments, "MIGRATION_USERS": &users, "MIGRATION_FIRST": &first,
	} {
		if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
			*n = v
		}
	}
	answers, kinds := 0, map[string]int{}
	for i := first; i < first+environments; i++ {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			seed := rand.New(rand.NewPCG(uint64(i), 5))
			raw := reference.Reference{}.RandomEnvironment(seed, 8)
			features, rollouts, known := o.features(t, raw)
			official := o.start(t, features)
			envs, err := flipt.Vendor{}.Fetch(context.Background(), vendors.FetchOptions{URL: official, Version: o.version})
			require.NoError(t, err)
			require.Len(t, envs, 1)
			// The snapshot of Flipt 1.38 loses the type of some constraints, and the constraints of the first segment of a
			// rollout.
			var fetched object
			require.NoError(t, json.Unmarshal(envs[0].Raw, &fetched))
			for _, f := range objects(fetched["flags"]) {
				if !o.first {
					break
				}
				for _, r := range objects(f["rules"]) {
					for _, s := range objects(r["segments"]) {
						key, _ := s["key"].(string)
						s["constraints"] = known[key]["constraints"]
					}
				}
				if key, _ := f["key"].(string); f["type"] == "BOOLEAN_FLAG_TYPE" {
					f["rollouts"] = rollouts[key]
				}
			}
			if raw = envs[0].Raw; o.first {
				raw, err = json.Marshal(fetched)
				require.NoError(t, err)
			}
			ours, _ := service(t, raw)
			next, err := reference.Reference{}.Contexts(raw)
			require.NoError(t, err)
			var doc struct {
				Flags []struct {
					Key  string `json:"key"`
					Type string `json:"type"`
				} `json:"flags"`
			}
			require.NoError(t, json.Unmarshal(raw, &doc))
			require.Len(t, doc.Flags, 8)
			for u := range users {
				user := next(rand.New(rand.NewPCG(uint64(i), uint64(u))))
				var batch []any
				for _, f := range doc.Flags {
					body := map[string]any{
						"namespaceKey": "default", "flagKey": f.Key, "entityId": user["entityId"], "context": user["context"],
						"requestId": "r",
					}
					path := "/evaluate/v1/variant"
					if f.Type == "BOOLEAN_FLAG_TYPE" {
						path = "/evaluate/v1/boolean"
					}
					want, got := o.post(t, official+path, body, ""), o.post(t, ours+path, body, serverKey)
					if want != got {
						t.Fatalf("environment %d, flag %s: want %s got %s\nuser %v\n%s", i, f.Key, want, got, user, features)
					}
					answers++
					kinds[kind(want)]++
					if strings.HasPrefix(want, "200") {
						batch = append(batch, body)
					}
				}
				body := map[string]any{"requestId": "b", "requests": batch}
				require.Equal(t, o.post(t, official+"/evaluate/v1/batch", body, ""), o.post(t, ours+"/evaluate/v1/batch", body,
					serverKey))
			}
		})
	}
	t.Logf("%d environments, %d identical answers: %v", environments, answers, kinds)
}

// TestOfficialServerPairs compares each operator, with each value, for each attribute.
func TestOfficialServerPairs(t *testing.T) {
	o := newOfficial(t)
	numbers := []string{
		"0", "1", "-3", "007", "+5", "1.5", "18.0", "1e1", "", "abc", " 5", "2147483648", "-0", "1_0", "0x1", "0x1p4", "NaN",
		"Infinity", "-inf", "1e400", ".5", "5.", "9007199254740993", "9007199254740992", "٣",
	}
	dates := []string{
		"2024-01-01T00:00:00Z", "2024-01-01T02:00:00+02:00", "2024-01-01", "", "2023-02-29T00:00:00Z",
		"2024-01-01T00:00:00.5Z",
		"2024-01-01T00:00:00,5Z", "yesterday", "2016-12-31T23:59:60Z", "2024-01-01 00:00:00Z", "2024-01-01T00:00:00",
		"2024-01-01t00:00:00z", "2024-1-1", "2024-01-01T0:00:00Z", "2024-01-01T24:00:00Z", "2024-01-01T00:00:00+24:00",
		"2024-02-30",
	}
	words := []string{"fr", "", " ", "fr ", " fr", "FR", "é", "true", "f", "r", "\u00a0", "TRUE", "True", "T", "1", "0",
		"tRUE", "yes"}
	texts := []string{`["fr","us"]`, `[]`, `[""]`, `["fr",1]`, `fr`, `null`, ``, ` [ "fr" ] `, `["\u0066r"]`, `[null]`,
		`["fr"]x`}
	lists := []string{`[1,5]`, `[]`, `["1"]`, `[1.0]`, `[1.5,-3]`, `null`, `1`, ``, `[1e1]`, `[null]`, `[1]x`, `[1e400]`}
	type pair struct {
		kind, operator string
		values         []string
	}
	pairs := []pair{{"BOOLEAN", "true", []string{""}}, {"BOOLEAN", "false", []string{""}}}
	for _, kind := range []string{"BOOLEAN", "NUMBER", "DATETIME"} {
		pairs = append(pairs, pair{kind, "present", []string{""}}, pair{kind, "notpresent", []string{""}})
	}
	for _, o := range []string{"eq", "neq", "lte", "gt", "gte"} {
		pairs = append(pairs, pair{"NUMBER", o, numbers}, pair{"DATETIME", o, dates})
	}
	pairs = append(pairs, pair{"NUMBER", "isoneof", lists})
	for _, o := range []string{"eq", "neq", "empty", "notempty", "prefix", "suffix"} {
		pairs = append(pairs, pair{"STRING", o, words})
	}
	pairs = append(pairs, pair{"STRING", "isoneof", texts}, pair{"STRING", "isnotoneof", texts})
	if !o.first {
		pairs = append(pairs, pair{"NUMBER", "lt", numbers}, pair{"DATETIME", "lt", dates},
			pair{"NUMBER", "isnotoneof", lists}, pair{"STRING", "contains", words}, pair{"STRING", "notcontains", words})
	}
	flags := []any{}
	for _, p := range pairs {
		for _, v := range p.values {
			key := strconv.Itoa(len(flags))
			flags = append(flags, object{"key": key, "name": key, "enabled": false, "type": "BOOLEAN_FLAG_TYPE",
				"rollouts": []any{object{
					"type": "SEGMENT_ROLLOUT_TYPE", "segment": object{
						"value": true, "segmentOperator": "OR_SEGMENT_OPERATOR", "segments": []any{object{
							"key": "s" + key, "matchType": "ALL_SEGMENT_MATCH_TYPE", "constraints": []any{object{
								"type": p.kind + "_CONSTRAINT_COMPARISON_TYPE", "property": "x", "operator": p.operator, "value": v,
							}},
						}},
					},
				}}})
		}
	}
	raw, err := json.Marshal(object{"namespace": object{"key": "default"}, "flags": flags})
	require.NoError(t, err)
	file, _, _ := o.features(t, raw)
	official := o.start(t, file)
	envs, err := flipt.Vendor{}.Fetch(context.Background(), vendors.FetchOptions{URL: official, Version: o.version})
	require.NoError(t, err)
	if !o.first { // it loses the segments of the rollouts
		raw = envs[0].Raw
	} else {
		raw, err = json.Marshal(object{"namespace": object{"key": "default"}, "flags": flags, "serverVersion": o.version})
		require.NoError(t, err)
	}
	ours, _ := service(t, raw)
	answers, different := 0, 0
	for _, v := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(numbers, dates, words)))) {
		for i, f := range flags {
			body := object{"flagKey": strconv.Itoa(i), "entityId": "u", "context": object{"x": v}, "requestId": "r"}
			want, got := o.post(t, official+"/evaluate/v1/boolean", body, ""), o.post(t, ours+"/evaluate/v1/boolean", body,
				serverKey)
			answers++
			if want != got && different < 30 {
				different++
				s := objects(f.(object)["rollouts"])[0]["segment"].(object)["segments"]
				t.Errorf("%v for %q: want %s got %s", objects(s)[0]["constraints"], v, want, got)
			}
		}
	}
	t.Logf("%d answers", answers)
}

func kind(answer string) string {
	for _, k := range []string{"400", "MATCH_", "DEFAULT_", "DISABLED_", "UNKNOWN_"} {
		if strings.Contains(answer, k) {
			return k
		}
	}
	return "other"
}

// post gives the status and the body, without the fields that always change.
func (o official) post(t *testing.T, url string, body any, key string) string {
	t.Helper()
	data, err := json.Marshal(body)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	require.NoError(t, err)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(data, &out), "%s", data)
	o.clean(out)
	data, err = json.Marshal(out)
	require.NoError(t, err)
	if text := string(data); resp.StatusCode == http.StatusBadRequest && strings.Contains(text, `"parsing `) {
		return "400 parsing" // when several values are invalid, the server names any of them
	}
	return fmt.Sprint(resp.StatusCode, " ", string(data))
}

func (o official) clean(v any) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			o.clean(e)
		}
	case map[string]any:
		if _, boolean := v["enabled"]; boolean && o.first {
			delete(v, "segmentKeys") // unknown to Flipt 1.38
		}
		for k, e := range v {
			if k == "timestamp" || k == "requestDurationMillis" {
				delete(v, k)
			}
			if keys, ok := e.([]any); ok && k == "segmentKeys" {
				slices.SortFunc(keys, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
			}
			o.clean(e)
		}
	}
}

func (o official) start(t *testing.T, features []byte) string {
	t.Helper()
	dir := t.TempDir()
	port := 19300 + os.Getpid()%2000
	data := filepath.Join(dir, "data")
	file := filepath.Join(data, "features.yml")
	settings := map[string]any{
		"log": map[string]any{"level": "ERROR"}, "server": map[string]any{"host": "127.0.0.1", "http_port": port,
			"grpc_port": port + 1},
		"meta":    map[string]any{"check_for_updates": false, "telemetry_enabled": false, "state_directory": dir},
		"storage": map[string]any{"type": "local", "local": map[string]any{"path": data}},
	}
	if o.second {
		file = filepath.Join(data, "default", "features.yaml")
		settings["storage"] = object{"default": object{"backend": object{"type": "local", "path": data}, "branch": "main"}}
		settings["environments"] = object{"default": object{"storage": "default", "default": true}}
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
	require.NoError(t, os.WriteFile(file, features, 0o600))
	config, err := json.Marshal(settings)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yml"), config, 0o600))
	var log bytes.Buffer
	if o.second {
		for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."},
			{"-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "flags"}} {
			out, err := exec.Command("git", append([]string{"-C", data}, args...)...).CombinedOutput()
			require.NoError(t, err, "%s", out)
		}
	}
	cmd := exec.Command(o.program, "server", "--config", filepath.Join(dir, "config.yml"))
	if !o.second {
		cmd = exec.Command(o.program, "--config", filepath.Join(dir, "config.yml"))
	}
	cmd.Stdout, cmd.Stderr = &log, &log
	cmd.Env = append(os.Environ(), "HOME="+dir)
	require.NoError(t, cmd.Start())
	stopped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(stopped) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-stopped })
	url := "http://127.0.0.1:" + strconv.Itoa(port)
	for range 200 {
		if resp, err := http.Get(url + "/health"); err == nil {
			_ = resp.Body.Close()
			return url
		}
		select {
		case <-stopped:
			t.Fatalf("the server does not start: %s\n%s", log.String(), features)
		case <-time.After(50 * time.Millisecond):
		}
	}
	_ = cmd.Process.Kill()
	<-stopped
	t.Fatalf("the server does not start: %s\n%s", log.String(), features)
	return ""
}

type object = map[string]any

func objects(v any) []object {
	list, _ := v.([]any)
	out := make([]object, len(list))
	for i := range list {
		out[i], _ = list[i].(object)
	}
	return out
}

// features writes a snapshot as a file of Flipt, without what this version refuses in a file. It also gives the
// rollouts of the boolean flags and the segments as they should be in the snapshot of this file.
func (o official) features(t *testing.T, raw []byte) (
	file []byte, rollouts map[string][]any, known map[string]object,
) {
	t.Helper()
	var doc object
	require.NoError(t, json.Unmarshal(raw, &doc))
	segments, order := map[string]object{}, []any{}
	audience := func(list []object, operator any) object {
		keys := []string{}
		for _, s := range list {
			key, _ := s["key"].(string)
			if key == "" {
				key = "anonymous-" + strconv.Itoa(len(segments))
			}
			if slices.Contains(keys, key) {
				continue
			}
			keys = append(keys, key)
			if segments[key] != nil {
				continue
			}
			constraints := []any{}
			for _, c := range objects(s["constraints"]) {
				if c = o.constraint(c); c != nil {
					constraints = append(constraints, c)
				}
			}
			match, _ := s["matchType"].(string)
			segments[key] = object{
				"key": key, "name": key, "match_type": strings.Replace(match, "_SEGMENT", "", 1), "constraints": constraints,
			}
			order = append(order, segments[key])
		}
		return object{"keys": keys, "operator": operator}
	}
	flags, native := []any{}, map[string][]any{}
	for _, f := range objects(doc["flags"]) {
		key, _ := f["key"].(string)
		out := object{"key": f["key"], "name": f["key"], "enabled": f["enabled"], "type": "VARIANT_FLAG_TYPE"}
		if f["type"] == "BOOLEAN_FLAG_TYPE" {
			out["type"] = f["type"]
			rollouts := []any{}
			for _, r := range objects(f["rollouts"]) {
				if r["threshold"] != nil {
					rollouts = append(rollouts, object{"threshold": r["threshold"]})
					native[key] = append(native[key], object{"type": "THRESHOLD_ROLLOUT_TYPE", "threshold": r["threshold"]})
				} else if s, _ := r["segment"].(object); len(objects(s["segments"])) > 0 {
					segment := audience(objects(s["segments"]), s["segmentOperator"])
					segment["value"] = s["value"]
					rollouts = append(rollouts, object{"segment": segment})
					list := []any{}
					for _, k := range segment["keys"].([]string) {
						list = append(list, nativeSegment(segments[k]))
					}
					native[key] = append(native[key], object{"type": "SEGMENT_ROLLOUT_TYPE", "segment": object{
						"value": s["value"], "segmentOperator": s["segmentOperator"], "segments": list,
					}})
				}
			}
			out["rollouts"] = rollouts
			flags = append(flags, out)
			continue
		}
		variants, known, rules := []any{}, map[string]bool{}, []any{}
		for _, r := range objects(f["rules"]) {
			distributions := []any{}
			for _, d := range objects(r["distributions"]) {
				key, _ := d["variantKey"].(string)
				if !known[key] {
					known[key] = true
					v := object{"key": key, "name": key}
					if text, _ := d["variantAttachment"].(string); text != "" {
						var attachment any
						require.NoError(t, json.Unmarshal([]byte(text), &attachment))
						if _, plain := attachment.(string); !plain {
							v["attachment"] = attachment
						}
					}
					variants = append(variants, v)
				}
				distributions = append(distributions, object{"variant": key, "rollout": d["rollout"]})
			}
			if list := objects(r["segments"]); len(list) > 0 && (len(distributions) > 0 || !o.first) {
				rules = append(rules, object{"segment": audience(list, r["segmentOperator"]), "distributions": distributions})
			}
		}
		if d, _ := f["defaultVariant"].(object); d != nil && !o.first {
			if !known[fmt.Sprint(d["key"])] {
				variants = append(variants, object{"key": d["key"], "name": d["key"]})
			}
			for _, v := range variants {
				if v := v.(object); v["key"] == d["key"] {
					v["default"] = true
				}
			}
		}
		out["variants"], out["rules"] = variants, rules
		flags = append(flags, out)
	}
	version := "1.4"
	if o.first {
		version = "1.2"
	}
	data, err := json.Marshal(object{"version": version, "namespace": "default", "flags": flags, "segments": order})
	require.NoError(t, err)
	known = map[string]object{}
	for key, s := range segments {
		known[key] = nativeSegment(s)
	}
	return data, native, known
}

func nativeSegment(s object) object {
	constraints := []any{} //nolint:prealloc // a test
	for _, c := range s["constraints"].([]any) {
		c := maps.Clone(c.(object))
		c["type"] = strings.Replace(c["type"].(string), "_COMPARISON", "_CONSTRAINT_COMPARISON", 1)
		constraints = append(constraints, c)
	}
	match := strings.Replace(s["match_type"].(string), "_MATCH", "_SEGMENT_MATCH", 1)
	return object{"key": s["key"], "name": s["name"], "matchType": match, "constraints": constraints}
}

func (o official) constraint(c object) object {
	kind, _ := c["type"].(string)
	operator, _ := c["operator"].(string)
	kind = strings.TrimSuffix(kind, "_CONSTRAINT_COMPARISON_TYPE")
	allowed := map[string][]string{
		"STRING":    {"eq", "neq", "empty", "notempty", "prefix", "suffix", "isoneof", "isnotoneof"},
		"ENTITY_ID": {"eq", "neq", "isoneof", "isnotoneof"},
		"BOOLEAN":   {"true", "false", "present", "notpresent"},
		"DATETIME":  {"eq", "neq", "lte", "gt", "gte", "present", "notpresent"},
		"NUMBER":    {"eq", "neq", "lte", "gt", "gte", "present", "notpresent", "isoneof"},
	}
	if !o.first {
		text := slices.Concat(allowed["STRING"], []string{"contains", "notcontains"})
		allowed["STRING"], allowed["ENTITY_ID"] = text, text
		allowed["DATETIME"] = append(allowed["DATETIME"], "lt")
		allowed["NUMBER"] = append(allowed["NUMBER"], "lt", "isnotoneof")
	} else if operator == "lt" {
		operator = "lte"
	}
	if !slices.Contains(allowed[kind], operator) || c["property"] == "" {
		return nil
	}
	return object{"type": kind + "_COMPARISON_TYPE", "property": c["property"], "operator": operator, "value": c["value"]}
}
