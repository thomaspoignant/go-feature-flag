package service

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/exporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/azureexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/bigqueryexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/fileexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/gcstorageexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/kafkaexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/kinesisexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/logsexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/pubsubexporterv2"
	"github.com/thomaspoignant/go-feature-flag/exporter/redshiftexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/s3exporterv2"
	"github.com/thomaspoignant/go-feature-flag/exporter/sqsexporter"
	"github.com/thomaspoignant/go-feature-flag/exporter/webhookexporter"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"github.com/thomaspoignant/go-feature-flag/notifier/discordnotifier"
	"github.com/thomaspoignant/go-feature-flag/notifier/microsoftteamsnotifier"
	"github.com/thomaspoignant/go-feature-flag/notifier/slacknotifier"
	"github.com/thomaspoignant/go-feature-flag/notifier/webhooknotifier"
	"github.com/thomaspoignant/go-feature-flag/utils"
	"github.com/xitongsys/parquet-go/parquet"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/net/proxy"
)

func Test_initRetrievers(t *testing.T) {
	tests := []struct {
		name       string
		retrievers *[]retrieverconf.RetrieverConf
		wantErr    assert.ErrorAssertionFunc
	}{
		{
			name:    "both retriever and retrievers",
			wantErr: assert.NoError,
			retrievers: &[]retrieverconf.RetrieverConf{
				{
					Kind:           "bitbucket",
					Branch:         "develop",
					RepositorySlug: "gofeatureflag/config-repo",
					Path:           "flags/config.goff.yaml",
					AuthToken:      "XXX_BITBUCKET_TOKEN",
					BaseURL:        "https://api.bitbucket.goff.org",
				},
				{
					Kind:           "bitbucket",
					Branch:         "main",
					RepositorySlug: "gofeatureflag/config-repo",
					Path:           "flags/config.goff.yaml",
					AuthToken:      "XXX_BITBUCKET_TOKEN",
					BaseURL:        "https://api.bitbucket.goff.org",
				},
			},
		},
		{
			name:    "should error with invalid retriever",
			wantErr: assert.Error,
			retrievers: &[]retrieverconf.RetrieverConf{
				{
					Kind:           "bitbucket",
					Branch:         "develop",
					RepositorySlug: "gofeatureflag/config-repo",
					Path:           "flags/config.goff.yaml",
					AuthToken:      "XXX_BITBUCKET_TOKEN",
					BaseURL:        "https://api.bitbucket.goff.org",
				},
				{
					Kind: "unknown",
				},
			},
		},
		{
			name:    "should error with invalid retriever",
			wantErr: assert.Error,
			retrievers: &[]retrieverconf.RetrieverConf{
				{
					Kind: "unknown",
				},
			},
		},
		{
			name:    "only retrievers",
			wantErr: assert.NoError,
			retrievers: &[]retrieverconf.RetrieverConf{
				{
					Kind:           "bitbucket",
					Branch:         "develop",
					RepositorySlug: "gofeatureflag/config-repo",
					Path:           "flags/config.goff.yaml",
					AuthToken:      "XXX_BITBUCKET_TOKEN",
					BaseURL:        "https://api.bitbucket.goff.org",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxyConf := config.FlagSet{
				CommonFlagSet: config.CommonFlagSet{
					Retrievers: tt.retrievers,
				},
			}
			r, err := initRetrievers(&proxyConf)
			tt.wantErr(t, err)
			if r != nil {
				nbRetriever := 0
				if tt.retrievers != nil {
					nbRetriever += len(*tt.retrievers)
				}
				assert.Len(t, r, nbRetriever)
			}
		})
	}
}

func Test_initExporters(t *testing.T) {
	tests := []struct {
		name      string
		exporters *[]config.ExporterConf
		exporter  *config.ExporterConf
		wantErr   assert.ErrorAssertionFunc
	}{
		{
			name:    "both exporter and exporters",
			wantErr: assert.NoError,
			exporters: &[]config.ExporterConf{
				{
					Kind:        "webhook",
					EndpointURL: "https://gofeatureflag.org/webhook-example",
					Secret:      "1234",
				},
				{
					Kind:        "webhook",
					EndpointURL: "https://gofeatureflag.org/webhook-example",
					Secret:      "1234",
				},
			},
		},
		{
			name:    "exporters only",
			wantErr: assert.NoError,
			exporters: &[]config.ExporterConf{
				{
					Kind:        "webhook",
					EndpointURL: "https://gofeatureflag.org/webhook-example",
					Secret:      "1234",
				},
			},
		},
		{
			name:    "invalid exporter",
			wantErr: assert.Error,
			exporters: &[]config.ExporterConf{
				{
					Kind: "invalid",
				},
				{
					Kind:        "webhook",
					EndpointURL: "https://gofeatureflag.org/webhook-example",
					Secret:      "1234",
				},
			},
		},
		{
			name:    "invalid exporters",
			wantErr: assert.Error,
			exporters: &[]config.ExporterConf{
				{

					Kind:        "webhook",
					EndpointURL: "https://gofeatureflag.org/webhook-example",
					Secret:      "1234",
				},
				{
					Kind: "invalid",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxyConf := config.FlagSet{
				CommonFlagSet: config.CommonFlagSet{
					Exporters: tt.exporters,
				},
			}
			r, err := initDataExporters(&proxyConf)
			tt.wantErr(t, err)
			if r != nil {
				nbExp := 0
				if tt.exporters != nil {
					nbExp += len(*tt.exporters)
				}
				if tt.exporter != nil {
					nbExp++
				}
				assert.Len(t, r, nbExp)
			}
		})
	}
}

func Test_initExporter(t *testing.T) {
	tests := []struct {
		name                   string
		conf                   *config.ExporterConf
		want                   ffclient.DataExporter
		wantErr                assert.ErrorAssertionFunc
		wantType               exporter.CommonExporter
		skipCompleteValidation bool
	}{
		{
			name:    "Convert unknown Exporter",
			wantErr: assert.Error,
			conf: &config.ExporterConf{
				Kind: "unknown",
			},
		},
		{
			name:    "Convert WebhookExporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:        "webhook",
				EndpointURL: "https://gofeatureflag.org/webhook-example",
				Secret:      "1234",
			},
			want: ffclient.DataExporter{
				FlushInterval:    config.DefaultExporter.FlushInterval,
				MaxEventInMemory: config.DefaultExporter.MaxEventInMemory,
				Exporter: &webhookexporter.Exporter{
					EndpointURL: "https://gofeatureflag.org/webhook-example",
					Secret:      "1234",
					Meta:        nil,
				},
				ExporterEventType: ffclient.FeatureEventExporter,
			},
			wantType: &webhookexporter.Exporter{},
		},
		{
			name:    "Convert FileExporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:                    "file",
				OutputDir:               "/outputfolder/",
				ParquetCompressionCodec: parquet.CompressionCodec_UNCOMPRESSED.String(),
			},
			want: ffclient.DataExporter{
				FlushInterval:    config.DefaultExporter.FlushInterval,
				MaxEventInMemory: config.DefaultExporter.MaxEventInMemory,
				Exporter: &fileexporter.Exporter{
					Format:                  config.DefaultExporter.Format,
					OutputDir:               "/outputfolder/",
					Filename:                config.DefaultExporter.FileName,
					CsvTemplate:             config.DefaultExporter.CsvFormat,
					ParquetCompressionCodec: parquet.CompressionCodec_UNCOMPRESSED.String(),
				},
				ExporterEventType: ffclient.FeatureEventExporter,
			},
			wantType: &fileexporter.Exporter{},
		},
		{
			name:    "Convert LogExporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind: "log",
			},
			want: ffclient.DataExporter{
				FlushInterval:    config.DefaultExporter.FlushInterval,
				MaxEventInMemory: config.DefaultExporter.MaxEventInMemory,
				Exporter: &logsexporter.Exporter{
					LogFormat: config.DefaultExporter.LogFormat,
				},
				ExporterEventType: ffclient.FeatureEventExporter,
			},
			wantType: &logsexporter.Exporter{},
		},
		{
			name:    "Convert S3Exporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:          "s3",
				Bucket:        "my-bucket",
				Path:          "/my-path/",
				FlushInterval: 10,
			},
			want: ffclient.DataExporter{
				FlushInterval:    10 * time.Millisecond,
				MaxEventInMemory: config.DefaultExporter.MaxEventInMemory,
				Exporter: &s3exporterv2.Exporter{
					Bucket:                  "my-bucket",
					Format:                  config.DefaultExporter.Format,
					S3Path:                  "/my-path/",
					Filename:                config.DefaultExporter.FileName,
					CsvTemplate:             config.DefaultExporter.CsvFormat,
					ParquetCompressionCodec: config.DefaultExporter.ParquetCompressionCodec,
				},
			},
			wantType:               &s3exporterv2.Exporter{},
			skipCompleteValidation: true,
		},
		{
			name:    "Convert SQSExporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:          "sqs",
				QueueURL:      "https://sqs.eu-west-1.amazonaws.com/XXX/test-queue",
				FlushInterval: 10,
			},
			want: ffclient.DataExporter{
				FlushInterval:    10 * time.Millisecond,
				MaxEventInMemory: config.DefaultExporter.MaxEventInMemory,
				Exporter: &sqsexporter.Exporter{
					QueueURL: "https://sqs.eu-west-1.amazonaws.com/XXX/test-queue",
				},
			},
			wantType:               &sqsexporter.Exporter{},
			skipCompleteValidation: true,
		},
		{
			name:    "Convert PubSubExporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:      "pubsub",
				ProjectID: "fake-project-id",
				Topic:     "fake-topic",
			},
			want: ffclient.DataExporter{
				Exporter: &pubsubexporterv2.Exporter{
					ProjectID: "fake-project-id",
					Topic:     "fake-topic",
				},
			},
			wantType:               &pubsubexporterv2.Exporter{},
			skipCompleteValidation: true,
		},
		{
			name:    "Convert BigQueryExporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:      "bigquery",
				ProjectID: "fake-project-id",
				DatasetID: "fake-dataset",
			},
			want: ffclient.DataExporter{
				Exporter: &bigqueryexporter.Exporter{
					ProjectID: "fake-project-id",
					DatasetID: "fake-dataset",
				},
			},
			wantType:               &bigqueryexporter.Exporter{},
			skipCompleteValidation: true,
		},
		{
			name:    "Convert GoogleStorageExporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:             "googleStorage",
				Bucket:           "my-bucket",
				Path:             "/my-path/",
				MaxEventInMemory: 1990,
			},
			want: ffclient.DataExporter{
				FlushInterval:    config.DefaultExporter.FlushInterval,
				MaxEventInMemory: 1990,
				Exporter: &gcstorageexporter.Exporter{
					Bucket:                  "my-bucket",
					Format:                  config.DefaultExporter.Format,
					Path:                    "/my-path/",
					Filename:                config.DefaultExporter.FileName,
					CsvTemplate:             config.DefaultExporter.CsvFormat,
					ParquetCompressionCodec: config.DefaultExporter.ParquetCompressionCodec,
				},
				ExporterEventType: ffclient.FeatureEventExporter,
			},
			wantType: &gcstorageexporter.Exporter{},
		},
		{
			name:    "Convert KafkaExporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:             "kafka",
				MaxEventInMemory: 1990,
				Kafka: kafkaexporter.Settings{
					Topic:     "example-topic",
					Addresses: []string{"addr1", "addr2"},
				},
				ExporterEventType: ffclient.FeatureEventExporter,
			},
			want: ffclient.DataExporter{
				FlushInterval:    config.DefaultExporter.FlushInterval,
				MaxEventInMemory: 1990,
				Exporter: &kafkaexporter.Exporter{
					Format: config.DefaultExporter.Format,
					Settings: kafkaexporter.Settings{
						Topic:     "example-topic",
						Addresses: []string{"addr1", "addr2"},
					},
				},
				ExporterEventType: ffclient.FeatureEventExporter,
			},
			wantType: &kafkaexporter.Exporter{},
		},
		{
			name:    "AWS Kinesis Exporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:       "kinesis",
				StreamName: "my-stream",
			},
			want: ffclient.DataExporter{
				FlushInterval:    10 * time.Millisecond,
				MaxEventInMemory: config.DefaultExporter.MaxEventInMemory,
				Exporter: &kinesisexporter.Exporter{
					Format: config.DefaultExporter.Format,
					Settings: kinesisexporter.NewSettings(
						kinesisexporter.WithStreamArn("my-stream"),
					),
				},
			},
			wantType:               &kinesisexporter.Exporter{},
			skipCompleteValidation: true,
		},
		{
			name:    "Azure Blob Storage Exporter",
			wantErr: assert.NoError,
			conf: &config.ExporterConf{
				Kind:             "azureBlobStorage",
				Container:        "my-container",
				Path:             "/my-path/",
				MaxEventInMemory: 1990,
			},
			want: ffclient.DataExporter{
				FlushInterval:    config.DefaultExporter.FlushInterval,
				MaxEventInMemory: 1990,
				Exporter: &azureexporter.Exporter{
					Container:               "my-container",
					Format:                  config.DefaultExporter.Format,
					Path:                    "/my-path/",
					Filename:                config.DefaultExporter.FileName,
					CsvTemplate:             config.DefaultExporter.CsvFormat,
					ParquetCompressionCodec: config.DefaultExporter.ParquetCompressionCodec,
				},
				ExporterEventType: ffclient.FeatureEventExporter,
			},
			wantType: &azureexporter.Exporter{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := initDataExporter(tt.conf)
			tt.wantErr(t, err)
			assert.IsType(t, tt.wantType, got.Exporter)
			if err == nil && !tt.skipCompleteValidation {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func Test_initExporter_BigQueryCredentialsAndTrackingEventType(t *testing.T) {
	credentials := `{"type":"service_account","project_id":"fake-project-id"}`

	got, err := initDataExporter(&config.ExporterConf{
		Kind:              config.BigQueryExporter,
		ProjectID:         "fake-project-id",
		DatasetID:         "fake-dataset",
		TableName:         "tracking-events",
		GoogleCredentials: credentials,
		AutoMigrate:       true,
		ExporterEventType: ffclient.TrackingEventExporter,
	})

	require.NoError(t, err)
	assert.Equal(t, ffclient.TrackingEventExporter, got.ExporterEventType)
	bigQueryExporter, ok := got.Exporter.(*bigqueryexporter.Exporter)
	assert.True(t, ok)
	assert.Equal(t, "fake-project-id", bigQueryExporter.ProjectID)
	assert.Equal(t, "fake-dataset", bigQueryExporter.DatasetID)
	assert.Equal(t, "tracking-events", bigQueryExporter.TableName)
	assert.Equal(t, []byte(credentials), bigQueryExporter.GoogleCredentials)
	assert.True(t, bigQueryExporter.AutoMigrate)
}

func Test_initExporter_Redshift(t *testing.T) {
	got, err := initDataExporter(&config.ExporterConf{
		Kind:              config.RedshiftExporter,
		WorkgroupName:     "my-workgroup",
		Database:          "analytics",
		SecretArn:         "arn:aws:secretsmanager:us-east-1:123456789012:secret:goff",
		TableName:         "tracking_events",
		AwsRegion:         "eu-west-3",
		AutoMigrate:       true,
		ExporterEventType: ffclient.TrackingEventExporter,
	})

	require.NoError(t, err)
	assert.Equal(t, ffclient.TrackingEventExporter, got.ExporterEventType)
	redshiftExporter, ok := got.Exporter.(*redshiftexporter.Exporter)
	require.True(t, ok)
	assert.Equal(t, "my-workgroup", redshiftExporter.WorkgroupName)
	assert.Empty(t, redshiftExporter.ClusterIdentifier)
	assert.Equal(t, "analytics", redshiftExporter.Database)
	assert.Equal(t, "arn:aws:secretsmanager:us-east-1:123456789012:secret:goff", redshiftExporter.SecretArn)
	assert.Equal(t, "tracking_events", redshiftExporter.TableName)
	assert.True(t, redshiftExporter.AutoMigrate)
	assert.Equal(t, "eu-west-3", redshiftExporter.AwsConfig.Region)
}

func Test_initNotifier(t *testing.T) {
	type args struct {
		c []config.NotifierConf
	}
	tests := []struct {
		name    string
		args    args
		want    []notifier.Notifier
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name: "valid",
			args: args{
				c: []config.NotifierConf{
					{
						Kind:       config.SlackNotifier,
						WebhookURL: "http:xxxx.xxx",
					},
					{
						Kind:        config.WebhookNotifier,
						EndpointURL: "http:yyyy.yyy",
					},
					{
						Kind:       config.MicrosoftTeamsNotifier,
						WebhookURL: "http:zzzz.zzz",
					},
					{
						Kind:       config.DiscordNotifier,
						WebhookURL: "http:aaaa.aaa",
					},
				},
			},
			want: []notifier.Notifier{
				&slacknotifier.Notifier{SlackWebhookURL: "http:xxxx.xxx"},
				&webhooknotifier.Notifier{EndpointURL: "http:yyyy.yyy"},
				&microsoftteamsnotifier.Notifier{MicrosoftTeamsWebhookURL: "http:zzzz.zzz"},
				&discordnotifier.Notifier{DiscordWebhookURL: "http:aaaa.aaa"},
			},
			wantErr: assert.NoError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := initNotifier(tt.args.c)
			if !tt.wantErr(t, err, fmt.Sprintf("initNotifier(%v)", tt.args.c)) {
				return
			}
			assert.Equalf(t, tt.want, got, "initNotifier(%v)", tt.args.c)
		})
	}
}

func TestNewGoFeatureFlagClient_ProxyConfNil(t *testing.T) {
	// Create a logger for testing
	logger := zap.NewNop()

	// Call NewGoFeatureFlagClient with nil proxyConf
	goff, err := NewGoFeatureFlagClient(nil, logger, nil)

	// Assert that the function returns nil and an error
	assert.Nil(t, goff, "Expected GoFeatureFlag client to be nil when proxyConf is nil")
	require.EqualError(
		t,
		err,
		"proxy config is empty",
		"Expected error message to indicate empty proxy config",
	)
}

func Test_newClientConfig_ExporterCleanQueueInterval(t *testing.T) {
	tests := []struct {
		name     string
		interval time.Duration
	}{
		{name: "not set", interval: 0},
		{name: "set", interval: 5 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newClientConfig(&config.FlagSet{
				CommonFlagSet: config.CommonFlagSet{
					Retriever: &retrieverconf.RetrieverConf{
						Kind: "file", Path: "../testdata/config/valid-file.yaml",
					},
					ExporterCleanQueueInterval: tt.interval,
				},
			}, zap.NewNop(), nil)
			require.NoError(t, err)
			assert.Equal(t, tt.interval, got.ExporterCleanQueueInterval)
		})
	}
}

func TestNewGoFeatureFlagClient_InvalidNotifierConfig(t *testing.T) {
	tests := []struct {
		name    string
		config  config.CommonFlagSet
		wantErr string
	}{
		{
			name:    "invalid disable mode",
			config:  config.CommonFlagSet{DisableNotifier: "invalid"},
			wantErr: `invalid disableNotifier "invalid"`,
		},
		{
			name: "unsupported notifier kind",
			config: config.CommonFlagSet{
				Notifiers: []config.NotifierConf{{Kind: "unsupported"}},
			},
			wantErr: `invalid notifier: kind "unsupported" is not supported`,
		},
		{
			name: "unsupported legacy notifier kind",
			config: config.CommonFlagSet{
				FixNotifiers: []config.NotifierConf{{Kind: "unsupported"}}, //nolint:staticcheck // test the deprecated notifier field
			},
			wantErr: `invalid notifier: kind "unsupported" is not supported`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewGoFeatureFlagClient(&config.FlagSet{CommonFlagSet: tt.config}, zap.NewNop(), nil)
			if client != nil {
				t.Cleanup(client.Close)
			}
			require.ErrorContains(t, err, tt.wantErr)
			assert.Nil(t, client)
		})
	}
}

func TestSetKafkaConfig(t *testing.T) {
	t.Run(
		"should have a SCRAMClientGeneratorFunc if SCRAM is enabled and use SCRAM-SHA-512 mechanism",
		func(t *testing.T) {
			settings := kafkaexporter.Settings{
				Topic:     "my-kafka-topic",
				Addresses: []string{"addr1", "addr2"},
				Config: &sarama.Config{
					Net: struct {
						MaxOpenRequests                  int
						DialTimeout                      time.Duration
						ReadTimeout                      time.Duration
						WriteTimeout                     time.Duration
						ResolveCanonicalBootstrapServers bool
						TLS                              struct {
							Enable bool
							Config *tls.Config
						}
						SASL struct {
							Enable                   bool
							Mechanism                sarama.SASLMechanism
							Version                  int16
							Handshake                bool
							AuthIdentity             string
							User                     string
							Password                 string
							SCRAMAuthzID             string
							SCRAMClientGeneratorFunc func() sarama.SCRAMClient
							TokenProvider            sarama.AccessTokenProvider
							GSSAPI                   sarama.GSSAPIConfig
						}
						KeepAlive time.Duration
						LocalAddr net.Addr
						Proxy     struct {
							Enable bool
							Dialer proxy.Dialer
						}
					}{SASL: struct {
						Enable                   bool
						Mechanism                sarama.SASLMechanism
						Version                  int16
						Handshake                bool
						AuthIdentity             string
						User                     string
						Password                 string
						SCRAMAuthzID             string
						SCRAMClientGeneratorFunc func() sarama.SCRAMClient
						TokenProvider            sarama.AccessTokenProvider
						GSSAPI                   sarama.GSSAPIConfig
					}{Enable: true, Mechanism: "SCRAM-SHA-512", User: "TODO", Password: "TODO"}},
				},
			}
			kafkaConfig, err := setKafkaConfig(settings)
			require.NoError(t, err)

			assert.NotNil(t, kafkaConfig.Net.SASL.SCRAMClientGeneratorFunc)
		},
	)

	t.Run(
		"should have a SCRAMClientGeneratorFunc if SCRAM is enabled and use SCRAM-SHA-256 mechanism",
		func(t *testing.T) {
			settings := kafkaexporter.Settings{
				Topic:     "my-kafka-topic",
				Addresses: []string{"addr1", "addr2"},
				Config: &sarama.Config{
					Net: struct {
						MaxOpenRequests                  int
						DialTimeout                      time.Duration
						ReadTimeout                      time.Duration
						WriteTimeout                     time.Duration
						ResolveCanonicalBootstrapServers bool
						TLS                              struct {
							Enable bool
							Config *tls.Config
						}
						SASL struct {
							Enable                   bool
							Mechanism                sarama.SASLMechanism
							Version                  int16
							Handshake                bool
							AuthIdentity             string
							User                     string
							Password                 string
							SCRAMAuthzID             string
							SCRAMClientGeneratorFunc func() sarama.SCRAMClient
							TokenProvider            sarama.AccessTokenProvider
							GSSAPI                   sarama.GSSAPIConfig
						}
						KeepAlive time.Duration
						LocalAddr net.Addr
						Proxy     struct {
							Enable bool
							Dialer proxy.Dialer
						}
					}{SASL: struct {
						Enable                   bool
						Mechanism                sarama.SASLMechanism
						Version                  int16
						Handshake                bool
						AuthIdentity             string
						User                     string
						Password                 string
						SCRAMAuthzID             string
						SCRAMClientGeneratorFunc func() sarama.SCRAMClient
						TokenProvider            sarama.AccessTokenProvider
						GSSAPI                   sarama.GSSAPIConfig
					}{Enable: true, Mechanism: "SCRAM-SHA-256", User: "TODO", Password: "TODO"}},
				},
			}
			kafkaConfig, err := setKafkaConfig(settings)
			require.NoError(t, err)

			assert.NotNil(t, kafkaConfig.Net.SASL.SCRAMClientGeneratorFunc)
		},
	)

	t.Run(
		"should not have a SCRAMClientGeneratorFunc if SCRAM is enabled and use an unknown mechanism",
		func(t *testing.T) {
			settings := kafkaexporter.Settings{
				Topic:     "my-kafka-topic",
				Addresses: []string{"addr1", "addr2"},
				Config: &sarama.Config{
					Net: struct {
						MaxOpenRequests                  int
						DialTimeout                      time.Duration
						ReadTimeout                      time.Duration
						WriteTimeout                     time.Duration
						ResolveCanonicalBootstrapServers bool
						TLS                              struct {
							Enable bool
							Config *tls.Config
						}
						SASL struct {
							Enable                   bool
							Mechanism                sarama.SASLMechanism
							Version                  int16
							Handshake                bool
							AuthIdentity             string
							User                     string
							Password                 string
							SCRAMAuthzID             string
							SCRAMClientGeneratorFunc func() sarama.SCRAMClient
							TokenProvider            sarama.AccessTokenProvider
							GSSAPI                   sarama.GSSAPIConfig
						}
						KeepAlive time.Duration
						LocalAddr net.Addr
						Proxy     struct {
							Enable bool
							Dialer proxy.Dialer
						}
					}{SASL: struct {
						Enable                   bool
						Mechanism                sarama.SASLMechanism
						Version                  int16
						Handshake                bool
						AuthIdentity             string
						User                     string
						Password                 string
						SCRAMAuthzID             string
						SCRAMClientGeneratorFunc func() sarama.SCRAMClient
						TokenProvider            sarama.AccessTokenProvider
						GSSAPI                   sarama.GSSAPIConfig
					}{Enable: true, Mechanism: "UNKNONW-MECHANISM", User: "TODO", Password: "TODO"}},
				},
			}
			kafkaConfig, err := setKafkaConfig(settings)
			require.NoError(t, err)
			assert.Nil(t, kafkaConfig.Net.SASL.SCRAMClientGeneratorFunc)
		},
	)

	t.Run("should return a valid sarama.Config if settings are nil", func(t *testing.T) {
		settings := kafkaexporter.Settings{
			Topic:     "my-kafka-topic",
			Addresses: []string{"addr1", "addr2"},
			Config: &sarama.Config{
				Version: sarama.V2_1_0_0,
			},
		}
		// We expect am error because the settings are nil
		require.Error(t, settings.Config.Validate())

		kafkaConfig, err := setKafkaConfig(settings)
		require.NoError(t, err)

		// after calling setKafkaConfig, the settings should be valid because they are merged with the default config.
		require.NoError(t, kafkaConfig.Config.Validate())
	})

	t.Run("should return a valid sarama.Config with specific settings set and value should be"+
		" merged with default kafka config", func(t *testing.T) {
		settings := kafkaexporter.Settings{
			Topic:     "my-kafka-topic",
			Addresses: []string{"addr1", "addr2"},
			Config: &sarama.Config{
				Net: struct {
					MaxOpenRequests                  int
					DialTimeout                      time.Duration
					ReadTimeout                      time.Duration
					WriteTimeout                     time.Duration
					ResolveCanonicalBootstrapServers bool
					TLS                              struct {
						Enable bool
						Config *tls.Config
					}
					SASL struct {
						Enable                   bool
						Mechanism                sarama.SASLMechanism
						Version                  int16
						Handshake                bool
						AuthIdentity             string
						User                     string
						Password                 string
						SCRAMAuthzID             string
						SCRAMClientGeneratorFunc func() sarama.SCRAMClient
						TokenProvider            sarama.AccessTokenProvider
						GSSAPI                   sarama.GSSAPIConfig
					}
					KeepAlive time.Duration
					LocalAddr net.Addr
					Proxy     struct {
						Enable bool
						Dialer proxy.Dialer
					}
				}{SASL: struct {
					Enable                   bool
					Mechanism                sarama.SASLMechanism
					Version                  int16
					Handshake                bool
					AuthIdentity             string
					User                     string
					Password                 string
					SCRAMAuthzID             string
					SCRAMClientGeneratorFunc func() sarama.SCRAMClient
					TokenProvider            sarama.AccessTokenProvider
					GSSAPI                   sarama.GSSAPIConfig
				}{Enable: true, Mechanism: "SCRAM-SHA-512", User: "TODO", Password: "TODO"}},
			},
		}
		// We expect am error because the settings are nil
		require.Error(t, settings.Config.Validate())

		kafkaConfig, err := setKafkaConfig(settings)
		require.NoError(t, err)

		// after calling setKafkaConfig, the settings should be valid because they are merged with the default config.
		require.NoError(t, kafkaConfig.Config.Validate())
		assert.True(t, settings.Config.Net.SASL.Enable)
		assert.Equal(t, "TODO", settings.Config.Net.SASL.User)
		assert.Equal(t, "TODO", settings.Config.Net.SASL.Password)
	})

	t.Run("should return a nil config", func(t *testing.T) {
		settings := kafkaexporter.Settings{
			Topic:     "my-kafka-topic",
			Addresses: []string{"addr1", "addr2"},
		}
		kafkaConfig, err := setKafkaConfig(settings)
		require.NoError(t, err)
		assert.Nil(t, kafkaConfig.Config)
	})

	t.Run("should return a config usable by a sync producer if a custom config is set", func(t *testing.T) {
		settings := kafkaexporter.Settings{
			Topic:     "my-kafka-topic",
			Addresses: []string{"addr1", "addr2"},
			Config: &sarama.Config{
				Version: sarama.V2_1_0_0,
			},
		}
		kafkaConfig, err := setKafkaConfig(settings)
		require.NoError(t, err)

		// the kafka exporter is using a sarama.SyncProducer, and it refuses to start if one of those is false.
		assert.True(t, kafkaConfig.Producer.Return.Errors)
		assert.True(t, kafkaConfig.Producer.Return.Successes)
	})
}

func Test_initLeveledLogger_FlagsetAttribute(t *testing.T) {
	t.Run("verify flagset attribute logic", func(t *testing.T) {
		// Test the logic directly by checking the conditions
		tests := []struct {
			name          string
			flagsetName   string
			shouldAddAttr bool
		}{
			{
				name:          "default flagset name should not add attribute",
				flagsetName:   utils.DefaultFlagSetName,
				shouldAddAttr: false,
			},
			{
				name:          "empty flagset name should not add attribute",
				flagsetName:   "",
				shouldAddAttr: false,
			},
			{
				name:          "custom flagset name should add attribute",
				flagsetName:   "my-custom-flagset",
				shouldAddAttr: true,
			},
			{
				name:          "another custom flagset name should add attribute",
				flagsetName:   "production-flags",
				shouldAddAttr: true,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				flagset := &config.FlagSet{
					Name: tt.flagsetName,
				}
				// Create a buffer to capture log output
				var logBuffer bytes.Buffer

				// Create a zap logger that writes to our buffer
				encoderCfg := zap.NewProductionEncoderConfig()
				encoderCfg.TimeKey = ""
				encoderCfg.LevelKey = ""
				encoderCfg.CallerKey = ""
				core := zapcore.NewCore(
					zapcore.NewJSONEncoder(encoderCfg),
					zapcore.AddSync(&logBuffer),
					zapcore.InfoLevel,
				)
				zapLogger := zap.New(core)

				slogLogger := initLeveledLogger(flagset, zapLogger)
				assert.NotNil(t, slogLogger, "initLeveledLogger should return a non-nil logger")

				slogLogger.Info("test message")
				_ = zapLogger.Sync()
				logOutput := logBuffer.String()

				if tt.shouldAddAttr {
					assert.Contains(t, logOutput, `"flagset"`, "log output should contain flagset attribute")
					assert.Contains(t, logOutput, tt.flagsetName, "log output should contain the flagset name")
				} else {
					assert.NotContains(t, logOutput, `"flagset"`, "log output should not contain flagset attribute for default flagset")
				}
			})
		}
	})
}

type countingNotifier struct{ calls atomic.Int32 }

func (n *countingNotifier) Notify(notifier.DiffCache) error {
	n.calls.Add(1)
	return nil
}

func TestNewGoFeatureFlagClient_DisableNotifierAlwaysKeepsInjectedNotifiers(t *testing.T) {
	tests := []struct {
		name        string
		mode        notifier.DisableMode
		wantWebhook bool
	}{
		{name: "never", mode: notifier.DisableNever, wantWebhook: true},
		{name: "always", mode: notifier.DisableAlways, wantWebhook: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var webhookCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				webhookCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			flagFile := filepath.Join(t.TempDir(), "flags.yaml")
			require.NoError(t, os.WriteFile(flagFile, []byte(
				"flag1:\n  variations:\n    a: true\n    b: false\n  defaultRule:\n    variation: a\n"), 0o600))

			injected := &countingNotifier{}
			goff, err := NewGoFeatureFlagClient(&config.FlagSet{
				CommonFlagSet: config.CommonFlagSet{
					PollingInterval: 1000,
					DisableNotifier: tt.mode,
					Notifiers:       []config.NotifierConf{{Kind: config.WebhookNotifier, EndpointURL: srv.URL}},
					Retrievers: &[]retrieverconf.RetrieverConf{
						{Kind: "file", Path: flagFile},
					},
				},
			}, zap.NewNop(), []notifier.Notifier{injected})
			require.NoError(t, err)
			defer goff.Close()

			assert.Eventually(t, func() bool { return injected.calls.Load() > 0 },
				3*time.Second, 20*time.Millisecond)
			if tt.wantWebhook {
				assert.Eventually(t, func() bool { return webhookCalls.Load() > 0 },
					3*time.Second, 20*time.Millisecond)
			} else {
				time.Sleep(300 * time.Millisecond)
				assert.Zero(t, webhookCalls.Load())
			}
		})
	}
}

func TestNewGoFeatureFlagClient_DeprecatedEnvironment(t *testing.T) {
	tests := []struct {
		name         string
		environment  string
		nilLogger    bool
		wantWarnings int
	}{
		{name: "environment set logs a deprecation warning", environment: "production", wantWarnings: 1},
		{name: "environment not set does not log", environment: "", wantWarnings: 0},
		{name: "environment set with a nil logger still initializes the client", environment: "production", nilLogger: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs, logs := observer.New(zap.WarnLevel)
			var logger *zap.Logger
			if !tt.nilLogger {
				logger = zap.New(obs)
			}
			goff, err := NewGoFeatureFlagClient(&config.FlagSet{
				CommonFlagSet: config.CommonFlagSet{
					PollingInterval: 1000,
					Retrievers: &[]retrieverconf.RetrieverConf{
						{Kind: "file", Path: "../../../testdata/flag-config.yaml"},
					},
					Environment: tt.environment,
				},
			}, logger, nil)
			require.NoError(t, err)
			require.NotNil(t, goff)
			defer goff.Close()
			if !tt.nilLogger {
				assert.Equal(t, tt.wantWarnings, logs.FilterMessageSnippet("`environment` is deprecated").Len())
			}
		})
	}
}
