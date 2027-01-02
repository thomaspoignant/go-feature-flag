package gcstorageretriever

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"regexp"
	"testing"

	"github.com/fsouza/fake-gcs-server/fakestorage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/testutils"
	"google.golang.org/api/option"
)

func TestRetriever_Retrieve(t *testing.T) {
	ctx := context.Background()

	bucketFiles := map[string]string{
		"testdata/flag-config.yaml": "flag-config.yaml",
	}

	bucketName := "flags"

	type fields struct {
		Bucket string
		Object string
	}
	type storageConfig struct {
		bucket       string
		files        map[string]string
		updatedFiles map[string]string
	}

	tests := []struct {
		name            string
		fields          fields
		storage         storageConfig
		want            string
		wantWhenUpdated string
		wantFromCache   bool
		wantUpdated     bool
		wantErr         bool
	}{
		{
			name: "first bootstrap of cloud storage retriever",
			storage: storageConfig{
				bucket: bucketName,
				files:  bucketFiles,
			},
			fields: fields{
				Bucket: bucketName,
				Object: "flag-config.yaml",
			},
			want: "testdata/flag-config.yaml",
		},
		{
			name: "get content from cache",
			storage: storageConfig{
				bucket: bucketName,
				files:  bucketFiles,
			},
			fields: fields{
				Bucket: bucketName,
				Object: "flag-config.yaml",
			},
			want:          "testdata/flag-config.yaml",
			wantFromCache: true,
		},
		{
			name: "retriever update file when it changes in bucket",
			storage: storageConfig{
				bucket: bucketName,
				files:  bucketFiles,
				updatedFiles: map[string]string{
					"testdata/flag-config-updated.yaml": "flag-config.yaml",
				},
			},
			fields: fields{
				Bucket: bucketName,
				Object: "flag-config.yaml",
			},
			want:            "testdata/flag-config.yaml",
			wantWhenUpdated: "testdata/flag-config-updated.yaml",
			wantUpdated:     true,
		},
		{
			name: "object not found in bucket",
			storage: storageConfig{
				bucket: bucketName,
				files:  bucketFiles,
			},
			fields: fields{
				Bucket: bucketName,
				Object: "fake-flag-config.yaml",
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockedStorage := testutils.NewMockedGCS(t)
			mockedStorage.WithFiles(t, tt.storage.bucket, tt.storage.files)

			retriever := &Retriever{
				Bucket: tt.fields.Bucket,
				Object: tt.fields.Object,
				Options: []option.ClientOption{
					option.WithoutAuthentication(),
					option.WithHTTPClient(mockedStorage.Server.HTTPClient()),
				},
			}

			assertRetrieve := func(want string) {
				gotContent, err := retriever.Retrieve(ctx)
				assert.Equal(
					t,
					tt.wantErr,
					err != nil,
					"retrieve() error = %v, wantErr %v",
					err,
					tt.wantErr,
				)

				if err == nil {
					wantContent, err := os.ReadFile(want)
					require.NoError(t, err)

					assert.Equal(
						t,
						wantContent,
						gotContent,
						"retrieve() got = %v, want %v",
						gotContent,
						wantContent,
					)
				}
			}

			assertRetrieve(tt.want)

			if tt.wantFromCache {
				assertRetrieve(tt.want)
			}

			if tt.wantUpdated {
				mockedStorage.WithFiles(t, tt.storage.bucket, tt.storage.updatedFiles)
				assertRetrieve(tt.wantWhenUpdated)
			}
		})
	}
}

// noMD5Transport drops md5Hash from GCS metadata responses, like GCS does for composite objects.
type noMD5Transport struct{ base http.RoundTripper }

var md5HashField = regexp.MustCompile(`"md5Hash":\s*"[^"]*",?`)

func (n noMD5Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := n.base.RoundTrip(r)
	if err != nil || r.URL.Query().Get("alt") == "media" {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	body = md5HashField.ReplaceAll(body, nil)
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Del("Content-Length")
	return resp, nil
}

func TestRetriever_RetrieveObjectWithoutMD5(t *testing.T) {
	mockedStorage := testutils.NewMockedGCS(t)
	httpClient := mockedStorage.Server.HTTPClient()
	httpClient.Transport = noMD5Transport{base: httpClient.Transport}
	retriever := &Retriever{
		Bucket: "flags",
		Object: "flag-config.yaml",
		Options: []option.ClientOption{
			option.WithoutAuthentication(),
			option.WithHTTPClient(httpClient),
		},
	}

	for _, content := range []string{"version-1", "version-2"} {
		mockedStorage.Server.CreateObject(fakestorage.Object{
			Content:     []byte(content),
			ObjectAttrs: fakestorage.ObjectAttrs{BucketName: "flags", Name: "flag-config.yaml"},
		})
		got, err := retriever.Retrieve(context.Background())
		require.NoError(t, err)
		assert.Equal(t, content, string(got))
	}
}
