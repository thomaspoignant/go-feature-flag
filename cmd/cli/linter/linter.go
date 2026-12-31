package linter

import (
	"fmt"

	helper "github.com/thomaspoignant/go-feature-flag/cmdhelpers/configfile"
)

type Linter struct {
	InputFile   string
	InputFormat string
}

func (l *Linter) Lint() []error {
	flagErrs, err := helper.ValidateConfigFile(
		l.InputFile,
		l.InputFormat,
		helper.ConfigFileDefaultLocations,
	)
	if err != nil {
		return []error{err}
	}
	errs := make([]error, 0, len(flagErrs))
	for _, flagErr := range flagErrs {
		errs = append(errs, fmt.Errorf("%s: %w", l.InputFile, flagErr))
	}
	return errs
}
