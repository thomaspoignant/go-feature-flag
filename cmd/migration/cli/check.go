package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

func newCheck() *cobra.Command {
	return &cobra.Command{
		Use:   "check <file>...",
		Short: "Check edited flag files before the service reads them",
		//nolint:lll // printed as it is written
		Long: `Check flag files after an edit, without any network connection.

The service refuses a whole file when a part of it is invalid, and goes on with the previous flags: a flag that you wanted
to switch off is then still on. This command fails in the same cases. It also lists the flags that "disable: true" cannot
switch off until they have an offVariation.

Users are also generated from the conditions of the file, and the vendor's own evaluator, reading the document that the
SDKs would receive, must give the same answers as the service.`,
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
	document, err := v.Render(file)
	if err != nil {
		return err
	}
	if err := sameAnswers(cmd, v, file, document); err != nil {
		return err
	}
	cmd.Printf("%s: valid, %d flags, %d segments\n", path, len(file.Flags), len(file.Segments))
	if d, ok := v.(vendors.Disagreer); ok {
		for _, w := range d.Disagreements(file) {
			cmd.Printf("  warning %s: %s\n", w.Flag, w.Message)
		}
	}
	printNoOff(cmd, v, file)
	return nil
}

const (
	checkUsers   = 3000
	checkAnswers = 1_000_000 // fewer users are generated for the files with many flags
)

// sameAnswers looks for the parts of an edited file that the service uses and that the document for the SDKs cannot
// hold: browsers would then get another answer than servers, for example.
func sameAnswers(cmd *cobra.Command, v vendors.Vendor, file *flagfile.File, document []byte) error {
	ref, err := prove.Get(v.Name())
	if err != nil || len(file.Flags) == 0 {
		return err
	}
	report, err := prove.Run(v, ref, prove.Options{
		Raw: document, File: file, Random: max(20, min(checkUsers, checkAnswers/len(file.Flags))), MaxDifferences: 3,
		OnlyDifferences: true, // it must stay fast
	})
	if errors.Is(err, prove.ErrTooLong) {
		cmd.Printf("  warning: the answers of this service were not compared with the ones of the SDKs: %s\n", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("the document for the SDKs is not valid: %w", err)
	}
	if list := notCompared(report); len(list) > 0 {
		cmd.Printf("  warning: these flags were compared with the answers of the SDKs for a few users at most, "+
			"because %s: %s\n", prove.TooLong, strings.Join(list, ", "))
	}
	if len(report.Differences) == 0 {
		return nil
	}
	for _, d := range report.Differences {
		user, _ := json.Marshal(d.User)
		cmd.Printf("  %s: the SDKs give %s, this service gives %s\n    user %s\n", d.Flag, shown(d.Expected, d.Got),
			shown(d.Got, d.Expected), user)
	}
	serious := func(fr *prove.FlagReport) bool { return fr.Different > fr.OnlyReason }
	if !slices.ContainsFunc(slices.Collect(maps.Values(report.Flags)), serious) {
		cmd.Printf("  warning: only the text of the reason differs, the values are the same\n")
		return nil
	}
	return errors.New("the SDKs and this service would not give the same answers")
}

// notCompared lists the flags that need too much work from the evaluator of the vendor.
func notCompared(r *prove.Report) []string {
	const few = 99
	var out []string
	for _, key := range slices.Sorted(maps.Keys(r.Flags)) {
		if fr := r.Flags[key]; fr.NotCompared[prove.TooLong] >= few*fr.Compared && fr.NotCompared[prove.TooLong] > 0 {
			out = append(out, key)
		}
	}
	return out
}

// shown writes an answer with the first part that is not the same in the other one.
func shown(o, other prove.Outcome) string {
	value, _ := json.Marshal(o.Value)
	switch {
	case !reflect.DeepEqual(o.Value, other.Value):
		return string(value)
	case o.Variation != other.Variation:
		return fmt.Sprintf("%s (variation %q)", value, o.Variation)
	}
	return fmt.Sprintf("%s (reason %q)", value, o.Reason)
}

func printNoOff(cmd *cobra.Command, v vendors.Vendor, file *flagfile.File) {
	if list := noOff(v, file); len(list) > 0 {
		cmd.Printf("  give an offVariation to these flags, or \"disable: true\" will be refused: %s\n",
			strings.Join(list, ", "))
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
