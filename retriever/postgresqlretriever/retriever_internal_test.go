package postgresqlretriever

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildQuery(t *testing.T) {
	empty, defaultName, team := "", "default", "team-A"
	const base = `SELECT "flag_name", "config", "flagset" FROM "flags" WHERE "flagset" = $1`
	const defaults = base + ` OR "flagset" = '' OR "flagset" IS NULL ORDER BY "flag_name", ("flagset" = $1) DESC NULLS LAST`
	for _, tt := range []struct {
		name               string
		scope              *string
		wantQuery, wantArg string
	}{
		{"nil", nil, defaults, defaultName},
		{"empty", &empty, defaults, defaultName},
		{"default", &defaultName, defaults, defaultName},
		{"named", &team, base + ` ORDER BY "flag_name"`, team},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := Retriever{Table: "flags", columns: defaultColumns, flagset: tt.scope}
			query, arg := r.buildQuery()
			assert.Equal(t, tt.wantQuery, query)
			assert.Equal(t, tt.wantArg, arg)
		})
	}
}
