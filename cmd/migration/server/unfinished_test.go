package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

type plainVendor struct{ vendors.Vendor }

func (plainVendor) Name() string                                { return "plain" }
func (plainVendor) Dialect() engine.Dialect                     { return plainDialect{} }
func (plainVendor) Render(f *flagfile.File) ([]byte, error)     { return f.Marshal("json") }
func (plainVendor) Routes(*http.ServeMux, vendors.Environments) {}

type plainDialect struct{ engine.Dialect }

// TestUnfinishedFile reads a file that is written slowly, like by an editor or by a copy on a slow disk. Each step is a
// content and the number of polls that see it.
func TestUnfinishedFile(t *testing.T) {
	flags := func(names ...string) string {
		out := "formatVersion: 1\nsource: {vendor: plain}\nflags:\n"
		for _, name := range names {
			out += fmt.Sprintf("  %s: {variations: {x: 1}, defaultRule: {variation: x}}\n", name)
		}
		return out
	}
	type step struct {
		content string
		polls   int
		want    int // flags served at the end
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"half of the file", []step{{flags("a"), settlePolls - 1, 2}, {flags("a", "b", "c"), 1, 3}}},
		{"a flag is really removed", []step{{flags("a"), settlePolls, 1}}},
		{"the file grows slowly", []step{
			{flags("a"), settlePolls - 1, 3}, {flags("a", "b"), settlePolls - 1, 3}, {flags("a", "b", "c"), 1, 3},
		}},
		{"the same half several times", []step{
			{flags("a"), 3, 2}, {flags("a", "b"), 1, 2}, {flags("a"), 3, 2}, {flags("a", "b"), 1, 2}, {flags("a"), 3, 2},
		}},
		{"the same half, another end", []step{{flags("a"), 3, 2}, {flags("a", "b", "c"), 1, 3}, {flags("a"), 3, 3}}},
		{"an invalid part", []step{{"{", settlePolls, 2}, {flags("a", "b", "c"), 1, 3}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vendors.Register(plainVendor{})
			path := filepath.Join(t.TempDir(), "flags.yaml")
			first := flags("a", "b")
			if tt.name == "the file grows slowly" {
				first = flags("a", "b", "c")
			}
			require.NoError(t, os.WriteFile(path, []byte(first), 0o600))
			e, err := newEnvironment(EnvironmentConfig{Name: "x", Vendor: "plain", File: path}, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			require.NoError(t, e.loadFile())
			for i, s := range tt.steps {
				require.NoError(t, os.WriteFile(path, []byte(s.content), 0o600))
				// The clock of the disk may not have moved since the last write.
				when := time.Now().Add(time.Duration(i+1) * time.Second)
				require.NoError(t, os.Chtimes(path, when, when))
				for range s.polls {
					_ = e.loadFile() // the invalid content gives an error
				}
				assert.Len(t, e.Current().Engine.File.Flags, s.want, "step %d", i)
			}
		})
	}
}
