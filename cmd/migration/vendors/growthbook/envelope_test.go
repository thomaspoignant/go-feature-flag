package growthbook

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		"other status":      `{"status":201,"features":{}}`,
		"date in seconds":   `{"features":{},"dateUpdated":"2026-01-02T03:04:05Z"}`,
		"date with an hour": `{"features":{},"dateUpdated":"2026-01-02T03:04:05.1+02:00"}`,
		"no date":           `{"features":{},"dateUpdated":null}`,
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
			var doc struct {
				DateUpdated string `json:"dateUpdated"`
			}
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

// TestEncryptedEnvelope checks that everything that can be encrypted is, whatever the file says, and that the document
// of GrowthBook does not change when it was already encrypted.
func TestEncryptedEnvelope(t *testing.T) {
	const key = "MDEyMzQ1Njc4OWFiY2RlZg==" // 0123456789abcdef
	const date = `"dateUpdated":"2026-01-02T03:04:05.678Z"`
	const features, groups, experiments = `{"secret":{"defaultValue":1}}`, `{"secret":["a"]}`, `[{"key":"secret"}]`
	const bandits, interleavings = `{"secret":{"contexts":[]}}`, `{"secret":{"a":1}}`
	hidden := func(text string) string { return `"` + encryptText(t, key, text) + `"` }
	addGroup := func(file *flagfile.File) {
		file.Segments["secret"] = &flagfile.Segment{
			Extra: map[string]any{"type": "values"},
			Rules: []flagfile.SegmentRule{{If: &flagfile.Condition{Op: "in", Values: []any{"a"}}}},
		}
	}
	tests := []struct {
		name, original string
		edit           func(file *flagfile.File)
		// want is the document with the encrypted parts in clear.
		want string
	}{
		{"with plain sections", `{"status":200,"features":{},` + date + `,"encryptedFeatures":` + hidden(features) +
			`,"experiments":[],"encryptedExperiments":` + hidden(experiments) + `}`, nil,
			`{"status":200,"features":{},` + date + `,"encryptedFeatures":` + features + `,"experiments":[],` +
				`"encryptedExperiments":` + experiments + `}`},
		{"without plain sections",
			`{"encryptedFeatures":` + hidden(features) + `,"encryptedSavedGroups":` + hidden(groups) + `}`, nil,
			`{"encryptedFeatures":` + features + `,"encryptedSavedGroups":` + groups + `}`},
		{"all in clear", `{"features":` + features + `,"savedGroups":` + groups + `,"experiments":` + experiments +
			`,"contextualBandits":` + bandits + `,"interleavings":` + interleavings + `}`, nil,
			`{"features":{},"savedGroups":{},"experiments":[],"contextualBandits":{},"interleavings":{},` +
				`"encryptedContextualBandits":` + bandits + `,"encryptedExperiments":` + experiments +
				`,"encryptedFeatures":` + features + `,"encryptedInterleavings":` + interleavings +
				`,"encryptedSavedGroups":` + groups + `}`},
		{"groups in clear next to encrypted features",
			`{"features":{},"savedGroups":` + groups + `,"encryptedFeatures":` + hidden(features) + `}`, nil,
			`{"features":{},"savedGroups":{},"encryptedFeatures":` + features + `,"encryptedSavedGroups":` + groups + `}`},
		{"group added to an empty section", `{"features":{},"savedGroups":{},"encryptedFeatures":` + hidden(features) + `}`,
			addGroup, `{"features":{},"savedGroups":{},"encryptedFeatures":` + features +
				`,"encryptedSavedGroups":` + groups + `}`},
		{"group added without section", `{"features":{},"encryptedFeatures":` + hidden(features) + `}`,
			addGroup, `{"features":{},"encryptedFeatures":` + features +
				`,"savedGroups":{},"encryptedSavedGroups":` + groups + `}`},
		{"group added without section nor plain features", `{"encryptedFeatures":` + hidden(features) + `}`,
			addGroup, `{"encryptedFeatures":` + features + `,"savedGroups":{},"encryptedSavedGroups":` + groups + `}`},
		{"sections added by hand", `{"features":{},"experiments":[],"interleavings":{}}`, func(file *flagfile.File) {
			file.Extra[extraExperiments] = []any{map[string]any{"key": "secret"}}
			file.Extra[extraInterleaving] = map[string]any{"secret": map[string]any{"a": 1.0}}
		}, `{"features":{},"experiments":[],"interleavings":{},"encryptedExperiments":` + experiments +
			`,"encryptedFeatures":{},"encryptedInterleavings":` + interleavings + `}`},
		{"file written by hand", `{"features":` + features + `}`, func(file *flagfile.File) {
			file.Extra = map[string]any{extraDate: "2026-01-02T03:04:05.678Z"}
			addGroup(file)
		}, `{"status":200,"features":{},` + date + `,"savedGroups":{},"encryptedFeatures":` + features +
			`,"encryptedSavedGroups":` + groups + `}`},
		{"null sections", `{"features":{},"savedGroups":null,"experiments":null}`, nil,
			`{"features":{},"savedGroups":null,"experiments":null,"encryptedFeatures":{}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := decryptPayload([]byte(tt.original), key)
			require.NoError(t, err)
			file, _, err := Vendor{}.Import(raw)
			require.NoError(t, err)
			if tt.edit != nil {
				tt.edit(file)
			}
			rendered, err := Vendor{}.Render(saved(t, file))
			require.NoError(t, err)
			got, err := encryptedDocument(rendered, key)
			require.NoError(t, err)
			assert.NotContains(t, string(got), "secret")

			list, err := vendors.Fields(got)
			require.NoError(t, err)
			for i, e := range list {
				if encryptedSections[e.Name] == "" {
					continue
				}
				var text string
				require.NoError(t, json.Unmarshal(e.Text, &text))
				list[i].Text, err = decrypt(text, key)
				require.NoError(t, err)
			}
			clearText, err := vendors.WriteFields(list)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(clearText))

			_, err = encryptedDocument(rendered, "AAAA")
			require.Error(t, err)
		})
	}
}

// The Go SDK reads "SavedGroups" like "savedGroups", other SDKs do not, and it would not be encrypted.
func TestSectionNames(t *testing.T) {
	for _, name := range []string{"SavedGroups", "Features", "encryptedfeatures"} {
		_, _, err := Vendor{}.Import([]byte(`{"features":{},"` + name + `":{}}`))
		require.ErrorContains(t, err, "must be written")
		for _, extra := range []map[string]any{
			{extraOthers: map[string]any{name: map[string]any{}}}, {extraEnvelope: []any{name}},
		} {
			_, err = Vendor{}.Render(&flagfile.File{Extra: extra})
			require.ErrorContains(t, err, "must be written")
		}
	}
	for _, name := range []string{"features", "savedGroups", "experiments", "encryptedFeatures"} {
		_, err := Vendor{}.Render(&flagfile.File{Extra: map[string]any{extraOthers: map[string]any{name: map[string]any{}}}})
		require.ErrorContains(t, err, "cannot be there")
	}
}

func TestCheckDecryptionKey(t *testing.T) {
	for _, tt := range []struct{ name, key, want string }{
		{"16 bytes", "MDEyMzQ1Njc4OWFiY2RlZg==", ""},
		{"32 bytes", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=", ""},
		{"not base 64", "not a key", "base 64"},
		{"too short", "AAAA", "3 bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := Vendor{}.CheckDecryptionKey(tt.key)
			if tt.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.want)
			assert.NotContains(t, err.Error(), tt.key)
		})
	}
}
