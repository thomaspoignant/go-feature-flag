package s3exporterv2

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/exporter"
	"github.com/thomaspoignant/go-feature-flag/testutils"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
)

func TestS3_Export(t *testing.T) {
	hostname, _ := os.Hostname()
	type fields struct {
		Bucket          string
		AwsConfig       *aws.Config
		Format          string
		S3Path          string
		Filename        string
		CsvTemplate     string
		S3ClientOptions []func(*s3.Options)
		Context         context.Context
	}

	tests := []struct {
		name         string
		fields       fields
		events       []exporter.ExportableEvent
		wantErr      bool
		expectedFile string
		expectedName string
	}{
		{
			name: "All default test",
			fields: fields{
				Bucket:  "test",
				Context: context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			expectedFile: "./testdata/all_default.json",
			expectedName: "^/flag-variation-" + hostname + "-[0-9]*\\.json$",
		},
		{
			name: "All default test with nil context",
			fields: fields{
				Bucket:  "test",
				Context: nil,
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			expectedFile: "./testdata/all_default.json",
			expectedName: "^/flag-variation-" + hostname + "-[0-9]*\\.json$",
		},
		{
			name: "With DeprecatedExporterV1 Path",
			fields: fields{
				S3Path:  "random/path",
				Bucket:  "test",
				Context: context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			expectedFile: "./testdata/all_default.json",
			expectedName: "^random/path/flag-variation-" + hostname + "-[0-9]*\\.json$",
		},
		{
			name: "All default CSV",
			fields: fields{
				Format:  "csv",
				Bucket:  "test",
				Context: context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			expectedFile: "./testdata/all_default.csv",
			expectedName: "^/flag-variation-" + hostname + "-[0-9]*\\.csv$",
		},
		{
			name: "Custom CSV",
			fields: fields{
				Format:      "csv",
				CsvTemplate: "{{ .Kind}};{{ .ContextKind}}\n",
				Bucket:      "test",
				Context:     context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			expectedFile: "./testdata/custom_csv_format.csv",
			expectedName: "^/flag-variation-" + hostname + "-[0-9]*\\.csv$",
		},
		{
			name: "Custom FileName",
			fields: fields{
				Format:   "json",
				Filename: "{{ .Format}}-test-{{ .Timestamp}}",
				Bucket:   "test",
				Context:  context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			expectedFile: "./testdata/all_default.json",
			expectedName: "^/json-test-[0-9]*$",
		},
		{
			name: "Invalid format",
			fields: fields{
				Format:  "xxx",
				Bucket:  "test",
				Context: context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			expectedFile: "./testdata/all_default.json",
			expectedName: "^/flag-variation-" + hostname + "-[0-9]*\\.xxx$",
		},
		{
			name: "Empty Bucket",
			fields: fields{
				Format:  "xxx",
				Context: context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			wantErr: true,
		},
		{
			name: "Invalid filename template",
			fields: fields{
				Filename: "{{ .InvalidField}}",
				Bucket:   "test",
				Context:  context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			wantErr: true,
		},
		{
			name: "Invalid csv formatter",
			fields: fields{
				Format:      "csv",
				CsvTemplate: "{{ .Foo}}",
				Context:     context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			wantErr: true,
		},
		{
			name: "With S3 Client Options",
			fields: fields{
				Bucket: "test",
				S3ClientOptions: []func(*s3.Options){
					func(o *s3.Options) {
						o.UseAccelerate = true
					},
				},
				Context: context.TODO(),
			},
			events: []exporter.ExportableEvent{
				exporter.FeatureEvent{
					Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
					Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
				},
			},
			expectedFile: "./testdata/all_default.json",
			expectedName: "^/flag-variation-" + hostname + "-[0-9]*\\.json$",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s3ManagerMock := testutils.S3ManagerV2Mock{}
			f := &Exporter{
				Bucket:          tt.fields.Bucket,
				AwsConfig:       tt.fields.AwsConfig,
				Format:          tt.fields.Format,
				S3Path:          tt.fields.S3Path,
				Filename:        tt.fields.Filename,
				CsvTemplate:     tt.fields.CsvTemplate,
				S3ClientOptions: tt.fields.S3ClientOptions,
				s3Uploader:      &s3ManagerMock,
			}

			// Verify that S3ClientOptions are correctly set on the Exporter
			if tt.fields.S3ClientOptions != nil {
				assert.Equal(
					t,
					tt.fields.S3ClientOptions,
					f.S3ClientOptions,
					"S3ClientOptions should be set correctly on the Exporter",
				)
			}

			err := f.Export(
				tt.fields.Context,
				&fflog.FFLogger{LeveledLogger: slog.Default()},
				tt.events,
			)
			if tt.wantErr {
				require.Error(t, err, "Export should error")
				return
			}

			require.NoError(t, err, "Export should not error")
			assert.Len(
				t,
				s3ManagerMock.S3ManagerMockFileSystem,
				1,
				"we should have 1 file in our mock",
			)
			expectedContent, _ := os.ReadFile(tt.expectedFile)
			for k, v := range s3ManagerMock.S3ManagerMockFileSystem {
				assert.Equal(t, string(expectedContent), v, "invalid file content")
				assert.Regexp(t, tt.expectedName, k, "invalid file name")
			}
		})
	}
}

func Test_errSDK(t *testing.T) {
	f := &Exporter{
		Bucket:    "empty",
		AwsConfig: &aws.Config{},
	}
	err := f.Export(
		context.Background(),
		&fflog.FFLogger{LeveledLogger: slog.Default()},
		[]exporter.ExportableEvent{},
	)
	require.Error(t, err, "Empty AWS config should failed")
}

// TestS3_Export_LogsThroughParameterLogger ensures the exporter logs through the
// logger passed to Export() and not through an always-nil internal field.
// See https://github.com/thomaspoignant/go-feature-flag/issues/5637.
func TestS3_Export_LogsThroughParameterLogger(t *testing.T) {
	var buf bytes.Buffer
	logger := &fflog.FFLogger{
		LeveledLogger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})),
	}

	s3ManagerMock := testutils.S3ManagerV2Mock{}
	f := &Exporter{
		Bucket:     "test",
		s3Uploader: &s3ManagerMock,
	}

	err := f.Export(
		context.TODO(),
		logger,
		[]exporter.ExportableEvent{
			exporter.FeatureEvent{
				Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD", CreationDate: 1617970547, Key: "random-key",
				Variation: "Default", Value: "YO", Default: false, Source: "SERVER",
			},
		},
	)

	require.NoError(t, err, "Export should not error")
	assert.Contains(
		t,
		buf.String(),
		"[S3Exporter] file uploaded.",
		"the upload log line should be emitted through the logger passed to Export()",
	)
}

// TestS3_Export_RemovesTempDir ensures Export() fully removes the temporary
// directory it creates. It guards against the os.Remove -> os.RemoveAll fix:
// os.Remove only deletes empty directories, so with the exported files still
// inside the temp dir would leak on every export cycle.
// See https://github.com/thomaspoignant/go-feature-flag/issues/5636.
func TestS3_Export_RemovesTempDir(t *testing.T) {
	tempPattern := filepath.Join(os.TempDir(), "go_feature_flag_s3_export*")
	before, _ := filepath.Glob(tempPattern)

	f := &Exporter{Bucket: "test", s3Uploader: &testutils.S3ManagerV2Mock{}}
	err := f.Export(
		context.TODO(),
		&fflog.FFLogger{LeveledLogger: slog.Default()},
		[]exporter.ExportableEvent{
			exporter.FeatureEvent{
				Kind: "feature", ContextKind: "anonymousUser", UserKey: "ABCD",
				CreationDate: 1617970547, Key: "random-key", Variation: "Default",
				Value: "YO", Default: false, Source: "SERVER",
			},
		},
	)
	require.NoError(t, err, "Export should not error")

	after, _ := filepath.Glob(tempPattern)
	assert.Len(
		t,
		after,
		len(before),
		"Export() must remove its temp directory (os.RemoveAll)",
	)
}

func TestS3_IsBulk(t *testing.T) {
	exporter := Exporter{}
	assert.True(t, exporter.IsBulk(), "DeprecatedExporterV1 is a bulk exporter")
}
