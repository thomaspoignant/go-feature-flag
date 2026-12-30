package growthbook

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// saved writes a file and reads it again: this is what the service does.
func saved(t *testing.T, file *flagfile.File) *flagfile.File {
	t.Helper()
	data, err := file.Marshal("yaml")
	require.NoError(t, err)
	file, err = flagfile.Parse(data)
	require.NoError(t, err)
	return file
}

// TestEnvelope compares the text of the documents: no field may appear, disappear, change or move.
func TestEnvelope(t *testing.T) {
	for name, raw := range map[string]string{
		"usual":             `{"status":200,"features":{"a":{"defaultValue":1}},"dateUpdated":"2026-01-02T03:04:05.678Z"}`,
		"other order":       `{"dateUpdated":"2026-01-02T03:04:05.678Z","features":{},"status":200}`,
		"empty sections":    `{"features":{},"experiments":[],"savedGroups":{},"contextualBandits":{},"interleavings":{}}`,
		"null sections":     `{"features":{},"experiments":null,"savedGroups":null,"contextualBandits":null,"interleavings":null}`,
		"only the flags":    `{"features":{}}`,
		"saved groups":      `{"features":{},"savedGroups":{"g":["a"]},"status":200}`,
		"experiments":       `{"experiments":[{"key":"x","b":1,"a":2}],"features":{}}`,
		"unknown fields":    `{"features":{},"future":{"b":1,"a":[12345678901234567890]},"none":null,"":1}`,
		"other status":      `{"status":"ok","features":{}}`,
		"date in seconds":   `{"features":{},"dateUpdated":"2026-01-02T03:04:05Z"}`,
		"date with an hour": `{"features":{},"dateUpdated":"2026-01-02T03:04:05.1+02:00"}`,
		"no date":           `{"features":{},"dateUpdated":null}`,
		"not a date":        `{"features":{},"dateUpdated":"yesterday"}`,
	} {
		t.Run(name, func(t *testing.T) {
			file, _, err := Vendor{}.Import([]byte(raw))
			require.NoError(t, err)
			got, err := Vendor{}.Render(saved(t, file))
			require.NoError(t, err)
			assert.Equal(t, raw, string(got))
		})
	}
}

func TestDate(t *testing.T) {
	original := time.Date(2026, 1, 2, 3, 4, 5, 678e6, time.UTC)
	const text = "2026-01-02T03:04:05.678Z"
	tests := []struct {
		name               string
		imported, modified time.Time
		previous           string
		change             bool
		want               string
	}{
		{"import", time.Time{}, time.Time{}, "", false, text},
		{"file", original, original.Add(1500 * time.Millisecond), "", false, "2026-01-02T03:04:07.178Z"},
		{"file with the time of another zone", original, original.Add(time.Hour).In(time.FixedZone("x", 7200)), "", false,
			"2026-01-02T04:04:05.678Z"},
		{"file older than the date of GrowthBook", time.Time{}, original.Add(-time.Hour), "", false, text},
		{"edited, clock of GrowthBook ahead", original.Add(-time.Hour), original.Add(-time.Hour + 3*time.Second), "", true,
			"2026-01-02T03:04:08.678Z"},
		{"same flags", time.Time{}, time.Time{}, text, false, text},
		{"change without a newer date", time.Time{}, time.Time{}, text, true, "2026-01-02T03:04:05.679Z"},
		{"change with an older date", time.Time{}, original, "2026-01-02T03:04:06Z", true, "2026-01-02T03:04:06.001Z"},
		{"change with a newer date", time.Time{}, original.Add(time.Second), text, true, "2026-01-02T03:04:06.678Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := Vendor{}.Import([]byte(`{"features":{"a":{"defaultValue":1}},"dateUpdated":"` + text + `"}`))
			require.NoError(t, err)
			var previous []byte
			if tt.previous != "" {
				file.Extra[extraDate] = tt.previous
				previous, err = Vendor{}.Render(file)
				require.NoError(t, err)
				file.Extra[extraDate] = text
			}
			if tt.change {
				file.Flags["a"].Variations[*file.Flags["a"].DefaultRule.Variation] = 2.0
			}
			file = saved(t, file)
			file.Source.ImportedAt, file.ModifiedAt = tt.imported, tt.modified
			got, err := Vendor{}.RenderNext(file, previous)
			require.NoError(t, err)
			var doc struct{ DateUpdated string }
			require.NoError(t, json.Unmarshal(got, &doc))
			assert.Equal(t, tt.want, doc.DateUpdated)
		})
	}
}

// A file written before the envelope was kept, or by hand, has the usual fields.
func TestNoEnvelope(t *testing.T) {
	file := &flagfile.File{ModifiedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	got, err := Vendor{}.Render(file)
	require.NoError(t, err)
	assert.JSONEq(t, `{"status":200,"features":{},"dateUpdated":"2026-01-02T03:04:05.000Z","savedGroups":{}}`, string(got))
	file.ModifiedAt = time.Time{}
	got, err = Vendor{}.Render(file)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "0001")
}

// The SDKs keep the previous content of a section that disappears: one that is not needed any more is sent empty.
func TestRemovedSection(t *testing.T) {
	file, _, err := Vendor{}.Import([]byte(`{"features":{}}`))
	require.NoError(t, err)
	got, err := Vendor{}.RenderNext(file, []byte(`{"features":{},"savedGroups":{"g":[1]},"contextualBandits":{"x":{}},`+
		`"interleavings":{"x":{}},"experiments":[1]}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"features":{},"savedGroups":{},"contextualBandits":{},"interleavings":{},"experiments":[]}`, string(got))
}

func TestEncryptedEnvelope(t *testing.T) {
	const key = "MDEyMzQ1Njc4OWFiY2RlZg==" // 0123456789abcdef
	const date = `"dateUpdated":"2026-01-02T03:04:05.678Z"`
	features, groups := `{"a":{"defaultValue":1}}`, `{"g":["a"]}`
	experiments := `[{"key":"x"}]`
	hidden := func(text string) string { return `"` + encryptText(t, key, text) + `"` }
	tests := []struct {
		name, original, clear string
	}{
		{"with plain sections", `{"status":200,"features":{},` + date + `,"encryptedFeatures":` + hidden(features) +
			`,"experiments":[],"encryptedExperiments":` + hidden(experiments) + `}`,
			`{"status":200,"features":` + features + `,` + date + `,"encryptedFeatures":"","experiments":` + experiments +
				`,"encryptedExperiments":""}`},
		{"without plain sections", `{"encryptedFeatures":` + hidden(features) + `,"encryptedSavedGroups":` + hidden(groups) + `}`,
			`{"encryptedFeatures":null,"encryptedSavedGroups":null,"features":` + features + `,"savedGroups":` + groups + `}`},
		{"one in clear", `{"features":{},"savedGroups":` + groups + `,"encryptedFeatures":` + hidden(features) + `}`,
			`{"features":` + features + `,"savedGroups":` + groups + `,"encryptedFeatures":""}`},
		{"in clear", `{"features":` + features + `}`, `{"features":` + features + `}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := decryptPayload([]byte(tt.original), key)
			require.NoError(t, err)
			assert.Equal(t, tt.clear, string(raw))
			file, _, err := Vendor{}.Import(raw)
			require.NoError(t, err)
			file = saved(t, file)
			rendered, err := Vendor{}.Render(file)
			require.NoError(t, err)
			assert.Equal(t, tt.clear, string(rendered))
			en, err := engine.New(file, newDialect())
			require.NoError(t, err)
			s := &vendors.Snapshot{Engine: en, Payload: rendered}
			got, err := encryptedDocument(s, key)
			require.NoError(t, err)
			want, err := vendors.Fields([]byte(tt.original))
			require.NoError(t, err)
			sent, err := vendors.Fields(got)
			require.NoError(t, err)
			require.Len(t, sent, len(want))
			for i, e := range want {
				assert.Equal(t, e.Name, sent[i].Name)
				if encryptedSections[e.Name] == "" {
					assert.Equal(t, string(e.Text), string(sent[i].Text))
				} else {
					assert.Len(t, sent[i].Text, len(e.Text))
				}
			}
			again, err := decryptPayload(got, key)
			require.NoError(t, err)
			assert.Equal(t, tt.clear, string(again))
			if len(want) > 1 {
				_, err = encryptedDocument(s, "AAAA")
				require.Error(t, err)
			}
		})
	}

	// A group added after the import is not sent in clear.
	raw, err := decryptPayload([]byte(tests[0].original), key)
	require.NoError(t, err)
	file, _, err := Vendor{}.Import(raw)
	require.NoError(t, err)
	file.Segments["secret"] = &flagfile.Segment{
		Extra: map[string]any{"type": "values"},
		Rules: []flagfile.SegmentRule{{If: &flagfile.Condition{Op: "in", Values: []any{"a"}}}},
	}
	rendered, err := Vendor{}.Render(file)
	require.NoError(t, err)
	en, err := engine.New(file, newDialect())
	require.NoError(t, err)
	got, err := encryptedDocument(&vendors.Snapshot{Engine: en, Payload: rendered}, key)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "secret")
	assert.Contains(t, string(got), "encryptedSavedGroups")
}
