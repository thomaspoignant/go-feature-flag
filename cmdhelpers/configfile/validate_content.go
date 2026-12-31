package configfile

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
	"github.com/thomaspoignant/go-feature-flag/modules/core/dto"
)

var errGuardedInTOML = errors.New("invalid guardedRollout: it is not supported in TOML files, use YAML or JSON")

// ValidateContent parses a flag file and validates every flag, guarded rollouts included.
// It returns the validation errors sorted by flag key, and an error when the file cannot be parsed.
//
// The guarded rollouts are read from the content, because they are not part of the flags: the evaluation ignores them.
func ValidateContent(content []byte, configFormat string) (map[string]dto.DTO, []FlagError, error) {
	flags, err := ParseConfig(content, configFormat)
	if err != nil {
		return nil, nil, err
	}
	errs := append(ValidateFlags(flags), validateGuardedRollouts(content, configFormat)...)
	slices.SortStableFunc(errs, func(a, b FlagError) int { return cmp.Compare(a.Flag, b.Flag) })
	return flags, errs, nil
}

// ValidateConfigFile is like ValidateContent with a file, found like LoadConfigFile does.
func ValidateConfigFile(inputFilePath, configFormat string, defaultLocations []string) ([]FlagError, error) {
	configFile, configFormat, err := findConfigFile(inputFilePath, configFormat, defaultLocations)
	if err != nil {
		return nil, err
	}
	content, err := os.ReadFile(configFile)
	if err != nil {
		return nil, err
	}
	_, errs, err := ValidateContent(content, configFormat)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", configFile, err)
	}
	return errs, nil
}

func validateGuardedRollouts(content []byte, configFormat string) []FlagError {
	isTOML := strings.EqualFold(configFormat, "toml")
	if isTOML {
		// The relay proxy cannot write TOML files. The same content in JSON tells which flags are concerned.
		var err error
		if content, err = tomlToJSON(content); err != nil {
			return nil // ParseConfig already accepted the file: a value without JSON equivalent, like nan
		}
		configFormat = formatJSON
	}
	releases, err := flagfile.Find(content, configFormat)
	if err != nil {
		return nil // ParseConfig already reported the files that cannot be parsed
	}
	var errs []FlagError
	for _, r := range releases {
		err := r.Err
		if isTOML {
			err = errGuardedInTOML
		}
		if err == nil {
			continue
		}
		if r.Rule != "" {
			err = fmt.Errorf("rule %s: %w", r.Rule, err)
		}
		errs = append(errs, FlagError{Flag: r.FlagKey, Err: err})
	}
	return errs
}

func tomlToJSON(content []byte) ([]byte, error) {
	var generic map[string]any
	if err := toml.Unmarshal(content, &generic); err != nil {
		return nil, err
	}
	return json.Marshal(generic)
}
