package ffcontext

import "maps"

// NewEvaluationContextBuilder constructs a new EvaluationContextBuilder, specifying the user targetingKey.
//
// For authenticated users, the targetingKey may be a username or e-mail address. For anonymous users,
// this could be an IP address or session ID.
func NewEvaluationContextBuilder(key string) EvaluationContextBuilder {
	return &evaluationContextBuilderImpl{
		key:    key,
		custom: map[string]any{},
	}
}

// EvaluationContextBuilder is a builder to create an EvaluationContext.
type EvaluationContextBuilder interface {
	// Deprecated: Anonymous is to flag the context for an anonymous context or not.
	// This function is here for compatibility reason, please consider to use AddCustom("anonymous", true)
	// instead of using this function.
	Anonymous(bool) EvaluationContextBuilder

	AddCustom(string, any) EvaluationContextBuilder
	Build() EvaluationContext
}

type evaluationContextBuilderImpl struct {
	// Key is the only mandatory attribute
	key    string
	custom value
}

// Deprecated: Anonymous is to flag the context for an anonymous context or not.
// This function is here for compatibility reason, please consider using AddCustom("anonymous", true)
// instead of using this function.
func (u *evaluationContextBuilderImpl) Anonymous(anonymous bool) EvaluationContextBuilder {
	u.custom[anonymousAttribute] = anonymous
	return u
}

// AddCustom allows you to add an attributes attribute to the EvaluationContext.
func (u *evaluationContextBuilderImpl) AddCustom(
	key string,
	value any,
) EvaluationContextBuilder {
	u.custom[key] = value
	return u
}

// Build is creating the EvaluationContext.
func (u *evaluationContextBuilderImpl) Build() EvaluationContext {
	return EvaluationContext{
		targetingKey: u.key,
		attributes:   maps.Clone(u.custom),
	}
}
