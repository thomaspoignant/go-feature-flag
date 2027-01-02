package ffclient

import (
	"context"
	"errors"

	"github.com/thomaspoignant/go-feature-flag/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/internal/flagstate"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
)

// AllFlagsState return the values of all the flags for a specific user.
// If a valid field is false, it means that we had an error when checking the flags.
func AllFlagsState(ctx ffcontext.Context) flagstate.AllFlags {
	return ff.AllFlagsState(ctx)
}

// GetFlagDefinitions returns all flag definitions currently stored in the cache.
// If cache hasn't been initialized, an error reporting this is returned.
func GetFlagDefinitions() (map[string]flag.Flag, error) {
	return ff.GetFlagDefinitions()
}

// GetFlagsFromCache returns all flag definitions currently stored in the cache.
//
// Deprecated: Use GetFlagDefinitions instead.
func GetFlagsFromCache() (map[string]flag.Flag, error) {
	return ff.GetFlagsFromCache()
}

// GetFlagsFromCacheWithContext returns all flag definitions currently stored in the cache.
//
// Deprecated: Use GetFlagDefinitions instead.
func GetFlagsFromCacheWithContext(ctx context.Context) (map[string]flag.Flag, error) {
	return ff.GetFlagsFromCacheWithContext(ctx)
}

// GetAllFlagsForEvaluation returns all the flags present in the cache with their parents.
// If cache hasn't been initialized, an error reporting this is returned.
func GetAllFlagsForEvaluation() (map[string]flag.FlagWithParents, error) {
	return ff.GetAllFlagsForEvaluation()
}

// GetFlagStates is evaluating all the flags in flagsToEvaluate based on the context provided.
// If flagsToEvaluate is nil or empty, it will evaluate all the flags available in GO Feature Flag.
func (g *GoFeatureFlag) GetFlagStates(
	evaluationCtx ffcontext.Context,
	flagsToEvaluate []string,
) flagstate.AllFlags {
	if g == nil {
		return flagstate.AllFlags{}
	}
	if g.config.Offline {
		return flagstate.NewAllFlags()
	}

	flagCtx := g.newFlagContext(nil)
	var flags map[string]flag.FlagWithParents
	var err error

	if len(flagsToEvaluate) != 0 {
		flags, err = g.retrieverManager.GetListOfFlagsForEvaluation(flagsToEvaluate)
	} else {
		flags, err = g.GetAllFlagsForEvaluation()
	}
	if err != nil {
		return flagstate.AllFlags{}
	}
	allFlags := flagstate.NewAllFlags()
	for key, currentFlag := range flags {
		allFlags.AddFlag(
			key,
			flagstate.FromFlagEvaluation(key, evaluationCtx, flagCtx, currentFlag),
		)
	}
	return allFlags
}

// AllFlagsState return a flagstate.AllFlags that contains all the flags for a specific user.
func (g *GoFeatureFlag) AllFlagsState(evaluationCtx ffcontext.Context) flagstate.AllFlags {
	if g == nil {
		return flagstate.AllFlags{}
	}
	return g.GetFlagStates(evaluationCtx, []string{})
}

// GetFlagDefinitions returns all flag definitions currently stored in the cache.
// If cache hasn't been initialized, an error reporting this is returned.
func (g *GoFeatureFlag) GetFlagDefinitions() (map[string]flag.Flag, error) {
	if g == nil || g.retrieverManager == nil {
		return nil, errors.New("cache is not initialized")
	}
	return g.retrieverManager.GetFlagDefinitions()
}

// GetFlagsFromCache returns all flag definitions currently stored in the cache.
//
// Deprecated: Use GetFlagDefinitions instead.
func (g *GoFeatureFlag) GetFlagsFromCache() (map[string]flag.Flag, error) {
	return g.GetFlagDefinitions()
}

// GetFlagsFromCacheWithContext returns all flag definitions currently stored in the cache.
//
// Deprecated: Use GetFlagDefinitions instead.
func (g *GoFeatureFlag) GetFlagsFromCacheWithContext(_ context.Context) (map[string]flag.Flag, error) {
	return g.GetFlagDefinitions()
}

// GetAllFlagsForEvaluation returns all the flags present in the cache with their parents.
// If cache hasn't been initialized, an error reporting this is returned.
func (g *GoFeatureFlag) GetAllFlagsForEvaluation() (map[string]flag.FlagWithParents, error) {
	if g == nil || g.retrieverManager == nil {
		return nil, errors.New("cache is not initialized")
	}
	return g.retrieverManager.GetAllFlagsForEvaluation()
}

// GetListOfFlagsForEvaluation returns the listed flags present in the cache with their parents.
// If cache hasn't been initialized, an error reporting this is returned.
func (g *GoFeatureFlag) GetListOfFlagsForEvaluation(flagsToEvaluate []string) (map[string]flag.FlagWithParents, error) {
	if g == nil || g.retrieverManager == nil {
		return nil, errors.New("cache is not initialized")
	}
	return g.retrieverManager.GetListOfFlagsForEvaluation(flagsToEvaluate)
}
