package flag

// Context is copied on purpose by the dependency helpers (value receivers), the pointer receiver is only a setter.
//
//nolint:recvcheck
type Context struct {
	// EvaluationContextEnrichment will be merged with the evaluation context sent during the evaluation.
	// It is useful to add common attributes to all the evaluation, such as a server version, environment, ...
	//
	// All those fields will be included in the custom attributes of the evaluation context,
	// if in the evaluation context you have a field with the same name, it will override the common one.
	// Default: nil
	EvaluationContextEnrichment map[string]any `json:"evaluationContextEnrichment,omitempty"`

	// DefaultSdkValue is the default value of the SDK when calling the variation.
	DefaultSdkValue any `json:"defaultSdkValue,omitempty"`

	// GetFlag gives access to the other flags, it is required to evaluate the dependencies between flags.
	// Without it a flag with a dependency never has it met.
	GetFlag func(flagName string) (Flag, bool) `json:"-"`

	// memo keeps what has been computed about the parent flags (a parent shared by several paths is resolved
	// once) and the flags being resolved (to stop on circular dependencies).
	memo *dependencyMemo
}

// WithMemo returns a copy of the context that shares what is computed about the parent flags.
// It is valid for one pass over a fixed set of flags evaluated with the same evaluation context and date
// (the parents are resolved with the evaluation context, not with the flag being evaluated, so the result
// only depends on the parent name): do not keep it longer, and do not share it between goroutines.
func (c Context) WithMemo() Context {
	if c.memo == nil {
		c.memo = &dependencyMemo{}
	}
	return c
}

// AddIntoEvaluationContextEnrichment adds a key and value to the evaluation context enrichment.
func (s *Context) AddIntoEvaluationContextEnrichment(key string, value any) {
	if s.EvaluationContextEnrichment == nil {
		s.EvaluationContextEnrichment = make(map[string]any)
	}
	s.EvaluationContextEnrichment[key] = value
}
