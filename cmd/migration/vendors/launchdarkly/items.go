package launchdarkly

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Kinds of items, as in the document sent to the SDKs.
const (
	kindFlags    = "flags"
	kindSegments = "segments"
)

// items gives access to each flag and segment of a document. The definitions are parts of the document, not copies.
type items map[string]map[string][]byte

func snapshotItems(s *vendors.Snapshot) items {
	it, _ := s.Derived("items", func() any { return readItems(s.Payload) }).(items)
	return it
}

// readItems reads a document made by Render: compact and valid JSON.
func readItems(doc []byte) items {
	out := items{}
	members(doc, func(kind string, body []byte) bool {
		list := map[string][]byte{}
		members(body, func(key string, item []byte) bool {
			list[key] = item
			return true
		})
		out[kind] = list
		return true
	})
	return out
}

// members calls visit for each member of a compact JSON object, until it returns false.
func members(object []byte, visit func(key string, value []byte) bool) {
	for i := 1; i < len(object) && object[i] == '"'; {
		end := valueEnd(object, i)
		var key string
		if json.Unmarshal(object[i:end], &key) != nil {
			return
		}
		start := end + 1 // after the colon
		if start >= len(object) {
			return
		}
		end = valueEnd(object, start)
		if start > end || !visit(key, object[start:end:end]) {
			return
		}
		i = end + 1 // after the comma, or the end of the object
	}
}

// valueEnd returns the position after the JSON value that starts at i.
func valueEnd(data []byte, i int) int {
	depth := 0
	for ; i < len(data); i++ {
		switch data[i] {
		case '"':
			for i++; i < len(data) && data[i] != '"'; i++ {
				if data[i] == '\\' {
					i++
				}
			}
			if depth == 0 {
				return min(i+1, len(data))
			}
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return i
			}
			if depth--; depth == 0 {
				return i + 1
			}
		case ',', ':':
			if depth == 0 {
				return i
			}
		}
	}
	return min(i, len(data))
}

// change is an item that differs between two documents. A nil item was removed.
type change struct {
	kind, key string
	item      []byte
}

// snapshotChanges lists what changed since the previous snapshot. It is computed once for all the streams.
func snapshotChanges(previous, current *vendors.Snapshot) []change {
	before, after := snapshotItems(previous), snapshotItems(current)
	list, _ := current.Derived("since-"+strconv.FormatInt(previous.Revision, 10), func() any {
		var out []change
		for _, kind := range []string{kindSegments, kindFlags} {
			for key, item := range after[kind] {
				if old, ok := before[kind][key]; !ok || !bytes.Equal(old, item) {
					out = append(out, change{kind, key, item})
				}
			}
			for key := range before[kind] {
				if _, ok := after[kind][key]; !ok {
					out = append(out, change{kind, key, nil})
				}
			}
		}
		return out
	}).([]change)
	return list
}

func itemVersion(item []byte) int64 {
	var version float64
	members(item, func(key string, value []byte) bool {
		if key == "version" {
			_ = json.Unmarshal(value, &version) // written by Render
		}
		return key != "version"
	})
	return int64(version)
}

func quote(s string) []byte {
	data, _ := json.Marshal(s) // a string is always valid
	return data
}
