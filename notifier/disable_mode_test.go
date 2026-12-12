package notifier_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/notifier"
)

func TestResolveDisableMode(t *testing.T) {
	tests := []struct {
		name         string
		mode         notifier.DisableMode
		legacyOnInit bool
		want         notifier.DisableMode
		wantErr      assert.ErrorAssertionFunc
	}{
		{name: "nothing set", want: notifier.DisableNever, wantErr: assert.NoError},
		{name: "legacy onInit", legacyOnInit: true, want: notifier.DisableOnInit, wantErr: assert.NoError},
		{name: "never", mode: notifier.DisableNever, want: notifier.DisableNever, wantErr: assert.NoError},
		{name: "onInit", mode: notifier.DisableOnInit, want: notifier.DisableOnInit, wantErr: assert.NoError},
		{name: "always", mode: notifier.DisableAlways, want: notifier.DisableAlways, wantErr: assert.NoError},
		{
			name: "mode wins over legacy", mode: notifier.DisableNever, legacyOnInit: true,
			want: notifier.DisableNever, wantErr: assert.NoError,
		},
		{name: "invalid", mode: "sometimes", wantErr: assert.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := notifier.ResolveDisableMode(tt.mode, tt.legacyOnInit)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
