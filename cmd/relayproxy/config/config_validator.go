package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"github.com/thomaspoignant/go-feature-flag/utils"
	"go.uber.org/zap/zapcore"
)

// IsValid contains all the validation of the configuration.
func (c *Config) IsValid() error {
	if c == nil {
		return fmt.Errorf("empty config")
	}
	if err := validateLogLevel(c.LogLevel); err != nil {
		return err
	}
	if err := validateLogFormat(c.LogFormat); err != nil {
		return err
	}
	if err := c.validateServerConfig(); err != nil {
		return err
	}
	if err := c.OfrepEventStream.IsValid(); err != nil {
		return err
	}
	if err := c.Endpoints.IsValid(); err != nil {
		return err
	}
	if err := c.Guard.IsValid(); err != nil {
		return err
	}
	if c.flagSetMode == flagSetModeLocal && c.Studio.URL != "" {
		return errors.New("flagSets and studio cannot be used together, remove flagSets from your configuration")
	}
	if c.flagSetMode == flagSetModeStudio && c.studioLoadErr != nil {
		return fmt.Errorf("impossible to load the flagSets from studio: %w", c.studioLoadErr)
	}
	if len(c.FlagSets) > 0 {
		return c.validateFlagSets()
	}
	if c.flagSetMode == flagSetModeStudio {
		// An empty list from Studio is valid: the relay proxy serves no flagset (see IsUsingFlagsets).
		return nil
	}
	return c.validateDefaultMode()
}

// validateServerConfig validates the server configuration
func (c *Config) validateServerConfig() error {
	mode := c.ServerMode(nil)
	if mode == ServerModeUnixSocket {
		if c.UnixSocketPath() == "" {
			return errors.New("unixSocketPath must be set when server mode is unixsocket")
		}
	}
	// A number without unit is read as nanoseconds.
	if timeout := c.Server.StreamWriteTimeout; timeout != 0 && timeout < time.Second {
		return fmt.Errorf("server.streamWriteTimeout must be at least 1s (e.g. \"10s\"), got %s", timeout)
	}
	return nil
}

// validateLogFormat validates the log format
func validateLogFormat(logFormat string) error {
	switch strings.ToLower(logFormat) {
	case "json", "logfmt", "":
		return nil
	default:
		return fmt.Errorf("invalid log format %s", logFormat)
	}
}

// validateLogLevel validates the log level
func validateLogLevel(logLevel string) error {
	if logLevel == "" {
		return nil
	}
	if _, err := zapcore.ParseLevel(logLevel); err != nil {
		return err
	}
	return nil
}

// validateDefaultMode validates the default mode
func (c *Config) validateDefaultMode() error {
	if err := validateRetrievers(c.Retriever, c.Retrievers); err != nil {
		return err
	}
	if err := validateExporters(c.Exporter, c.Exporters); err != nil {
		return err
	}
	if err := validateExporterCleanQueueInterval(c.ExporterCleanQueueInterval); err != nil {
		return err
	}
	if err := validateNotifiers(c.Notifiers); err != nil {
		return err
	}
	return validateDisableNotifier(&c.CommonFlagSet)
}

// validateDisableNotifier validates the disableNotifier option
func validateDisableNotifier(c *CommonFlagSet) error {
	_, err := notifier.ResolveDisableMode(c.DisableNotifier, c.DisableNotifierOnInit)
	return err
}

// validateFlagSets validates all configured flagsets
func (c *Config) validateFlagSets() error {
	if len(c.FlagSets) == 0 {
		return fmt.Errorf("no flagsets configured")
	}

	if err := c.ValidateFlagSetNames(); err != nil {
		return err
	}

	// Track API keys to ensure no duplicates across flagsets
	apiKeySet := make(map[string]string) // apiKey -> flagsetName

	for _, flagset := range c.FlagSets {
		// Validate API keys
		if len(flagset.APIKeys) == 0 {
			return fmt.Errorf("flagset %s has no API keys", flagset.Name)
		}

		// Identify duplicate keys by their position so the error is safe to log.
		for i, apiKey := range flagset.APIKeys {
			if existingFlagset, exists := apiKeySet[apiKey]; exists {
				return fmt.Errorf(
					"flagset %s: apiKeys[%d] is already used by flagset %s", flagset.Name, i, existingFlagset)
			}
			apiKeySet[apiKey] = flagset.Name
		}

		// Validate the CommonFlagSet embedded in the flagset
		if err := c.validateFlagSetCommonConfig(&flagset); err != nil {
			return fmt.Errorf("flagset %s: %w", flagset.Name, err)
		}
	}

	return nil
}

// ValidateFlagSetNames checks explicit flag sets before the relay creates any clients.
func (c *Config) ValidateFlagSetNames() error {
	for index, flagset := range c.FlagSets {
		if flagset.Name == utils.DefaultFlagSetName {
			return fmt.Errorf("flagSets[%d]: name %q is reserved for the top-level configuration", index, flagset.Name)
		}
		if strings.TrimSpace(flagset.Name) == "" && flagset.usesPostgreSQL() {
			return fmt.Errorf("flagSets[%d]: PostgreSQL requires a nonblank name matching the flagset column", index)
		}
	}
	return nil
}

func (f *FlagSet) usesPostgreSQL() bool {
	if f.Retriever != nil && f.Retriever.Kind == retrieverconf.PostgreSQLRetriever {
		return true
	}
	return f.Retrievers != nil && slices.ContainsFunc(*f.Retrievers, func(r retrieverconf.RetrieverConf) bool {
		return r.Kind == retrieverconf.PostgreSQLRetriever
	})
}

// validateFlagSetCommonConfig validates the CommonFlagSet configuration for a single flagset
func (c *Config) validateFlagSetCommonConfig(flagset *FlagSet) error {
	if err := validateRetrievers(flagset.Retriever, flagset.Retrievers); err != nil {
		return err
	}

	if err := validateExporters(flagset.Exporter, flagset.Exporters); err != nil {
		return err
	}
	if err := validateExporterCleanQueueInterval(flagset.ExporterCleanQueueInterval); err != nil {
		return err
	}

	// Validate notifiers
	if err := validateNotifiers(flagset.Notifiers); err != nil {
		return err
	}
	return validateDisableNotifier(&flagset.CommonFlagSet)
}

// validateRetrievers validates the retrievers
func validateRetrievers(retriever *retrieverconf.RetrieverConf, retrievers *[]retrieverconf.RetrieverConf) error {
	if retriever == nil && retrievers == nil {
		return fmt.Errorf("no retriever available in the configuration")
	}
	if retriever != nil {
		if err := retriever.IsValid(); err != nil {
			return err
		}
	}

	if retrievers != nil {
		for i, retriever := range *retrievers {
			if err := retriever.IsValid(); err != nil {
				return fmt.Errorf("retriever at index %d validation failed: %w", i, err)
			}
		}
	}
	return nil
}

// validateExporterCleanQueueInterval validates the exporterCleanQueueInterval option
func validateExporterCleanQueueInterval(interval time.Duration) error {
	// A number without unit is read as nanoseconds, and a negative interval panics when the exporter starts.
	if interval != 0 && interval < time.Second {
		return fmt.Errorf("exporterCleanQueueInterval must be at least 1s (e.g. \"1m\"), got %s", interval)
	}
	return nil
}

// validateExporters validates the exporters
func validateExporters(exporter *ExporterConf, exporters *[]ExporterConf) error {
	if exporter != nil {
		if err := exporter.IsValid(); err != nil {
			return err
		}
	}
	if exporters != nil {
		for i, exporter := range *exporters {
			if err := exporter.IsValid(); err != nil {
				return fmt.Errorf("exporter at index %d validation failed: %w", i, err)
			}
		}
	}
	return nil
}

// validateNotifiers validates the notifiers
func validateNotifiers(notifiers []NotifierConf) error {
	if len(notifiers) > 0 {
		for i, notif := range notifiers {
			if err := notif.IsValid(); err != nil {
				return fmt.Errorf("notifier at index %d validation failed: %w", i, err)
			}
		}
	}
	return nil
}
