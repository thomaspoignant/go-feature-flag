package retrieverconf

import (
	"fmt"
	"net/http"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/err"
	"github.com/thomaspoignant/go-feature-flag/internal/folderloader"
)

var DefaultRetrieverConfig = struct {
	Timeout    time.Duration
	HTTPMethod string
	GitBranch  string
}{
	Timeout:    10 * time.Second,
	HTTPMethod: http.MethodGet,
	GitBranch:  "main",
}

// RetrieverConf contains all the field to configure a retriever
type RetrieverConf struct {
	Kind           RetrieverKind `mapstructure:"kind"             koanf:"kind"`
	RepositorySlug string        `mapstructure:"repositorySlug"   koanf:"repositoryslug"`
	Branch         string        `mapstructure:"branch"           koanf:"branch"`
	Path           string        `mapstructure:"path"             koanf:"path"`
	// Deprecated: Please use AuthToken instead
	GithubToken        string              `mapstructure:"githubToken"   koanf:"githubtoken"`
	URL                string              `mapstructure:"url"           koanf:"url"`
	Timeout            int64               `mapstructure:"timeout"       koanf:"timeout"`
	HTTPMethod         string              `mapstructure:"method"        koanf:"method"`
	HTTPBody           string              `mapstructure:"body"          koanf:"body"`
	HTTPHeaders        map[string][]string `mapstructure:"headers"       koanf:"headers"`
	HTTPClientCertPath string              `mapstructure:"clientCertPath" koanf:"clientcertpath"`
	HTTPClientKeyPath  string              `mapstructure:"clientKeyPath"  koanf:"clientkeypath"`
	HTTPCACertPath     string              `mapstructure:"caCertPath"     koanf:"cacertpath"`
	Bucket             string              `mapstructure:"bucket"        koanf:"bucket"`
	Object             string              `mapstructure:"object"        koanf:"object"`
	Item               string              `mapstructure:"item"          koanf:"item"`
	Prefix             string              `mapstructure:"prefix"        koanf:"prefix"`
	Pattern            string              `mapstructure:"pattern"       koanf:"pattern"`
	Recursive          bool                `mapstructure:"recursive"     koanf:"recursive"`
	PathStyle          bool                `mapstructure:"pathStyle"     koanf:"pathstyle"`
	Namespace          string              `mapstructure:"namespace"     koanf:"namespace"`
	ConfigMap          string              `mapstructure:"configmap"     koanf:"configmap"`
	Key                string              `mapstructure:"key"           koanf:"key"`
	BaseURL            string              `mapstructure:"baseUrl"       koanf:"baseurl"`
	AuthToken          string              `mapstructure:"token"         koanf:"token"` //nolint:gosec // G117

	// URI is used by
	// - the postgresql retriever
	// - the mongodb retriever
	URI string `mapstructure:"uri"  koanf:"uri"`

	// Table is used by
	// - the postgresql retriever
	Table string `mapstructure:"table"  koanf:"table"`

	// Columns is used by
	// - the postgresql retriever (it allows to use custom column names)
	Columns    map[string]string `mapstructure:"columns"        koanf:"columns"`
	Database   string            `mapstructure:"database"       koanf:"database"`
	Collection string            `mapstructure:"collection"     koanf:"collection"`

	// MaxConns, MinConns, MaxConnLifetime and MaxConnIdleTime are
	// optional connection pool settings used by the postgresql retriever.
	// When left unset, the driver defaults are used and behavior is unchanged.
	MaxConns        int    `mapstructure:"maxConns"        koanf:"maxconns"        json:"maxConns,omitempty"`
	MinConns        int    `mapstructure:"minConns"        koanf:"minconns"        json:"minConns,omitempty"`
	MaxConnLifetime string `mapstructure:"maxConnLifetime" koanf:"maxconnlifetime" json:"maxConnLifetime,omitempty"`
	MaxConnIdleTime string `mapstructure:"maxConnIdleTime" koanf:"maxconnidletime" json:"maxConnIdleTime,omitempty"`

	// RedisOptions is the serializable redis configuration that can be used in JSON/YAML files
	RedisOptions *SerializableRedisOptions `mapstructure:"redisOptions"   koanf:"redisOptions"`

	RedisPrefix string `mapstructure:"redisPrefix"    koanf:"redisPrefix"`
	AccountName string `mapstructure:"accountName"    koanf:"accountname"`
	AccountKey  string `mapstructure:"accountKey"     koanf:"accountkey"`
	Container   string `mapstructure:"container"      koanf:"container"`

	// GitHub App authentication fields (GitHub retriever only).
	// Mutually exclusive with token / githubToken.
	// AppID and InstallationID are required; supply the private key either inline
	// (GitHubAppPrivateKey) or as a file path (GitHubAppPrivateKeyFile).
	GitHubAppID          int64 `mapstructure:"githubAppId"             koanf:"githubappid"`
	GitHubInstallationID int64 `mapstructure:"githubInstallationId"    koanf:"githubinstallationid"`
	// nolint:gosec // G117 - these fields hold operator-supplied config, not hardcoded secrets
	GitHubAppPrivateKey     string `mapstructure:"githubAppPrivateKey"     koanf:"githubappprivatekey"`
	GitHubAppPrivateKeyFile string `mapstructure:"githubAppPrivateKeyFile" koanf:"githubappprivatekeyfile"`
}

// IsValid validate the configuration of the retriever
// nolint:gocognit
func (c *RetrieverConf) IsValid() error {
	if err := c.Kind.IsValid(); err != nil {
		return err
	}
	if c.Kind == PostgreSQLRetriever {
		return c.validatePostgreSQLRetriever()
	}
	if c.Kind == GitHubRetriever || c.Kind == GitlabRetriever || c.Kind == BitbucketRetriever {
		return c.validateGitRetriever()
	}
	if c.Kind == S3Retriever {
		if err := c.validateS3Retriever(); err != nil {
			return err
		}
	}
	if c.Kind == HTTPRetriever {
		return c.validateHTTPRetriever()
	}
	if c.Kind == GoogleStorageRetriever && c.Object == "" {
		return err.NewRetrieverConfError("object", string(c.Kind))
	}
	if c.Kind == FileRetriever && c.Path == "" {
		return err.NewRetrieverConfError("path", string(c.Kind))
	}
	if (c.Kind == S3Retriever || c.Kind == GoogleStorageRetriever) && c.Bucket == "" {
		return err.NewRetrieverConfError("bucket", string(c.Kind))
	}
	if c.Kind == KubernetesRetriever {
		return c.validateKubernetesRetriever()
	}
	if c.Kind == MongoDBRetriever {
		return c.validateMongoDBRetriever()
	}
	if c.Kind == RedisRetriever {
		return c.validateRedisRetriever()
	}
	if c.Kind == AzBlobStorageRetriever {
		return c.validateAzBlobStorageRetriever()
	}
	return nil
}

func (c *RetrieverConf) validateHTTPRetriever() error {
	if c.URL == "" {
		return err.NewRetrieverConfError("url", string(c.Kind))
	}
	if c.HTTPClientCertPath != "" && c.HTTPClientKeyPath == "" {
		return err.NewRetrieverConfError("clientKeyPath", string(c.Kind))
	}
	if c.HTTPClientCertPath == "" && c.HTTPClientKeyPath != "" {
		return err.NewRetrieverConfError("clientCertPath", string(c.Kind))
	}
	return nil
}

// validatePostgreSQLRetriever validates the configuration of the postgresql retriever
func (c *RetrieverConf) validatePostgreSQLRetriever() error {
	if c.URI == "" {
		return err.NewRetrieverConfError("uri", string(c.Kind))
	}
	if c.Table == "" {
		return err.NewRetrieverConfError("table", string(c.Kind))
	}
	if c.MaxConns < 0 {
		return fmt.Errorf("invalid retriever configuration, "+
			"\"maxConns\" must not be negative for kind \"%s\"", c.Kind)
	}
	if c.MinConns < 0 {
		return fmt.Errorf("invalid retriever configuration, "+
			"\"minConns\" must not be negative for kind \"%s\"", c.Kind)
	}
	if c.MaxConns > 0 && c.MinConns > c.MaxConns {
		return fmt.Errorf("invalid retriever configuration, "+
			"\"minConns\" must not be greater than \"maxConns\" for kind \"%s\"", c.Kind)
	}
	if c.MaxConnLifetime != "" {
		if _, errParse := time.ParseDuration(c.MaxConnLifetime); errParse != nil {
			return fmt.Errorf("invalid retriever configuration, "+
				"\"maxConnLifetime\" is not a valid duration for kind \"%s\": %w", c.Kind, errParse)
		}
	}
	if c.MaxConnIdleTime != "" {
		if _, errParse := time.ParseDuration(c.MaxConnIdleTime); errParse != nil {
			return fmt.Errorf("invalid retriever configuration, "+
				"\"maxConnIdleTime\" is not a valid duration for kind \"%s\": %w", c.Kind, errParse)
		}
	}
	return nil
}

func (c *RetrieverConf) validateGitRetriever() error {
	if c.RepositorySlug == "" {
		return err.NewRetrieverConfError("repositorySlug", string(c.Kind))
	}
	if c.Path == "" {
		return err.NewRetrieverConfError("path", string(c.Kind))
	}
	if c.Kind == GitHubRetriever {
		return c.validateGitHubAuth()
	}
	return nil
}

// validateGitHubAuth ensures the authentication configuration is consistent.
// A config may use either a static token OR GitHub App credentials, not both.
func (c *RetrieverConf) validateGitHubAuth() error {
	hasToken := c.AuthToken != "" || c.GithubToken != "" //nolint:staticcheck
	hasAppFields := c.GitHubAppID != 0 || c.GitHubInstallationID != 0 ||
		c.GitHubAppPrivateKey != "" || c.GitHubAppPrivateKeyFile != ""

	if hasToken && hasAppFields {
		return fmt.Errorf(
			"invalid retriever: token and GitHub App fields (githubAppId, githubInstallationId, "+
				"githubAppPrivateKey / githubAppPrivateKeyFile) are mutually exclusive for kind %q",
			string(c.Kind),
		)
	}

	if hasAppFields {
		if c.GitHubAppID == 0 {
			return err.NewRetrieverConfError("githubAppId", string(c.Kind))
		}
		if c.GitHubInstallationID == 0 {
			return err.NewRetrieverConfError("githubInstallationId", string(c.Kind))
		}
		if c.GitHubAppPrivateKey == "" && c.GitHubAppPrivateKeyFile == "" {
			return err.NewRetrieverConfError(
				"githubAppPrivateKey or githubAppPrivateKeyFile", string(c.Kind),
			)
		}
	}

	return nil
}

func (c *RetrieverConf) validateKubernetesRetriever() error {
	if c.ConfigMap == "" {
		return err.NewRetrieverConfError("configmap", string(c.Kind))
	}
	if c.Namespace == "" {
		return err.NewRetrieverConfError("namespace", string(c.Kind))
	}
	if c.Key == "" {
		return err.NewRetrieverConfError("key", string(c.Kind))
	}
	return nil
}

func (c *RetrieverConf) validateMongoDBRetriever() error {
	if c.Collection == "" {
		return err.NewRetrieverConfError("collection", string(c.Kind))
	}
	if c.Database == "" {
		return err.NewRetrieverConfError("database", string(c.Kind))
	}
	if c.URI == "" {
		return err.NewRetrieverConfError("uri", string(c.Kind))
	}
	return nil
}

func (c *RetrieverConf) validateRedisRetriever() error {
	if c.RedisOptions == nil {
		return err.NewRetrieverConfError("redisOptions", string(c.Kind))
	}
	if c.RedisOptions.Addr == "" {
		return err.NewRetrieverConfError("redisOptions.addr", string(c.Kind))
	}
	return nil
}

func (c *RetrieverConf) validateAzBlobStorageRetriever() error {
	if c.AccountName == "" {
		return err.NewRetrieverConfError("accountName", string(c.Kind))
	}
	if c.Container == "" {
		return err.NewRetrieverConfError("container", string(c.Kind))
	}
	if c.Object == "" {
		return err.NewRetrieverConfError("object", string(c.Kind))
	}
	return nil
}

// RetrieverKind is an enum containing all accepted Retriever kind
type RetrieverKind string

const (
	HTTPRetriever          RetrieverKind = "http"
	GitHubRetriever        RetrieverKind = "github"
	GitlabRetriever        RetrieverKind = "gitlab"
	S3Retriever            RetrieverKind = "s3"
	FileRetriever          RetrieverKind = "file"
	GoogleStorageRetriever RetrieverKind = "googleStorage"
	KubernetesRetriever    RetrieverKind = "configmap"
	MongoDBRetriever       RetrieverKind = "mongodb"
	RedisRetriever         RetrieverKind = "redis"
	BitbucketRetriever     RetrieverKind = "bitbucket"
	AzBlobStorageRetriever RetrieverKind = "azureBlobStorage"
	PostgreSQLRetriever    RetrieverKind = "postgresql"
)

// IsValid is checking if the value is part of the enum
func (r RetrieverKind) IsValid() error {
	switch r {
	case HTTPRetriever, GitHubRetriever, GitlabRetriever, S3Retriever, RedisRetriever,
		FileRetriever, GoogleStorageRetriever, KubernetesRetriever, MongoDBRetriever,
		BitbucketRetriever, AzBlobStorageRetriever, PostgreSQLRetriever:
		return nil
	}
	return fmt.Errorf("invalid retriever: kind \"%s\" is not supported", r)
}

// validateS3Retriever validates the item/prefix settings (no item means folder mode) of the S3 retriever.
func (c *RetrieverConf) validateS3Retriever() error {
	if err := folderloader.Validate("item", c.Item, c.Prefix, c.Pattern, c.Recursive); err != nil {
		return fmt.Errorf("invalid retriever: %v for kind \"%s\"", err, c.Kind)
	}
	return nil
}
