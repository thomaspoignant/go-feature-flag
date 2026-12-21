//go:build docker

package postgresqlretriever_test

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/retriever/postgresqlretriever"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
)

func TestPostgreSQLFlagsetIsolation(t *testing.T) {
	ctx := t.Context()
	uri := startPostgreSQLAndAddData(t, t.Name(), nil)
	defer stopPostgreSQL(t, t.Name())
	conn, err := pgx.Connect(ctx, uri)
	require.NoError(t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `
		CREATE TABLE flags (flag_name TEXT, flagset TEXT, config JSONB);
		INSERT INTO flags VALUES
			('banner', NULL, '{"v":1}'), ('preview', '', '{"v":2}'), ('new', 'default', '{"v":3}'),
			('shared', NULL, '{"v":0}'), ('shared', NULL, '{"v":1}'),
			('shared', '', '{"v":2}'), ('shared', 'default', '{"v":3}'),
			('legacy', NULL, '{"v":1}'), ('legacy', '', '{"v":2}'),
			('shared', 'team-A', '{"v":4}'), ('payroll', 'team-B', '{"v":5}');`)
	require.NoError(t, err)

	empty, defaultName, teamA, teamB := "", "default", "team-A", "team-B"
	const defaults = `{"banner":{"v":1},"preview":{"v":2},"new":{"v":3},"shared":{"v":3},"legacy":{"v":2}}`
	tests := []struct {
		name  string
		scope *string
		want  string
	}{
		{"nil", nil, defaults},
		{"empty", &empty, defaults},
		{"default", &defaultName, defaults},
		{"team A", &teamA, `{"shared":{"v":4}}`},
		{"team B", &teamB, `{"payroll":{"v":5}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := &fflog.FFLogger{LeveledLogger: slog.New(slog.NewTextHandler(&logs, nil))}
			r := postgresqlretriever.Retriever{URI: uri, Table: "flags"}
			require.NoError(t, r.Init(ctx, logger, tt.scope))
			defer r.Shutdown(ctx)
			got, err := r.Retrieve(ctx)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(got))
			if tt.want == defaults {
				assert.Contains(t, logs.String(), "level=ERROR")
				assert.Contains(t, logs.String(), "duplicate")
				assert.Contains(t, logs.String(), "flagName=shared selectedFlagset=default")
				assert.Contains(t, logs.String(), "flagName=legacy selectedFlagset=empty")
			} else {
				assert.NotContains(t, logs.String(), "duplicate")
			}
		})
	}

	t.Run("tie at winning priority", func(t *testing.T) {
		_, err := conn.Exec(ctx, `INSERT INTO flags VALUES ('banner', NULL, '{"v":6}')`)
		require.NoError(t, err)
		r := postgresqlretriever.Retriever{URI: uri, Table: "flags"}
		require.NoError(t, r.Init(ctx, nil, nil))
		defer r.Shutdown(ctx)
		got, err := r.Retrieve(ctx)
		require.ErrorContains(t, err, "banner")
		assert.Nil(t, got)
	})
}
