package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"k8s.io/client-go/rest"
)

func TestNew(t *testing.T) {
	t.Setenv("STORAGE_EMULATOR_HOST", "localhost:1")
	t.Setenv("AWS_REGION", "eu-west-1")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for name, tt := range map[string]struct {
		conf    retrieverconf.RetrieverConf
		want    any
		wantErr error
		message string
	}{
		"file":      {conf: retrieverconf.RetrieverConf{Kind: "file", Path: "flags.yaml"}, want: &File{}},
		"s3":        {conf: retrieverconf.RetrieverConf{Kind: "s3", Bucket: "b", Item: "flags.yaml"}, want: &s3Store{}},
		"s3 folder": {conf: retrieverconf.RetrieverConf{Kind: "s3", Bucket: "b", Prefix: "flags/"}, wantErr: ErrReadOnly, message: "item"},
		"gcs":       {conf: retrieverconf.RetrieverConf{Kind: "googleStorage", Bucket: "b", Object: "o"}, want: &gcsStore{}},
		"github": {conf: retrieverconf.RetrieverConf{Kind: "github", RepositorySlug: "a/b", Path: "flags.yaml", Timeout: 100},
			want: &githubStore{}},
		"configmap": {conf: retrieverconf.RetrieverConf{Kind: "configmap", Namespace: "n", ConfigMap: "c", Key: "k"},
			wantErr: rest.ErrNotInCluster},
		"http":    {conf: retrieverconf.RetrieverConf{Kind: "http", URL: "http://x"}, wantErr: ErrReadOnly, message: "read-only"},
		"gitlab":  {conf: retrieverconf.RetrieverConf{Kind: "gitlab", RepositorySlug: "a/b", Path: "f"}, wantErr: ErrReadOnly, message: `"gitlab" is not supported`},
		"invalid": {conf: retrieverconf.RetrieverConf{Kind: "file"}, message: "path"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := New(tt.conf)
			if tt.want != nil {
				require.NoError(t, err)
				assert.IsType(t, tt.want, got)
				return
			}
			assert.Nil(t, got)
			require.ErrorContains(t, err, tt.message)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}
		})
	}
}
