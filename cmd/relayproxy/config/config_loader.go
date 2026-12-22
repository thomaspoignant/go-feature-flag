package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/knadh/koanf/parsers/json"
	"github.com/knadh/koanf/parsers/toml"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/posflag"
	"github.com/knadh/koanf/v2"
	"github.com/spf13/pflag"
	"github.com/thomaspoignant/go-feature-flag/utils"
	httpprovider "github.com/thomaspoignant/koanf-http-provider"
	"go.uber.org/zap"
)

type ConfigLoader struct {
	// input parameters
	cmdLineFlagSet *pflag.FlagSet
	log            *zap.Logger
	version        string
	watchChanges   bool

	// internal state
	k              *koanf.Koanf
	fileWatchMu    sync.Mutex
	fileWatcher    *file.File
	configFilePath string // stored config file path for reload
	fileLoadErr    error

	// flagSets loaded from studio.url, the provider and its parser are reused on reload
	studioProvider *httpprovider.HTTP
	studioParser   koanf.Parser
	studioFlagSets []FlagSet
	studioLoadErr  error

	// callbacks to be called when the configuration changes
	callbacks []func(newConfig *Config)

	// callbacksMutex is used to protect the callbacks slice
	callbacksMutex sync.RWMutex

	// channel-based event processing for file watcher
	// Using a buffered channel of size 1 coalesces multiple rapid events into one
	eventChan chan struct{} // receives file change events
	stopChan  chan struct{} // signals the event processor goroutine to stop
	stopOnce  sync.Once     // ensures stopChan is only closed once
}

// NewConfigLoader creates a new ConfigLoader.
func NewConfigLoader(
	cmdLineFlagSet *pflag.FlagSet, log *zap.Logger, version string, watchChanges bool) *ConfigLoader {
	configLoader := ConfigLoader{
		cmdLineFlagSet: cmdLineFlagSet,
		log:            log,
		version:        version,
		watchChanges:   watchChanges,
		k:              koanf.New("."),
	}

	// Initialize channels only if we're watching for changes
	if watchChanges {
		configLoader.eventChan = make(chan struct{}, 1) // buffered to avoid blocking
		configLoader.stopChan = make(chan struct{})
	}

	// load the configuration from the command line, the configuration file, the environment variables and the version
	configLoader.loadConfig()

	// start watching for changes
	if watchChanges && configLoader.fileLoadErr == nil {
		configLoader.startWatchChanges()
	}
	return &configLoader
}

// loadConfig loads the configuration from
// - the command line
// - the configuration file
// - the environment variables
// - the flagSets from Studio
func (c *ConfigLoader) loadConfig() {
	_ = c.k.Load(confmap.Provider(map[string]any{
		"fileFormat":      "yaml",
		"pollingInterval": 60000,
		"logLevel":        DefaultLogLevel,
	}, "."), nil)

	c.loadPosflag(c.cmdLineFlagSet)
	if c.fileLoadErr = c.loadConfigFile(); c.fileLoadErr != nil {
		// Studio polling may already have accepted the update. Retry it on the next poll.
		if c.studioProvider != nil {
			c.studioProvider.Invalidate()
		}
		return
	}
	c.loadEnvVariables()
	c.loadStudioFlagSets()
	_ = c.k.Set("version", c.version)
}

// AddConfigChangeCallback adds a callback to be called when the configuration changes
func (c *ConfigLoader) AddConfigChangeCallback(callback func(newConfig *Config)) {
	c.callbacksMutex.Lock()
	defer c.callbacksMutex.Unlock()
	c.callbacks = append(c.callbacks, callback)
}

// startWatchChanges starts watching for changes in the configuration file and Studio
func (c *ConfigLoader) startWatchChanges() {
	if (c.configFilePath == "" && c.studioProvider == nil) || !c.watchChanges {
		return
	}

	// Start the event processor goroutine
	// This approach is used to avoid blocking the fsnotify goroutine
	// The event processor goroutine is responsible for processing the events and reloading the configuration
	// Check https://github.com/knadh/koanf/issues/12#issuecomment-2637665148 to understand why this is necessary
	go c.processConfigChangeEvents()

	// The watcher callback just sends to the channel and returns immediately
	// This prevents blocking the fsnotify goroutine
	onChange := func(event any, err error) {
		if err != nil {
			c.log.Error("error watching for configuration changes", zap.Error(studioError(err)))
			return
		}

		// Non-blocking send to the event channel
		// If the channel is full (event already pending), we skip this event
		// since the pending event will trigger a config reload anyway
		select {
		case c.eventChan <- struct{}{}:
			// Event sent successfully
		default:
			// Channel full, event already pending - skip this one
		}
	}
	if c.configFilePath != "" {
		c.watchConfigFile(onChange, false)
	}
	if c.studioProvider != nil {
		if errWatch := c.studioProvider.Watch(onChange); errWatch != nil {
			c.log.Error("error watching for studio flagSets changes", zap.Error(errWatch))
		}
	}
}

// The file provider stops watching on removal or a symlink error. Register a fresh
// watcher when the path returns and reload any changes missed in the meantime.
func (c *ConfigLoader) watchConfigFile(onChange func(any, error), retry bool) {
	c.fileWatchMu.Lock()
	defer c.fileWatchMu.Unlock()
	select {
	case <-c.stopChan:
		return
	default:
	}

	restart := func() {
		time.AfterFunc(time.Second, func() { c.watchConfigFile(onChange, true) })
	}
	watcher := file.Provider(c.configFilePath)
	err := watcher.Watch(func(event any, err error) {
		if err != nil {
			// Recoverable: renaming a new file over the config (atomic update) reports a removal on macOS.
			c.log.Warn("config file watch interrupted, restarting", zap.Error(err))
			restart()
			return
		}
		onChange(event, nil)
	})
	if err != nil {
		if !retry {
			onChange(nil, err)
		}
		restart()
		return
	}
	c.fileWatcher = watcher
	if retry {
		onChange(nil, nil)
	}
}

// processConfigChangeEvents processes file change events from the channel.
// The buffered channel (size 1) naturally coalesces rapid events - if an event
// is already pending, new events are dropped since they would trigger the same reload.
// A small debounce delay is added to handle file systems (especially Linux with inotify)
// where os.WriteFile triggers multiple events (truncate + write) in rapid succession.
func (c *ConfigLoader) processConfigChangeEvents() {
	// debounceDelay gives time for rapid file system events to settle.
	// On Linux, os.WriteFile can trigger: 1) truncate event (file empty) 2) write event (file has content)
	// Without debounce, we might read the file between truncate and write, seeing empty content.
	const debounceDelay = 50 * time.Millisecond

	for {
		select {
		case <-c.stopChan:
			return
		case <-c.eventChan:
			// Debounce: wait a short time and drain any additional events that arrive
			// This allows multiple rapid fsnotify events to coalesce into one reload
		drainLoop:
			for {
				select {
				case <-c.stopChan:
					return
				case <-c.eventChan:
					// Another event arrived, keep draining
				case <-time.After(debounceDelay):
					// No more events for debounceDelay, proceed with reload
					break drainLoop
				}
			}

			c.reloadConfigAndNotify()
		}
	}
}

// reloadConfigAndNotify reloads the configuration and notifies all callbacks
func (c *ConfigLoader) reloadConfigAndNotify() {
	// Create a new ConfigLoader with the stored config file path
	newConfig := &ConfigLoader{
		cmdLineFlagSet: c.cmdLineFlagSet,
		log:            c.log,
		version:        c.version,
		watchChanges:   false,
		k:              koanf.New("."),
		configFilePath: c.configFilePath,
		// Reuse the provider's ETag and cache across reloads.
		studioProvider: c.studioProvider,
		studioParser:   c.studioParser,
	}
	newConfig.loadConfig()
	if newConfig.studioLoadErr != nil {
		return
	}
	modifiedConfig, err := newConfig.ToConfig()
	if err != nil {
		c.log.Error("error loading new config", zap.Error(err))
		return
	}

	c.callbacksMutex.RLock()
	defer c.callbacksMutex.RUnlock()
	for _, callback := range c.callbacks {
		callback(modifiedConfig)
	}
}

// ToConfig returns the configuration.
func (c *ConfigLoader) ToConfig() (*Config, error) {
	if c.fileLoadErr != nil {
		return nil, c.fileLoadErr
	}
	proxyConf := &Config{}
	errUnmarshal := c.k.Unmarshal("", proxyConf)
	if errUnmarshal != nil {
		return nil, errUnmarshal
	}
	switch {
	case len(proxyConf.FlagSets) > 0:
		// IsValid rejects local flagSets when studio is also set
		proxyConf.flagSetMode = flagSetModeLocal
	case proxyConf.Studio.URL != "":
		proxyConf.flagSetMode = flagSetModeStudio
		proxyConf.FlagSets = withRootDisableNotifier(c.studioFlagSets, proxyConf.CommonFlagSet)
		proxyConf.studioLoadErr = c.studioLoadErr
	default:
		proxyConf.flagSetMode = flagSetModeNone
	}
	processExporters(proxyConf)
	return proxyConf, nil
}

// StopWatchChanges stops watching for changes in the configuration file and Studio
func (c *ConfigLoader) StopWatchChanges() error {
	if (c.configFilePath == "" && c.studioProvider == nil) || !c.watchChanges {
		return nil
	}

	// Signal the event processor goroutine to stop (only once)
	if c.stopChan != nil {
		c.stopOnce.Do(func() {
			close(c.stopChan)
		})
	}

	var errs []error
	c.fileWatchMu.Lock()
	if c.fileWatcher != nil {
		errs = append(errs, c.fileWatcher.Unwatch())
	}
	c.fileWatchMu.Unlock()
	if c.studioProvider != nil {
		errs = append(errs, c.studioProvider.Unwatch())
	}
	return errors.Join(errs...)
}

// loadPosflag loads the flags from the command line
func (c *ConfigLoader) loadPosflag(cmdLineFlagSet *pflag.FlagSet) {
	posflagProvider := posflag.Provider(cmdLineFlagSet, ".", c.k)
	errBindFlag := c.k.Load(posflagProvider, nil)
	if errBindFlag != nil {
		c.log.Error("impossible to parse flag command line", zap.Error(errBindFlag))
	}
}

// loadConfigFile loads the configuration file
func (c *ConfigLoader) loadConfigFile() error {
	if c.configFilePath == "" {
		path, err := locateConfigFile(c.k.String("config"))
		if err != nil || path == "" {
			return err
		}
		c.configFilePath = path
	}

	// Check the file separately from defaults. YAML and TOML accept empty documents.
	provider := file.Provider(c.configFilePath)
	fileConfig := koanf.New(".")
	if err := fileConfig.Load(provider, selectParserForFile(c.configFilePath)); err != nil {
		return fmt.Errorf("cannot load config file %s: %w", c.configFilePath, err)
	}
	settings := fileConfig.All()
	if len(settings) == 0 {
		return fmt.Errorf("config file %s is empty", c.configFilePath)
	}
	// A YAML field with no value decodes as null. Use [] to explicitly clear a key list.
	for key, value := range settings {
		switch strings.ToLower(key) {
		case "authorizedkeys", "authorizedkeys.evaluation", "authorizedkeys.admin", "apikeys":
			if value == nil {
				return fmt.Errorf("config file %s: %s must not be null", c.configFilePath, key)
			}
		}
	}
	return c.k.Merge(fileConfig)
}

// loadEnvVariables loads the environment variables
func (c *ConfigLoader) loadEnvVariables() {
	_ = c.k.Load(c.mapEnvVariablesProvider(c.k.String("envVariablePrefix"), c.log), nil)
}

// loadStudioFlagSets loads the flagSets from studio.url, if it is set
func (c *ConfigLoader) loadStudioFlagSets() {
	c.studioLoadErr = nil
	if c.studioProvider == nil {
		conf, err := c.ToConfig()
		if err != nil || conf.Studio.URL == "" {
			return
		}
		c.studioParser = conf.Studio.parser()
		c.studioProvider = conf.Studio.provider(c.studioParser, c.log)
	}

	studio := koanf.New(".")
	var flagSets []FlagSet
	err := studio.Load(c.studioProvider, c.studioParser)
	if err == nil {
		flagSets, err = studioFlagSets(studio)
	}
	if err != nil {
		// Polling may already have accepted this document. Retry it even if its
		// ETag and content are unchanged, since this reload could not use it.
		c.studioProvider.Invalidate()
		c.studioLoadErr = studioError(err)
		c.log.Error("error loading the flagSets from studio", zap.Error(c.studioLoadErr))
		return
	}
	c.studioFlagSets = flagSets
}

// locateConfigFile is selecting the configuration file we will use.
func locateConfigFile(inputFilePath string) (string, error) {
	filename := "goff-proxy"
	defaultLocations := []string{"./", "/goff/", "/etc/opt/goff/"}
	supportedExtensions := []string{"yaml", "toml", "json", "yml"}

	if inputFilePath != "" {
		return inputFilePath, nil
	}
	for _, location := range defaultLocations {
		for _, ext := range supportedExtensions {
			configFile := fmt.Sprintf("%s%s.%s", location, filename, ext)
			if _, err := os.Lstat(configFile); err == nil {
				return configFile, nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
	}
	// Without an explicit path or a default file the environment can supply all settings.
	return "", nil
}

// selectParserForFile returns the appropriate parser based on file extension
func selectParserForFile(configFileLocation string) koanf.Parser {
	ext := filepath.Ext(configFileLocation)
	switch strings.ToLower(ext) {
	case ".toml":
		return toml.Parser()
	case ".json":
		return json.Parser()
	default:
		return yaml.Parser()
	}
}

// processExporters handles the post-processing of exporters configuration
func processExporters(proxyConf *Config) {
	if proxyConf.Exporters == nil {
		return
	}
	for i := range *proxyConf.Exporters {
		addresses := (*proxyConf.Exporters)[i].Kafka.Addresses
		if len(addresses) == 0 || (len(addresses) == 1 && strings.Contains(addresses[0], ",")) {
			(*proxyConf.Exporters)[i].Kafka.Addresses = utils.StringToArray(addresses)
		}
	}
}
