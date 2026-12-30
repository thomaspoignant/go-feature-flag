package ffclient_test

import (
	"encoding/json"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/exporter/fileexporter"
	"github.com/thomaspoignant/go-feature-flag/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/retriever/fileretriever"
)

// compareJSONWithTimestampHandling compares expected and actual JSON while handling timestamp fields properly
// to avoid flaky tests due to timing differences
func compareJSONWithTimestampHandling(t *testing.T, expectedFilePath string, actualJSON []byte) {
	t.Helper()

	expected, err := os.ReadFile(expectedFilePath)
	assert.NoError(t, err, "Failed to read expected JSON file")

	var expectedFlags map[string]any
	err = json.Unmarshal(expected, &expectedFlags)
	assert.NoError(t, err, "Failed to unmarshal expected JSON")

	var actualFlags map[string]any
	err = json.Unmarshal(actualJSON, &actualFlags)
	assert.NoError(t, err, "Failed to unmarshal actual JSON")

	// Handle cases where there might not be a "flags" field (e.g., offline, module_not_init)
	expectedFlagData, hasExpectedFlags := expectedFlags["flags"].(map[string]any)
	actualFlagData, hasActualFlags := actualFlags["flags"].(map[string]any)

	// Only proceed with timestamp validation if both have flags
	if hasExpectedFlags && hasActualFlags {
		// Compare structure without timestamps first
		for flagName, expectedFlag := range expectedFlagData {
			actualFlag, exists := actualFlagData[flagName]
			require.True(t, exists, "Flag %s should exist in actual results", flagName)

			expectedFlagObj, ok := expectedFlag.(map[string]any)
			require.True(t, ok, "expected flag %s should be a map", flagName)

			actualFlagObj, ok := actualFlag.(map[string]any)
			require.True(t, ok, "actual flag %s should be a map", flagName)

			// Verify timestamp exists and is reasonable
			require.Contains(t, actualFlagObj, "timestamp", "timestamp should exist in flag %s", flagName)
			actualTimestamp, ok := actualFlagObj["timestamp"].(float64)
			require.True(t, ok, "timestamp should be a number for flag %s", flagName)
			require.NotEqual(t, 0, actualTimestamp, "timestamp should not be zero for flag %s", flagName)

			// Timestamp should be recent (within a small delta of the current time)
			assert.InDelta(t, float64(time.Now().Unix()), actualTimestamp, 5.0, "timestamp should be recent for flag %s", flagName)

			// Normalize timestamps to compare structure
			expectedFlagObj["timestamp"] = actualFlagObj["timestamp"]
		}
	}

	// Now compare the full JSON structures
	expectedJSON, err := json.Marshal(expectedFlags)
	assert.NoError(t, err, "Failed to marshal normalized expected JSON")
	assert.JSONEq(t, string(expectedJSON), string(actualJSON), "JSON structures should match after timestamp normalization")
}

func TestAllFlagsState(t *testing.T) {
	tests := []struct {
		name       string
		config     ffclient.Config
		valid      bool
		jsonOutput string
		initModule bool
	}{
		{
			name: "Valid multiple types",
			config: ffclient.Config{
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/all_flags/config_flag/flag-config-all-flags.yaml",
				},
				LeveledLogger: slog.Default(),
			},
			valid:      true,
			jsonOutput: "./testdata/ffclient/all_flags/marshal_json/valid_multiple_types.json",
			initModule: true,
		},
		{
			name: "module not init",
			config: ffclient.Config{
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/all_flags/config_flag/flag-config-all-flags.yaml",
				},
			},
			valid:      false,
			jsonOutput: "./testdata/ffclient/all_flags/marshal_json/module_not_init.json",
			initModule: false,
		},
		{
			name: "offline",
			config: ffclient.Config{
				Offline: true,
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/all_flags/config_flag/flag-config-all-flags.yaml",
				},
			},
			valid:      true,
			jsonOutput: "./testdata/ffclient/all_flags/marshal_json/offline.json",
			initModule: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exportDir, _ := os.MkdirTemp("", "export")
			tt.config.DataExporter = ffclient.DataExporter{
				FlushInterval:    1000,
				MaxEventInMemory: 1,
				Exporter:         &fileexporter.Exporter{OutputDir: exportDir},
			}

			var goff *ffclient.GoFeatureFlag
			var err error
			if tt.initModule {
				goff, err = ffclient.New(tt.config)
				assert.NoError(t, err)
				defer goff.Close()
			} else {
				// we close directly so we can test with module not init
				goff, _ = ffclient.New(tt.config)
				goff.Close()
			}

			user := ffcontext.NewEvaluationContext("random-key")
			allFlagsState := goff.AllFlagsState(user)
			assert.Equal(t, tt.valid, allFlagsState.IsValid())

			// Compare JSON output with proper timestamp handling
			marshaled, err := allFlagsState.MarshalJSON()
			assert.NoError(t, err)
			compareJSONWithTimestampHandling(t, tt.jsonOutput, marshaled)

			// no data exported
			files, _ := os.ReadDir(exportDir)
			assert.Equal(t, 0, len(files))
		})
	}
}

func TestGetFlagStates(t *testing.T) {
	tests := []struct {
		name              string
		config            ffclient.Config
		valid             bool
		jsonOutput        string
		initModule        bool
		evaluationContext ffcontext.EvaluationContext
	}{
		{
			name: "Valid multiple flags",
			config: ffclient.Config{
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/get_flagstates/config_flag/flag-config-all-flags.yaml",
				},
			},
			valid:      true,
			jsonOutput: "./testdata/ffclient/get_flagstates/marshal_json/valid_flag1_flag4.json",
			initModule: true,
			evaluationContext: ffcontext.NewEvaluationContextBuilder("123").
				AddCustom("gofeatureflag", map[string]any{
					"flagList": []string{"test-flag1", "test-flag4"},
				}).
				Build(),
		},
		{
			name: "empty list of flags in context",
			config: ffclient.Config{
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/get_flagstates/config_flag/flag-config-all-flags.yaml",
				},
			},
			valid:      true,
			jsonOutput: "./testdata/ffclient/get_flagstates/marshal_json/all_flags.json",
			initModule: true,
			evaluationContext: ffcontext.NewEvaluationContextBuilder("123").
				AddCustom("gofeatureflag", map[string]any{
					"flagList": []string{},
				}).
				Build(),
		},
		{
			name: "no field in context context",
			config: ffclient.Config{
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/get_flagstates/config_flag/flag-config-all-flags.yaml",
				},
			},
			valid:             true,
			jsonOutput:        "./testdata/ffclient/get_flagstates/marshal_json/all_flags.json",
			initModule:        true,
			evaluationContext: ffcontext.NewEvaluationContextBuilder("123").Build(),
		},
		{
			name: "offline",
			config: ffclient.Config{
				Offline: true,
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/all_flags/config_flag/flag-config-all-flags.yaml",
				},
			},
			valid:      true,
			jsonOutput: "./testdata/ffclient/all_flags/marshal_json/offline.json",
			initModule: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// init logger
			exportDir, _ := os.MkdirTemp("", "export")
			tt.config.DataExporter = ffclient.DataExporter{
				FlushInterval:    1000,
				MaxEventInMemory: 1,
				Exporter:         &fileexporter.Exporter{OutputDir: exportDir},
			}

			var goff *ffclient.GoFeatureFlag
			var err error
			if tt.initModule {
				goff, err = ffclient.New(tt.config)
				assert.NoError(t, err)
				defer goff.Close()
			} else {
				// we close directly so we can test with module not init
				goff, _ = ffclient.New(tt.config)
				goff.Close()
			}

			allFlagsState := goff.GetFlagStates(
				tt.evaluationContext,
				tt.evaluationContext.ExtractGOFFProtectedFields().FlagList,
			)
			assert.Equal(t, tt.valid, allFlagsState.IsValid())

			// Compare JSON output with proper timestamp handling
			marshaled, err := allFlagsState.MarshalJSON()
			assert.NoError(t, err)
			compareJSONWithTimestampHandling(t, tt.jsonOutput, marshaled)

			// no data exported
			files, _ := os.ReadDir(exportDir)
			assert.Equal(t, 0, len(files))
		})
	}
}

func TestAllFlagsFromCache(t *testing.T) {
	tests := []struct {
		name       string
		config     ffclient.Config
		initModule bool
		numberFlag int
		err        assert.ErrorAssertionFunc
	}{
		{
			name: "Valid multiple types",
			config: ffclient.Config{
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/all_flags/config_flag/flag-config-all-flags.yaml",
				},
			},
			initModule: true,
			numberFlag: 7,
			err:        assert.NoError,
		},
		{
			name: "module not init",
			config: ffclient.Config{
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/all_flags/config_flag/flag-config-all-flags.yaml",
				},
			},
			initModule: false,
			err:        assert.NoError,
		},
		{
			name: "offline",
			config: ffclient.Config{
				Offline: true,
				Retriever: &fileretriever.Retriever{
					Path: "./testdata/ffclient/all_flags/config_flag/flag-config-all-flags.yaml",
				},
			},
			initModule: true,
			err:        assert.Error,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var goff *ffclient.GoFeatureFlag
			var err error
			if tt.initModule {
				goff, err = ffclient.New(tt.config)
				assert.NoError(t, err)
				defer goff.Close()

				flags, err := goff.GetFlagDefinitions()
				tt.err(t, err)
				assert.Len(t, flags, tt.numberFlag)
			} else {
				// we close directly so we can test with module not init
				goff, _ = ffclient.New(tt.config)
				goff.Close()

				_, err := goff.GetFlagDefinitions()
				assert.Error(t, err)
			}
		})
	}
}

func TestDefaultClientFlagLookups(t *testing.T) {
	require.NoError(t, ffclient.Init(ffclient.Config{
		Retriever: &fileretriever.Retriever{Path: "testdata/flag-config-parent-flag.yaml"},
	}))
	t.Cleanup(ffclient.Close)

	definitions, err := ffclient.GetFlagDefinitions()
	require.NoError(t, err)
	require.Contains(t, definitions, "parent")
	require.Contains(t, definitions, "child")

	legacy, err := ffclient.GetFlagsFromCache()
	require.NoError(t, err)
	assert.Equal(t, definitions, legacy)

	legacyWithContext, err := ffclient.GetFlagsFromCacheWithContext(t.Context())
	require.NoError(t, err)
	assert.Equal(t, definitions, legacyWithContext)

	all, err := ffclient.GetAllFlagsForEvaluation()
	require.NoError(t, err)
	assert.Equal(t, definitions["child"], all["child"].Flag)
	assert.Equal(t, definitions["parent"], all["child"].Parents["parent"])
}

func TestOfflineClientFlagLookups(t *testing.T) {
	client, err := ffclient.New(ffclient.Config{Offline: true})
	require.NoError(t, err)
	t.Cleanup(client.Close)

	all, err := client.GetAllFlagsForEvaluation()
	assert.Error(t, err)
	assert.Nil(t, all)

	filtered, err := client.GetListOfFlagsForEvaluation([]string{"child"})
	assert.Error(t, err)
	assert.Nil(t, filtered)
}

func TestFlagDefinitionsAndEvaluationAPIs(t *testing.T) {
	goff, err := ffclient.New(ffclient.Config{
		Retriever: &fileretriever.Retriever{
			Path: "./testdata/flag-config-parent-flag.yaml",
		},
	})
	require.NoError(t, err)
	defer goff.Close()

	definitions, err := goff.GetFlagDefinitions()
	require.NoError(t, err)
	assert.Len(t, definitions, 2)
	assert.Contains(t, definitions, "parent")
	assert.Contains(t, definitions, "child")

	deprecatedDefinitions, err := goff.GetFlagsFromCache()
	require.NoError(t, err)
	assert.Equal(t, definitions, deprecatedDefinitions)

	deprecatedWithContext, err := goff.GetFlagsFromCacheWithContext(t.Context())
	require.NoError(t, err)
	assert.Equal(t, definitions, deprecatedWithContext)

	evaluationFlags, err := goff.GetAllFlagsForEvaluation()
	require.NoError(t, err)
	assert.Len(t, evaluationFlags, 2)
	assert.Nil(t, evaluationFlags["parent"].Parents)
	require.Contains(t, evaluationFlags["child"].Parents, "parent")
	assert.Equal(t, evaluationFlags["parent"].Flag, evaluationFlags["child"].Parents["parent"])

	filtered, err := goff.GetListOfFlagsForEvaluation([]string{"child"})
	require.NoError(t, err)
	assert.Equal(t, map[string]flag.FlagWithParents{"child": evaluationFlags["child"]}, filtered)

	ctx := ffcontext.NewEvaluationContext("user-1")
	child, err := goff.BoolVariationDetails("child", ctx, true)
	require.NoError(t, err)
	assert.True(t, child.Value)
	assert.Equal(t, flag.VariationSDKDefault, child.VariationType)
	assert.Equal(t, flag.ReasonDisabled, child.Reason)

	states := goff.AllFlagsState(ctx)
	childState := states.GetFlags()["child"]
	assert.Nil(t, childState.Value)
	assert.Equal(t, flag.ReasonDisabled, childState.Reason)
	assert.Equal(t, flag.DependencyReasonVariationNotMet, childState.Metadata["unmetDependsOnReason"])

	filteredStates := goff.GetFlagStates(ctx, []string{"child"})
	require.Len(t, filteredStates.GetFlags(), 1)
	filteredChild := filteredStates.GetFlags()["child"]
	assert.Nil(t, filteredChild.Value)
	assert.Equal(t, childState.Reason, filteredChild.Reason)
	assert.Equal(t, childState.Metadata, filteredChild.Metadata)
}
