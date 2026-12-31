package statsig

import (
	"encoding/json"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// ServedDocuments gives what the SDKs receive, without a server: the document of /v2, and the answers for the browsers.
func ServedDocuments(en *engine.Engine, users []map[string]any) (v2 []byte, answers [][]byte, err error) {
	if v2, err = renderV2(en.File, 1); err != nil {
		return nil, nil, err
	}
	s := &vendors.Snapshot{Engine: en}
	for _, u := range users {
		data, err := json.Marshal(initializeResponse(s, u, "client-key", "djb2"))
		if err != nil {
			return nil, nil, err
		}
		answers = append(answers, data)
	}
	return v2, answers, nil
}
