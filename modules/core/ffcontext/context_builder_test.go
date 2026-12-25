package ffcontext

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewUser(t *testing.T) {
	tests := []struct {
		name string
		got  EvaluationContext
		want EvaluationContext
	}{
		{
			name: "Builder with only targetingKey",
			got:  NewEvaluationContextBuilder("random-targetingKey").Build(),
			want: EvaluationContext{
				targetingKey: "random-targetingKey",
				attributes:   map[string]any{},
			},
		},
		{
			name: "Builder with attributes attribute",
			got: NewEvaluationContextBuilder("random-targetingKey").
				AddCustom("test", "attributes").
				Build(),
			want: EvaluationContext{
				targetingKey: "random-targetingKey",
				attributes: map[string]any{
					"test": "attributes",
				},
			},
		},
		{
			name: "Builder with attributes attribute",
			got: NewEvaluationContextBuilder("random-targetingKey").
				Anonymous(true).
				AddCustom("test", "attributes").
				Build(),
			want: EvaluationContext{
				targetingKey: "random-targetingKey",
				attributes: map[string]any{
					"test":             "attributes",
					anonymousAttribute: true,
				},
			},
		},
		{
			name: "NewUser with targetingKey",
			got:  NewEvaluationContext("random-targetingKey"),
			want: EvaluationContext{
				targetingKey: "random-targetingKey",
				attributes:   map[string]any{},
			},
		},
		{
			name: "NewUser without targetingKey",
			got:  NewEvaluationContext(""),
			want: EvaluationContext{
				targetingKey: "",
				attributes:   map[string]any{},
			},
		},
		{
			name: "NewAnonymousUser with targetingKey",
			got:  NewAnonymousEvaluationContext("random-targetingKey"),
			want: EvaluationContext{
				targetingKey: "random-targetingKey",
				attributes: map[string]any{
					anonymousAttribute: true,
				},
			},
		},
		{
			name: "NewAnonymousUser without targetingKey",
			got:  NewAnonymousEvaluationContext(""),
			want: EvaluationContext{
				targetingKey: "",
				attributes: map[string]any{
					anonymousAttribute: true,
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.got)
			assert.Equal(t, tt.want.IsAnonymous(), tt.got.IsAnonymous())
			assert.Equal(t, tt.want.GetKey(), tt.got.GetKey())
			assert.Equal(t, tt.want.GetCustom(), tt.got.GetCustom())
		})
	}
}

func TestNewEvaluationContextWithoutTargetingKey(t *testing.T) {
	ctx := NewEvaluationContext("")
	assert.Equal(t, "", ctx.GetKey(), "Should have empty targeting key")
	assert.Equal(t, map[string]any{}, ctx.GetCustom(), "Should have empty custom attributes")
	assert.False(t, ctx.IsAnonymous(), "Should not be anonymous by default")
}

func TestNewEvaluationContextBuilderWithoutTargetingKey(t *testing.T) {
	ctx := NewEvaluationContextBuilder("").
		AddCustom("role", "admin").
		AddCustom(anonymousAttribute, true).
		Build()

	assert.Equal(t, "", ctx.GetKey(), "Should have empty targeting key")
	assert.Equal(t, "admin", ctx.GetCustom()["role"], "Should have custom attributes")
	assert.True(t, ctx.IsAnonymous(), "Should be anonymous when set")
}

func TestEvaluationContextBuilderReuseDoesNotChangeBuiltContext(t *testing.T) {
	tests := []struct {
		name          string
		reuse         func(b EvaluationContextBuilder)
		wantCustom    map[string]any
		wantAnonymous bool
	}{
		{
			name: "changing a custom attribute after Build",
			reuse: func(b EvaluationContextBuilder) {
				b.AddCustom("plan", "pro")
			},
			wantCustom: map[string]any{"plan": "free"},
		},
		{
			name: "adding a custom attribute after Build",
			reuse: func(b EvaluationContextBuilder) {
				b.AddCustom("region", "eu")
			},
			wantCustom: map[string]any{"plan": "free"},
		},
		{
			name: "changing anonymous after Build",
			reuse: func(b EvaluationContextBuilder) {
				b.Anonymous(true)
			},
			wantCustom: map[string]any{"plan": "free"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builder := NewEvaluationContextBuilder("random-targetingKey").AddCustom("plan", "free")
			ctx := builder.Build()

			tt.reuse(builder)

			assert.Equal(t, tt.wantCustom, ctx.GetCustom())
			assert.Equal(t, tt.wantAnonymous, ctx.IsAnonymous())
		})
	}
}
