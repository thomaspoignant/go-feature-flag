package ffclient_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/retriever/fileretriever"
)

func TestParentFlagDependencies(t *testing.T) {
	goff, err := ffclient.New(ffclient.Config{
		PollingInterval: 60 * time.Second,
		LeveledLogger:   slog.Default(),
		Retriever:       &fileretriever.Retriever{Path: "testdata/flag-config-parent-flag.yaml"},
	})
	require.NoError(t, err)
	defer goff.Close()

	evalCtx := ffcontext.NewEvaluationContext("random-key")

	parentFlagRes, err := goff.BoolVariationDetails("parent", evalCtx, false)
	require.NoError(t, err)
	require.False(t, parentFlagRes.Value)
	require.True(t, parentFlagRes.Cacheable)

	childFlagRes, err := goff.BoolVariationDetails("child", evalCtx, false)
	require.NoError(t, err)
	require.False(t, childFlagRes.Value)
	require.False(t, childFlagRes.Cacheable)
}
