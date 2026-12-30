//go:build js && wasm

// Command playground exposes the importer, the engine and the vendors' own evaluators to a web page.
//
//	GOOS=js GOARCH=wasm go build -trimpath -ldflags "-s -w" -o playground.wasm ./playground
package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"syscall/js"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

type request struct {
	Vendor   string         `json:"vendor"`
	Original string         `json:"original"`
	File     string         `json:"file"`
	User     map[string]any `json:"user"`
	Users    int            `json:"users"`
	Seed     uint64         `json:"seed"`
}

type row struct {
	Flag     string        `json:"flag"`
	Ours     prove.Outcome `json:"ours"`
	Theirs   prove.Outcome `json:"theirs"`
	Same     bool          `json:"same"`
	Reason   string        `json:"reason"`
	RuleName string        `json:"ruleName"`
	// Skipped says why the answers cannot be compared.
	Skipped string `json:"skipped,omitempty"`
}

func main() {
	js.Global().Set("migration", js.FuncOf(func(_ js.Value, args []js.Value) any {
		out, err := call(args[0].String(), args[1].String())
		if err != nil {
			out = map[string]any{"error": err.Error()}
		}
		data, err := json.Marshal(out)
		if err != nil {
			return `{"error":"the result cannot be written in JSON"}`
		}
		return string(data)
	}))
	js.Global().Call("migrationReady")
	select {}
}

func call(name, body string) (out any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("unexpected failure: %v", r)
		}
	}()
	var q request
	if err := json.Unmarshal([]byte(body), &q); err != nil {
		return nil, err
	}
	if name == "vendors" {
		return vendors.Names(), nil
	}
	v, err := vendors.Get(q.Vendor)
	if err != nil {
		return nil, err
	}
	ref, err := prove.Get(q.Vendor)
	if err != nil {
		return nil, err
	}
	switch name {
	case "import":
		file, warnings, err := v.Import([]byte(q.Original))
		if err != nil {
			return nil, err
		}
		data, err := file.Marshal("yaml")
		return map[string]any{"file": string(data), "warnings": warnings}, err
	case "user":
		next, err := ref.Contexts([]byte(q.Original))
		if err != nil {
			return nil, err
		}
		return next(rand.New(rand.NewPCG(q.Seed, 0))), nil // #nosec G404 -- sample data
	case "random":
		raw := ref.RandomEnvironment(rand.New(rand.NewPCG(q.Seed, 1)), 8) // #nosec G404 -- sample data
		return json.RawMessage(raw), nil
	case "evaluate":
		return evaluate(v, ref, q)
	case "prove":
		file, err := flagfile.Parse([]byte(q.File))
		if err != nil {
			return nil, err
		}
		return prove.Run(v, ref, prove.Options{
			Raw: []byte(q.Original), File: file, Random: q.Users, Seed: q.Seed, MaxDifferences: 5, Workers: 1,
		})
	}
	return nil, fmt.Errorf("unknown function %q", name)
}

func evaluate(v vendors.Vendor, ref prove.Reference, q request) (any, error) {
	file, err := flagfile.Parse([]byte(q.File))
	if err != nil {
		return nil, err
	}
	en, err := engine.New(file, v.Dialect())
	if err != nil {
		return nil, err
	}
	theirs, err := ref.New([]byte(q.Original))
	if err != nil {
		return nil, err
	}
	defer theirs.Close()
	keys := make([]string, 0, len(file.Flags))
	for k := range file.Flags {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	rows := make([]row, 0, len(keys))
	for _, k := range keys {
		a := en.Evaluate(k, q.User)
		r := row{Flag: k, Ours: ref.Normalize(file, k, a), Theirs: theirs.Evaluate(k, q.User)}
		r.Reason, r.RuleName = a.Reason, a.RuleName
		if s, ok := theirs.(prove.Skipper); ok {
			r.Skipped, _ = s.Skip(k, q.User)
		}
		r.Same = reflect.DeepEqual(r.Ours, r.Theirs)
		rows = append(rows, r)
	}
	return rows, nil
}
