package prove_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

func TestVersionsNear(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
	}{
		{name: "three numbers", text: "2.4.0", want: []string{"1.4.0", "2.5.0"}},
		{name: "two numbers", text: "2.4", want: []string{"1.4", "2.5"}},
		{name: "prefix and pre-release", text: "v2.4.1-beta", want: []string{"v1.4.0", "v2.5.0"}},
		{name: "first major version", text: "0.4.1", want: []string{"0.0.0", "0.5.0"}},
		{name: "not a version", text: "FR"},
		{name: "empty", text: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assert.Equal(t, tt.want, prove.VersionsNear(tt.text)) })
	}
}
