package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

func newCheck() *cobra.Command {
	return &cobra.Command{
		Use:   "check <file>...",
		Short: "Check edited flag files before the service reads them",
		Long: `Check flag files after an edit, without any network connection.

The service refuses a whole file when a part of it is invalid, and goes on with the previous flags: a flag that you wanted
to switch off is then still on. This command fails in the same cases. It also lists the flags that "disable: true" cannot
switch off until they have an offVariation.`,
		Example: "  migration check production.yaml && cp production.yaml /etc/flags/",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var failed []error
			for _, path := range args {
				if err := checkOne(cmd, path); err != nil {
					failed = append(failed, fmt.Errorf("%s: %w", path, err))
				}
			}
			return errors.Join(failed...)
		},
	}
}

// checkOne does what the service does with a file.
func checkOne(cmd *cobra.Command, path string) error {
	file, err := flagfile.Load(path)
	if err != nil {
		return err
	}
	v, err := vendors.Get(file.Source.Vendor)
	if err != nil {
		return err
	}
	if _, err := vendors.NewEngine(file); err != nil {
		return err
	}
	if _, err := v.Render(file); err != nil {
		return err
	}
	cmd.Printf("%s: valid, %d flags, %d segments\n", path, len(file.Flags), len(file.Segments))
	printNoOff(cmd, v, file)
	return nil
}

func printNoOff(cmd *cobra.Command, v vendors.Vendor, file *flagfile.File) {
	if list := noOff(v, file); len(list) > 0 {
		cmd.Printf("  give an offVariation to these flags, or \"disable: true\" will be refused: %s\n", strings.Join(list, ", "))
	}
}

// noOff lists the flags that cannot be switched off as they are.
func noOff(v vendors.Vendor, file *flagfile.File) []string {
	r, ok := v.Dialect().(engine.Resolver)
	if !ok {
		return nil
	}
	var out []string
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		if file.Flags[key] == nil || file.Flags[key].Disable {
			continue
		}
		flag, alone := *file.Flags[key], *file
		flag.Disable = true
		alone.Flags = map[string]*flagfile.Flag{key: &flag}
		if _, err := r.Resolve(&alone); errors.Is(err, flagfile.ErrNoOff) {
			out = append(out, key)
		}
	}
	return out
}
