package launchdarkly

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestVersionCompare(t *testing.T) {
	// Each version is lower than the next one.
	ordered := []string{"0.9", "1.0.0-1", "1.0.0-2", "1.0.0-10", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta",
		"1.0.0-rc.9", "1.0.0-rc.10", "1", "1.0.1", "1.1", "2.0.0+build"}
	for i := range ordered {
		for j := range ordered {
			a, okA := asVersion(ordered[i])
			b, okB := asVersion(ordered[j])
			assert.True(t, okA && okB)
			assert.Equal(t, compareInts(i, j), a.compare(b), "%s and %s", ordered[i], ordered[j])
		}
	}
	for _, s := range []any{"", "v1", "01.0.0", "1.0.0-", "1.0.0-01", "1.0.0+", "1.2.3.4", "1.0.0-a..b", 1.0, nil} {
		_, ok := asVersion(s)
		assert.False(t, ok, "%v", s)
	}
}

func TestAsTime(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"UTC", "2024-02-29T12:00:00Z", "2024-02-29T12:00:00Z"},
		{"offset", "2024-02-29T12:00:00.5+02:30", "2024-02-29T09:30:00.5Z"},
		{"one digit hour", "2024-02-29T1:00:00Z", "2024-02-29T01:00:00Z"},
		{"milliseconds", 1000.9, "1970-01-01T00:00:01Z"},
		{"no zone", "2024-02-29T12:00:00", ""},
		{"date only", "2024-02-29", ""},
		{"month 13", "2024-13-01T00:00:00Z", ""},
		{"number as text", "1000", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := asTime(tt.value)
			assert.Equal(t, tt.want != "", ok)
			if ok {
				assert.Equal(t, tt.want, got.Format("2006-01-02T15:04:05.999Z07:00"))
			}
		})
	}
}
