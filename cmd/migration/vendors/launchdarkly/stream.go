package launchdarkly

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// streamAll is the stream of the server SDKs. A single edited flag or segment is sent alone. Anything else is sent as
// the whole document, which an SDK applies at once: with one event per item it could mix old and new definitions.
func streamAll(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	vendors.StreamChanges(w, r, env, func(previous, current *vendors.Snapshot) [][]byte {
		if previous != nil {
			list := snapshotChanges(previous, current)
			if len(list) == 0 {
				return nil
			}
			if c := list[0]; len(list) == 1 && c.item != nil {
				return [][]byte{
					[]byte("event: patch\ndata: {\"path\":"), quote("/" + c.kind + "/" + c.key),
					[]byte(`,"data":`), c.item, []byte("}\n\n"),
				}
			}
		}
		return [][]byte{[]byte("event: put\ndata: {\"path\":\"/\",\"data\":"), current.Payload, []byte("}\n\n")}
	})
}

// The second version of the protocol, used by the "data system" of the recent SDKs, sends one event per item. The SDK
// applies them together when it receives "payload-transferred", whose state identifies the document it now has.
const (
	intentFull    = "xfer-full"
	intentChanges = "xfer-changes"
	intentNone    = "none"

	eventIntent = "server-intent"
	eventPut    = "put-object"
	eventDone   = "payload-transferred"
)

// objectKinds are the names of the kinds in this protocol.
var objectKinds = map[string]string{kindFlags: "flag", kindSegments: "segment"} //nolint:gochecknoglobals

type message struct {
	event string
	data  [][]byte
}

// state identifies the content of a snapshot; it stays the same after a restart.
func state(s *vendors.Snapshot) string { return s.ETag[1 : len(s.ETag)-1] }

// target is the version of the whole document. Some SDKs keep it in 32 bits.
func target(s *vendors.Snapshot) string { return strconv.FormatInt(s.Revision/1000, 10) }

func intent(s *vendors.Snapshot, code string) message {
	reason := map[string]string{intentFull: "payload-missing", intentChanges: "stale", intentNone: "up-to-date"}[code]
	return message{eventIntent, [][]byte{[]byte(`{"payloads":[{"id":"environment","target":` + target(s) +
		`,"intentCode":"` + code + `","reason":"` + reason + `"}]}`)}}
}

func putObject(kind, key string, version int64, item []byte) message {
	return message{eventPut, [][]byte{
		slices.Concat([]byte(`{"version":`+strconv.FormatInt(version, 10)+`,"kind":"`+kind+`","key":`), quote(key),
			[]byte(`,"object":`)),
		item, []byte("}"),
	}}
}

func transferred(state string, s *vendors.Snapshot) message {
	return message{eventDone, [][]byte{[]byte(`{"state":"` + state + `","version":` + target(s) + `}`)}}
}

// batch is a list of messages ready to be sent.
type batch struct {
	messages []message
	events   [][]byte
}

func newBatch(list []message) *batch {
	b := &batch{messages: list, events: make([][]byte, 0, 5*len(list))}
	for _, m := range list {
		b.events = append(b.events, []byte("event: "+m.event+"\ndata: "))
		b.events = append(b.events, m.data...)
		b.events = append(b.events, []byte("\n\n"))
	}
	return b
}

// fullTransfer sends everything. The segments go first, so that a flag never comes before what it uses.
func fullTransfer(s *vendors.Snapshot) *batch {
	all := snapshotItems(s)
	out, _ := s.Derived("full-transfer", func() any {
		list := make([]message, 0, len(all[kindFlags])+len(all[kindSegments])+2)
		list = append(list, intent(s, intentFull))
		for _, kind := range []string{kindSegments, kindFlags} {
			for key, item := range all[kind] {
				list = append(list, putObject(objectKinds[kind], key, itemVersion(item), item))
			}
		}
		return newBatch(append(list, transferred(state(s), s)))
	}).(*batch)
	return out
}

// transfer gives what an SDK needs to have the current document. basis is the state it told us, if any.
func transfer(previous, current *vendors.Snapshot, basis string) *batch {
	if previous == nil {
		if basis != "" && basis == state(current) {
			return newBatch([]message{intent(current, intentNone)})
		}
		return fullTransfer(current)
	}
	list := snapshotChanges(previous, current)
	// Deletions are rare. Sending everything avoids giving a version to something that no longer exists.
	if slices.ContainsFunc(list, func(c change) bool { return c.item == nil }) {
		return fullTransfer(current)
	}
	out := make([]message, 0, len(list)+2)
	out = append(out, intent(current, intentChanges))
	for _, c := range list {
		out = append(out, putObject(objectKinds[c.kind], c.key, itemVersion(c.item), c.item))
	}
	return newBatch(append(out, transferred(state(current), current)))
}

func streamTransfer(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	basis := r.URL.Query().Get("basis")
	vendors.StreamChanges(w, r, env, func(previous, current *vendors.Snapshot) [][]byte {
		return transfer(previous, current, basis).events
	})
}

func pollTransfer(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	s := current(w, r, env)
	if s == nil {
		return
	}
	writeMessages(w, transfer(nil, s, r.URL.Query().Get("basis")).messages)
}

func writeMessages(w http.ResponseWriter, list []message) {
	before := `{"events":[`
	for _, m := range list {
		_, _ = w.Write([]byte(before + `{"event":"` + m.event + `","data":`))
		for _, piece := range m.data {
			_, _ = w.Write(piece)
		}
		before = "},"
	}
	_, _ = w.Write([]byte("}]}"))
}
