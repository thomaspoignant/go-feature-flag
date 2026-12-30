package cache

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/pelletier/go-toml/v2"
	"github.com/thomaspoignant/go-feature-flag/internal/notification"
	"github.com/thomaspoignant/go-feature-flag/modules/core/dto"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
	"gopkg.in/yaml.v3"
)

var _ Manager = (*cacheManagerImpl)(nil)

type Manager interface {
	UpdateCache(newFlags map[string]dto.DTO, log *fflog.FFLogger, notifyChanges bool) error
	Close()
	GetFlag(key string) (flag.Flag, error)
	GetFlagWithParents(key string) (flag.FlagWithParents, error)
	AllFlags() (map[string]flag.Flag, error)
	AllFlagsWithParents() (map[string]flag.FlagWithParents, error)
	ListOfFlagsWithParents(flagsToEvaluate []string) (map[string]flag.FlagWithParents, error)
	GetLatestUpdateDate() time.Time
}

type cacheManagerImpl struct {
	inMemoryCache                   Cache
	mutex                           sync.RWMutex
	notificationService             notification.Service
	latestUpdate                    time.Time
	logger                          *fflog.FFLogger
	persistentFlagConfigurationFile string
	// persistWg tracks the in-flight PersistCache goroutines.
	persistWg sync.WaitGroup
}

func New(
	notificationService notification.Service,
	persistentFlagConfigurationFile string,
	logger *fflog.FFLogger,
) Manager {
	return &cacheManagerImpl{
		logger:                          logger,
		inMemoryCache:                   NewInMemoryCache(logger),
		mutex:                           sync.RWMutex{},
		notificationService:             notificationService,
		persistentFlagConfigurationFile: persistentFlagConfigurationFile,
	}
}

func ConvertToFlagStruct(
	loadedFlags []byte,
	fileFormat string,
) (map[string]dto.DTO, error) {
	var newFlags map[string]dto.DTO
	var err error
	switch strings.ToLower(fileFormat) {
	case "toml":
		err = toml.Unmarshal(loadedFlags, &newFlags)
	case "json":
		err = json.Unmarshal(loadedFlags, &newFlags)
	default:
		// default unmarshaller is YAML
		err = yaml.Unmarshal(loadedFlags, &newFlags)
	}
	return newFlags, err
}

func (c *cacheManagerImpl) UpdateCache(
	newFlags map[string]dto.DTO,
	log *fflog.FFLogger,
	notifyChanges bool,
) error {
	newCache := NewInMemoryCache(c.logger)
	newCache.Init(newFlags)
	newCacheFlags := newCache.All()
	oldCacheFlags := map[string]flag.Flag{}

	c.mutex.Lock()
	// collect flags for compare.
	if c.inMemoryCache != nil {
		oldCacheFlags = c.inMemoryCache.All()
	}
	c.inMemoryCache = newCache
	c.latestUpdate = time.Now()
	c.mutex.Unlock()

	if notifyChanges {
		// notify the changes
		c.notificationService.Notify(oldCacheFlags, newCacheFlags, log)
	}
	// persist the cache on disk
	if c.persistentFlagConfigurationFile != "" {
		c.PersistCache(oldCacheFlags, newCacheFlags)
	}
	return nil
}

func (c *cacheManagerImpl) Close() {
	// Wait for the in-flight persistence goroutines: nothing must write the persistent flag
	// configuration file after Close() returned. This cannot deadlock nor race with a new
	// PersistCache because the retriever manager stops the polling before calling Close(),
	// so no new persistence can be started at this point.
	c.persistWg.Wait()

	// Clear the cache
	c.mutex.Lock()
	c.inMemoryCache = nil
	c.mutex.Unlock()
	if c.notificationService != nil {
		c.notificationService.Close()
	}
}

// GetFlag returns the flag from the cache.
// It is used to get the flag from the cache without its dependencies.
func (c *cacheManagerImpl) GetFlag(key string) (flag.Flag, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	if c.inMemoryCache == nil {
		return nil, errors.New("impossible to read the flag before the initialisation")
	}
	return c.inMemoryCache.getFlag(key)
}

// GetFlagWithParents returns the flag and its dependencies.
// It is used to evaluate the flag with its dependencies.
// It is useful to have a fallback in case of a problem with the retrievers, such as a network issue.
func (c *cacheManagerImpl) GetFlagWithParents(key string) (flag.FlagWithParents, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	if c.inMemoryCache == nil {
		return flag.FlagWithParents{}, errors.New("impossible to read the flag before the initialisation")
	}

	currentFlag, err := c.inMemoryCache.getFlag(key)
	if err != nil {
		return flag.FlagWithParents{Flag: currentFlag}, err
	}

	return flag.FlagWithParents{
		Flag: currentFlag,
		Parents: parentFlags(
			currentFlag,
			func(name string) (flag.Flag, bool) {
				parent, err := c.inMemoryCache.getFlag(name)
				return parent, err == nil
			}),
	}, nil
}

// parentFlags returns the direct parents of currentFlag.
// lookup resolves a parent by name. Missing parents are omitted so evaluation
// can report the parent as not found.
func parentFlags(currentFlag flag.Flag, lookup func(string) (flag.Flag, bool)) flag.Parents[flag.Flag] {
	dependencies := currentFlag.GetDependsOn()
	if len(dependencies) == 0 {
		return nil
	}

	parents := make(flag.Parents[flag.Flag], len(dependencies))
	for _, dependency := range dependencies {
		parent, ok := lookup(dependency.Name)
		if !ok {
			continue
		}
		parents[dependency.Name] = parent
	}
	return parents
}

func (c *cacheManagerImpl) AllFlags() (map[string]flag.Flag, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	if c.inMemoryCache == nil {
		return nil, errors.New("impossible to read the flag before the initialisation")
	}
	return c.inMemoryCache.All(), nil
}

func (c *cacheManagerImpl) AllFlagsWithParents() (map[string]flag.FlagWithParents, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	if c.inMemoryCache == nil {
		return nil, errors.New("impossible to read the flag before the initialisation")
	}

	allFlags := c.inMemoryCache.All()
	allFlagsWithParents := make(map[string]flag.FlagWithParents, len(allFlags))
	for key, currentFlag := range allFlags {
		allFlagsWithParents[key] = flag.FlagWithParents{
			Flag: currentFlag,
			Parents: parentFlags(
				currentFlag,
				func(name string) (flag.Flag, bool) {
					// We do not use the cache.getFlag here because we want to avoid the mutex lock.
					// We know that the flags are already in the cache, so we can avoid the mutex lock.
					parent, ok := allFlags[name]
					return parent, ok
				}),
		}
	}
	return allFlagsWithParents, nil
}

func (c *cacheManagerImpl) ListOfFlagsWithParents(flagsToEvaluate []string) (map[string]flag.FlagWithParents, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	if c.inMemoryCache == nil {
		return nil, errors.New("impossible to read the flag before the initialisation")
	}
	out := make(map[string]flag.FlagWithParents, len(flagsToEvaluate))
	lookup := func(name string) (flag.Flag, bool) {
		f, err := c.inMemoryCache.getFlag(name)
		return f, err == nil
	}
	for _, name := range flagsToEvaluate {
		if _, exists := out[name]; exists {
			continue
		}
		currentFlag, ok := lookup(name)
		if !ok {
			continue
		}
		out[name] = flag.FlagWithParents{Flag: currentFlag, Parents: parentFlags(currentFlag, lookup)}
	}
	return out, nil
}

func (c *cacheManagerImpl) GetLatestUpdateDate() time.Time {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return c.latestUpdate
}

// PersistCache is writing the flags to a file to be able to restart without being able to access the retrievers.
// It is useful to have a fallback in case of a problem with the retrievers, such as a network issue.
//
// The persistence is done in a goroutine to not block the main thread.
func (c *cacheManagerImpl) PersistCache(oldCache, newCache map[string]flag.Flag) {
	c.persistWg.Go(func() {
		if _, err := os.Stat(c.persistentFlagConfigurationFile); !os.IsNotExist(err) &&
			cmp.Equal(oldCache, newCache) {
			c.logger.Debug("No change in the cache, skipping the persist")
			return
		}
		data, err := yaml.Marshal(newCache)
		if err != nil {
			c.logger.Error("Error while marshalling flags to persist", slog.Any("error", err.Error()))
			return
		}

		err = os.WriteFile(c.persistentFlagConfigurationFile, data, 0600)
		if err != nil {
			c.logger.Error("Error while writing flags to file", slog.Any("error", err.Error()))
			return
		}
		c.logger.Info(
			"Flags cache persisted to file",
			slog.String("file", c.persistentFlagConfigurationFile),
		)
	})
}
