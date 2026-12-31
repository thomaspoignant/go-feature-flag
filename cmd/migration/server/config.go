package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the configuration of the service.
type Config struct {
	// Listen is the address of the HTTP server, ":1032" by default.
	Listen string `yaml:"listen"`
	// PollingInterval is how often flag files and upstream servers are checked, 1s by default.
	PollingInterval time.Duration       `yaml:"pollingInterval"`
	Environments    []EnvironmentConfig `yaml:"environments"`

	dir string
}

// EnvironmentConfig is an environment of a vendor. It is read from File, or kept in sync with Upstream.
type EnvironmentConfig struct {
	Name   string `yaml:"name"`
	Vendor string `yaml:"vendor"`
	// ServerKeys and ClientKeys are the keys the SDKs already use. ${NAME} is replaced by the environment variable.
	ServerKeys []string `yaml:"serverKeys"`
	ClientKeys []string `yaml:"clientKeys"`
	// SecureMode refuses the client-side SDKs that do not send the hash of their context, for the vendors having it. The
	// application makes the hash with a server key.
	SecureMode bool `yaml:"secureMode"`
	// DecryptionKey encrypts the flags again for the SDKs that decrypt them, when the vendor sent them encrypted.
	DecryptionKey string `yaml:"decryptionKey"`
	// File is a flag file written by the import command.
	File string `yaml:"file"`
	// Upstream is the vendor's own server: the service is then a cache in front of it.
	Upstream *UpstreamConfig `yaml:"upstream"`
}

// UpstreamConfig is the server to stay in sync with.
type UpstreamConfig struct {
	URL   string `yaml:"url"`
	Token string `yaml:"token"`
	// Version of the server, only for Flipt, whose answers depend on it. It is read from the server by default.
	Version string `yaml:"version"`
	// Backup is where the last known flags are saved, to restart while the upstream is down.
	Backup string `yaml:"backup"`
}

// LoadConfig reads a configuration file. Relative paths start from the directory of the file.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the path is given by the operator
	if err != nil {
		return nil, err
	}
	c := &Config{dir: filepath.Dir(path)}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true) // a wrong name would be ignored: with decryptionKey, the flags would be sent in clear
	if err := decoder.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	if err := c.prepare(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	return c, nil
}

//nolint:gocognit // a flat list of checks on each environment
func (c *Config) prepare() error {
	if c.Listen == "" {
		c.Listen = ":1032"
	}
	if c.PollingInterval <= 0 {
		c.PollingInterval = time.Second
	}
	if len(c.Environments) == 0 {
		return errors.New("no environment")
	}
	owners := map[[2]string]string{} // by vendor and key
	for i := range c.Environments {
		e := &c.Environments[i]
		if e.Name == "" || e.Vendor == "" {
			return fmt.Errorf("environment %d: name and vendor are required", i+1)
		}
		if (e.File == "") == (e.Upstream == nil) {
			return fmt.Errorf("environment %q: set either file or upstream", e.Name)
		}
		if len(e.ServerKeys)+len(e.ClientKeys) == 0 {
			return fmt.Errorf("environment %q: no key, no SDK could connect", e.Name)
		}
		for _, keys := range [][]string{e.ServerKeys, e.ClientKeys} {
			for j, k := range keys {
				keys[j] = os.ExpandEnv(k)
				if keys[j] == "" {
					return fmt.Errorf("environment %q: a key is empty, check the environment variables", e.Name)
				}
				o := [2]string{e.Vendor, keys[j]}
				if other, ok := owners[o]; ok {
					return fmt.Errorf("environments %q and %q use the same key", other, e.Name)
				}
				owners[o] = e.Name
			}
		}
		if key := os.ExpandEnv(e.DecryptionKey); key != "" || e.DecryptionKey == "" {
			e.DecryptionKey = key
		} else { // the flags would be sent in clear
			return fmt.Errorf("environment %q: decryptionKey is empty, check that %s is set", e.Name, e.DecryptionKey)
		}
		e.File = c.path(e.File)
		if e.Upstream != nil {
			if e.Upstream.Version != "" && e.Vendor != "flipt" {
				return fmt.Errorf("environment %q: upstream.version is only used for flipt", e.Name)
			}
			e.Upstream.URL = os.ExpandEnv(e.Upstream.URL)
			e.Upstream.Token = os.ExpandEnv(e.Upstream.Token)
			e.Upstream.Backup = c.path(e.Upstream.Backup)
		}
	}
	return nil
}

func (c *Config) path(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.dir, p)
}
