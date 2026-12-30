package configcat

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// TestEnvelope compares the text of the documents: no field may appear, disappear or move, and only the address of the
// server and the redirection change.
func TestEnvelope(t *testing.T) {
	const flags = `"f":{"a":{"t":0,"v":{"b":true},"i":"x"}}`
	const flagsV5 = `"f":{"a":{"v":true,"t":0,"p":[],"r":[],"i":"x"}}`
	tests := []struct {
		name, original, want, wantV5 string
	}{
		{"usual", `{"p":{"u":"https://cdn-global.configcat.com","r":0,"s":"c2FsdA=="},` + flags + `}`,
			`{"p":{"u":"","r":0,"s":"c2FsdA=="},` + flags + `}`, `{"p":{"u":"","r":0},` + flagsV5 + `}`},
		{"redirection", `{"p":{"u":"https://cdn-eu.configcat.com","r":2,"s":"x"},"s":[],` + flags + `}`,
			`{"p":{"u":"","r":0,"s":"x"},"s":[],` + flags + `}`, `{"p":{"u":"","r":0},` + flagsV5 + `}`},
		{"only a salt", `{` + flags + `,"p":{"s":"x"}}`, `{` + flags + `,"p":{"s":"x"}}`, `{"p":{},` + flagsV5 + `}`},
		{"empty preferences", `{"p":{},` + flags + `}`, `{"p":{},` + flags + `}`, `{"p":{},` + flagsV5 + `}`},
		{"only the flags", `{` + flags + `}`, `{` + flags + `}`, `{` + flagsV5 + `}`},
		{"null fields", `{"p":null,"s":null,` + flags + `}`, `{"p":null,"s":null,` + flags + `}`, `{` + flagsV5 + `}`},
		{"no flags", `{"p":{"s":"x"},"f":{}}`, `{"p":{"s":"x"},"f":{}}`, `{"p":{},"f":{}}`},
		{"null flags", `{"p":{"s":"x"},"f":null}`, `{"p":{"s":"x"},"f":null}`, `{"p":{},"f":{}}`},
		{"without flags", `{"p":{"s":"x"}}`, `{"p":{"s":"x"}}`, `{"p":{},"f":{}}`},
		{"unknown field", `{"future":["b",1],` + flags + `}`, `{"future":["b",1],` + flags + `}`,
			`{` + flagsV5 + `}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := Vendor{}.Import([]byte(tt.original))
			require.NoError(t, err)
			data, err := file.Marshal("yaml")
			require.NoError(t, err)
			file, err = flagfile.Parse(data)
			require.NoError(t, err)
			got, err := Vendor{}.Render(file)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
			c, err := parseNative(got)
			require.NoError(t, err)
			settings, _ := older(c)
			v5, err := olderDocument(c.Preferences, settings, configV5)
			require.NoError(t, err)
			assert.Equal(t, tt.wantV5, string(v5))
		})
	}

	// A file written before the envelope was kept has a salt, and the usual fields.
	got, err := Vendor{}.Render(&flagfile.File{Extra: map[string]any{extraSalt: "x"}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"p":{"u":"","r":0,"s":"x"},"f":{}}`, string(got))
}
