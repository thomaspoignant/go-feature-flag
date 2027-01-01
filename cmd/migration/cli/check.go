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
SDKs would receive, must give the same answers as the service.

Exit codes:
  0  the files are valid, and no difference was found
  1  a file is not valid, or some answers differ
  2  the files are valid and no difference was found, but some flags are not proven: they were not compared, or not for
     every user, because the evaluator of the vendor would take too long, or some of their answers could not be
     compared and the document for the SDKs does not keep the flag as it is. Answers that the vendor draws at random do
     not count when it does.

For files with long lists, or with flags that need many others, fewer users are generated, and the command says so.
Not every value of a long list is tried.

This command does not know the original: an edit that the document keeps is an edit that you want. To compare with the
original, see "migration prove".`,
		Example: "  migration check production.yaml && cp production.yaml /etc/flags/",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var failed, notProven []error
			for _, path := range args {
				switch err := checkOne(cmd, path); {
				case errors.Is(err, ErrIncomplete):
					notProven = append(notProven, fmt.Errorf("%s: %w", path, err))
				case err != nil:
					failed = append(failed, fmt.Errorf("%s: %w", path, err))
				}
			}
			if len(failed) > 0 {
				return errors.Join(failed...)
			}
			return errors.Join(notProven...)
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
	notProven := sameAnswers(cmd, v, file, document)
	if notProven != nil && !errors.Is(notProven, ErrIncomplete) {
		return notProven
	}
	cmd.Printf("%s: valid, %d flags, %d segments\n", path, len(file.Flags), len(file.Segments))
	if d, ok := v.(vendors.Disagreer); ok {
		for _, w := range d.Disagreements(file) {
			cmd.Printf("  warning %s: %s\n", w.Flag, w.Message)
		}
	}
	printNoOff(cmd, v, file)
	return notProven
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
		Rendered:        true,
	})
	if errors.Is(err, prove.ErrTooLong) {
		return fmt.Errorf("%w: the answers were not compared with the ones of the SDKs, %w", ErrIncomplete, err)
	}
	if err != nil {
		return fmt.Errorf("the document for the SDKs is not valid: %w", err)
	}
	if report.Fewer {
		cmd.Printf("  only %d users were generated, because these flags take long to evaluate: what few users reach was "+
			"maybe not tried\n", report.Users)
	}
	var notProven error
	if len(report.Incomplete)+len(report.Changed) > 0 {
		printReasons(cmd, report)
		notProven = incomplete(report, "the document for the SDKs does not keep this as it is")
	}
	if len(report.Differences) == 0 {
		return notProven
	}
	for _, d := range report.Differences {
		user, _ := json.Marshal(d.User)
		cmd.Printf("  %s: the SDKs give %s, this service gives %s\n    user %s\n", d.Flag, shown(d.Expected, d.Got),
			shown(d.Got, d.Expected), user)
	}
	serious := func(fr *prove.FlagReport) bool { return fr.Different > fr.OnlyReason }
	if !slices.ContainsFunc(slices.Collect(maps.Values(report.Flags)), serious) {
		cmd.Printf("  warning: only the text of the reason differs, the values are the same\n")
		return notProven
	}
	return errors.New("the SDKs and this service would not give the same answers")
}

// printReasons says why some answers were not compared.
func printReasons(cmd *cobra.Command, r *prove.Report) {
	if len(r.Incomplete) > 0 {
		cmd.Printf("  warning: these flags were not compared with the answers of the SDKs, or not for every user: %s\n",
			strings.Join(r.Incomplete, ", "))
	}
	reasons := map[string]bool{}
	for _, key := range r.Incomplete {
		for why := range r.Flags[key].NotCompared {
			reasons[why] = true
		}
	}
	for _, why := range slices.Sorted(maps.Keys(reasons)) {
		cmd.Printf("    %s\n", why)
	}
	if len(r.Changed) > 0 {
		cmd.Printf("  warning: some answers were not compared, and the document for the SDKs does not keep this as it is:\n")
		printChanges(cmd.OutOrStdout(), r.Changed)
	}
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
