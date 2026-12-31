// Command traceinfo reads the traces written by the file exporter of the collector and answers two questions: which
// services record the evaluations of the flags, and does the trace of an evaluation hold the request of the user and its
// result?
//
//	traceinfo [-flag paymentFailure] [-example] traces.json
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
)

type attributes []struct {
	Key   string `json:"key"`
	Value struct {
		String *string  `json:"stringValue"`
		Int    *string  `json:"intValue"`
		Bool   *bool    `json:"boolValue"`
		Double *float64 `json:"doubleValue"`
	} `json:"value"`
}

func (a attributes) get(keys ...string) string {
	for _, key := range keys {
		for _, kv := range a {
			if kv.Key != key {
				continue
			}
			switch v := kv.Value; {
			case v.String != nil:
				return *v.String
			case v.Int != nil:
				return *v.Int
			case v.Bool != nil:
				return fmt.Sprint(*v.Bool)
			case v.Double != nil:
				return fmt.Sprint(*v.Double)
			}
		}
	}
	return ""
}

type span struct {
	TraceID    string     `json:"traceId"`
	SpanID     string     `json:"spanId"`
	ParentID   string     `json:"parentSpanId"`
	Name       string     `json:"name"`
	Start      string     `json:"startTimeUnixNano"`
	End        string     `json:"endTimeUnixNano"`
	Attributes attributes `json:"attributes"`
	Events     []struct {
		Name       string     `json:"name"`
		Attributes attributes `json:"attributes"`
	} `json:"events"`
	Status struct {
		Code int `json:"code"`
	} `json:"status"`
	service string
}

type evaluation struct{ event, flag, variant, user string }

// evaluations reads the events of the hooks of OpenFeature, which use the old and the new names of the conventions.
func (s *span) evaluations() []evaluation {
	var out []evaluation
	for _, e := range s.Events {
		if !strings.HasPrefix(e.Name, "feature_flag") {
			continue
		}
		out = append(out, evaluation{
			event:   e.Name,
			flag:    e.Attributes.get("feature_flag.key"),
			variant: e.Attributes.get("feature_flag.result.variant", "feature_flag.variant"),
			user:    e.Attributes.get("feature_flag.context.id"),
		})
	}
	return out
}

const statusError = 2

func main() {
	only := flag.String("flag", "", "describe only this flag")
	example := flag.Bool("example", false, "print one trace per variant")
	flag.Parse()
	traces, err := read(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "traceinfo:", err)
		os.Exit(1)
	}
	fmt.Printf("%d traces\n", len(traces))
	printRecorders(traces, *only)
	printJoin(traces, *only, *example)
}

func read(path string) (map[string][]*span, error) {
	f, err := os.Open(path) //nolint:gosec // the file given by the user
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	traces := map[string][]*span{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 64<<20)
	for scanner.Scan() {
		var batch struct {
			ResourceSpans []struct {
				Resource struct {
					Attributes attributes `json:"attributes"`
				} `json:"resource"`
				ScopeSpans []struct {
					Spans []*span `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if json.Unmarshal(scanner.Bytes(), &batch) != nil {
			continue // the last line may be in progress
		}
		for _, rs := range batch.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					s.service = rs.Resource.Attributes.get("service.name")
					traces[s.TraceID] = append(traces[s.TraceID], s)
				}
			}
		}
	}
	return traces, scanner.Err()
}

// printRecorders lists, for each service and flag, the evaluations found on the spans.
func printRecorders(traces map[string][]*span, only string) {
	type key struct{ service, flag, event string }
	type count struct{ total, withUser, withVariant int }
	counts := map[key]*count{}
	for _, spans := range traces {
		for _, s := range spans {
			for _, e := range s.evaluations() {
				if only != "" && e.flag != only {
					continue
				}
				k := key{s.service, e.flag, e.event}
				if counts[k] == nil {
					counts[k] = &count{}
				}
				counts[k].total++
				if e.user != "" {
					counts[k].withUser++
				}
				if e.variant != "" {
					counts[k].withVariant++
				}
			}
		}
	}
	fmt.Printf("\n== who records the evaluations\n%-18s %-28s %-26s %7s %9s %11s\n",
		"service", "flag", "event", "count", "variant", "context.id")
	keys := make([]key, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		return strings.Compare(a.service+a.flag+a.event, b.service+b.flag+b.event)
	})
	for _, k := range keys {
		c := counts[k]
		fmt.Printf("%-18s %-28s %-26s %7d %9d %11d\n", k.service, k.flag, k.event, c.total, c.withVariant, c.withUser)
	}
}

// printJoin tells, for each flag and variant, what became of the requests of the users in the same traces.
func printJoin(traces map[string][]*span, only string, example bool) {
	type key struct{ flag, variant string }
	type count struct {
		traces, root, user, errorSpan, failed int
		example                               []*span
	}
	counts := map[key]*count{}
	for _, spans := range traces {
		seen := map[key]bool{}
		for _, s := range spans {
			for _, e := range s.evaluations() {
				if e.variant != "" && (only == "" || e.flag == only) {
					seen[key{e.flag, e.variant}] = true
				}
			}
		}
		root, user, errorSpan := false, false, false
		failed := false
		for _, s := range spans {
			if s.ParentID == "" {
				root = true
				failed = s.Status.Code == statusError
			}
			user = user || s.Attributes.get("enduser.id") != ""
			errorSpan = errorSpan || s.Status.Code == statusError
		}
		for k := range seen {
			c := counts[k]
			if c == nil {
				c = &count{}
				counts[k] = c
			}
			c.traces++
			c.root += one(root)
			c.user += one(user)
			c.errorSpan += one(errorSpan)
			c.failed += one(failed)
			if len(spans) > len(c.example) {
				c.example = spans
			}
		}
	}
	fmt.Printf("\n== the traces that hold an evaluation\n%-28s %-8s %7s %9s %8s %12s %14s\n",
		"flag", "variant", "traces", "has root", "has user", "error inside", "request failed")
	keys := make([]key, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int { return strings.Compare(a.flag+a.variant, b.flag+b.variant) })
	for _, k := range keys {
		c := counts[k]
		fmt.Printf("%-28s %-8s %7d %9d %8d %12d %14d\n", k.flag, k.variant, c.traces, c.root, c.user, c.errorSpan, c.failed)
	}
	if !example {
		return
	}
	for _, k := range keys {
		fmt.Printf("\n== the largest trace with %s=%s\n", k.flag, k.variant)
		printTree(counts[k].example)
	}
}

func one(b bool) int {
	if b {
		return 1
	}
	return 0
}

func printTree(spans []*span) {
	known := map[string]bool{}
	children := map[string][]*span{}
	for _, s := range spans {
		known[s.SpanID] = true
	}
	for _, s := range spans {
		parent := s.ParentID
		if !known[parent] {
			parent = ""
		}
		children[parent] = append(children[parent], s)
	}
	var walk func(parent string, depth int)
	walk = func(parent string, depth int) {
		slices.SortFunc(children[parent], func(a, b *span) int { return strings.Compare(a.Start, b.Start) })
		for _, s := range children[parent] {
			line := fmt.Sprintf("%s%s: %s", strings.Repeat("  ", depth), s.service, s.Name)
			if s.Status.Code == statusError {
				line += "  [ERROR]"
			}
			for _, e := range s.evaluations() {
				line += fmt.Sprintf("  {%s=%s user=%.8s}", e.flag, e.variant, e.user)
			}
			fmt.Println(line)
			walk(s.SpanID, depth+1)
		}
	}
	walk("", 0)
}
