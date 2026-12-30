package statsig

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// The SDKs ask for the index of the id lists (get_id_lists), then download each file from its URL without any key,
// and later only what was added at its end. A file therefore keeps its id while ids are added. When an id is removed
// the file gets a new id, and the SDKs download it again.

const pathList = "/v1/id_list_files/"

type listFile struct {
	name, id string
	created  int64
	content  []byte
}

type listIndexEntry struct {
	Name         string `json:"name"`
	Size         int    `json:"size"`
	CreationTime int64  `json:"creationTime"`
	URL          string `json:"url"`
	FileID       string `json:"fileID"`
}

// lists remembers the files of the environments.
type lists struct {
	mu   sync.Mutex
	envs map[vendors.Served]*envLists
}

type envLists struct {
	revision int64
	files    map[string]*listFile
	// tokens are the last parts of the URLs. They cannot be guessed without the key of an SDK.
	tokens map[string]*listFile
}

// update builds the files of a snapshot. l.mu is held.
func (l *lists) update(env vendors.Served, s *vendors.Snapshot) *envLists {
	e := l.envs[env]
	if e == nil {
		e = &envLists{files: map[string]*listFile{}, tokens: map[string]*listFile{}}
		l.envs[env] = e
	}
	if e.revision >= s.Revision {
		return e
	}
	e.revision = s.Revision
	previous := e.files
	e.files = make(map[string]*listFile, len(s.Engine.File.Segments))
	for name, def := range s.Engine.File.Segments {
		ids, err := segmentIDs(def)
		if err != nil {
			continue // Render already refused such a file
		}
		var content bytes.Buffer
		for _, id := range ids {
			content.WriteString("+" + id + "\n")
		}
		if content.Len() == 0 {
			content.WriteString("-none\n") // the SDKs do not accept an empty file
		}
		old := previous[name]
		if old != nil && bytes.HasPrefix(content.Bytes(), old.content) {
			old.content = content.Bytes()
			e.files[name] = old
			continue
		}
		sum := sha256.Sum256(content.Bytes())
		e.files[name] = &listFile{
			name: name, id: hex.EncodeToString(sum[:12]), created: s.Revision, content: content.Bytes(),
		}
	}
	// The previous files stay available for the SDKs that are about to download them.
	for token, f := range e.tokens {
		if e.files[f.name] != f && previous[f.name] != f {
			delete(e.tokens, token)
		}
	}
	return e
}

// index lists the files. The token of a URL depends on the key: it is the same on every instance of this service.
func (l *lists) index(env vendors.Served, s *vendors.Snapshot, key, base string) map[string]listIndexEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.update(env, s)
	out := make(map[string]listIndexEntry, len(e.files))
	for name, f := range e.files {
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write([]byte(name + "\x00" + f.id))
		token := hex.EncodeToString(mac.Sum(nil))
		e.tokens[token] = f
		out[name] = listIndexEntry{
			Name: name, Size: len(f.content), CreationTime: f.created, URL: base + pathList + token, FileID: f.id,
		}
	}
	return out
}

func (l *lists) find(token string) []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.envs {
		if f, ok := e.tokens[token]; ok {
			return f.content
		}
	}
	return nil
}

// download serves the end of a file. After an error, or an empty answer, the SDKs keep the list they have.
func (l *lists) download(w http.ResponseWriter, r *http.Request) {
	content := l.find(r.PathValue("token"))
	if content == nil {
		http.Error(w, "", http.StatusNotFound)
		return
	}
	from, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes=")
	if !ok {
		from = r.URL.Query().Get("range")
	}
	code := http.StatusOK
	from, _, _ = strings.Cut(from, "-")
	if n, err := strconv.Atoi(from); err == nil && n > 0 {
		if n >= len(content) {
			w.Header().Set("Content-Length", "0")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Range",
			"bytes "+strconv.Itoa(n)+"-"+strconv.Itoa(len(content)-1)+"/"+strconv.Itoa(len(content)))
		content, code = content[n:], http.StatusPartialContent
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(code)
	_, _ = w.Write(content)
}
