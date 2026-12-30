package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// ErrDifferent is returned when at least one answer would change.
var ErrDifferent = errors.New("some users would see something else")

type proveOptions struct {
	original, file, users string
	asJSON                bool
	run                   prove.Options
}

func newProve() *cobra.Command {
	o := proveOptions{}
	cmd := &cobra.Command{
		Use:   "prove",
		Short: "List the users who would see something else",
		Long: `Replay users through the vendor's own evaluator and through the flag file, and list every difference.

Each user is evaluated twice: by our engine, and by the vendor's evaluator reading the document that we send to its
SDKs. Generated users are aimed at the conditions of the flags. The rules that no user reached are listed: they are not
proven. The command fails when an answer differs.`,
		Example: `  migration prove --original production.original.json --file production.yaml --random 1000000
  migration prove --original production.original.json --file production.yaml --users users.ndjson --random 0`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runProve(cmd, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.original, "original", "", "document of the vendor, written by the import command")
	f.StringVar(&o.file, "file", "", "flag file to check")
	f.StringVar(&o.users, "users", "", "your users, one evaluation context in JSON per line")
	f.IntVar(&o.run.Random, "random", 100_000, "number of generated users")
	f.Uint64Var(&o.run.Seed, "seed", 1, "seed of the generated users")
	f.IntVar(&o.run.MaxDifferences, "show", 20, "number of differences to show")
	f.IntVar(&o.run.Workers, "workers", 0, "number of parallel workers, one per CPU by default")
	f.BoolVar(&o.asJSON, "json", false, "print the full report in JSON")
	_ = cmd.MarkFlagRequired("original")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func runProve(cmd *cobra.Command, o proveOptions) error {
	file, err := flagfile.Load(o.file)
	if err != nil {
		return err
	}
	vendor, err := vendors.Get(file.Source.Vendor)
	if err != nil {
		return err
	}
	ref, err := prove.Get(file.Source.Vendor)
	if err != nil {
		return err
	}
	o.run.File = file
	if o.run.Raw, err = os.ReadFile(o.original); err != nil {
		return err
	}
	if o.users != "" {
		if o.run.Users, err = readUsers(o.users); err != nil {
			return err
		}
	}
	report, err := prove.Run(vendor, ref, o.run)
	if err != nil {
		return err
	}
	if o.asJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		printReport(cmd.OutOrStdout(), report)
	}
	if report.Answers == 0 {
		return errors.New("nothing was compared")
	}
	if !report.Exact() {
		return ErrDifferent
	}
	return nil
}

func readUsers(path string) ([]map[string]any, error) {
	f, err := os.Open(path) // #nosec G304 -- the path is given by the operator
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var users []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for line := 1; sc.Scan(); line++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var u map[string]any
		if err := json.Unmarshal(sc.Bytes(), &u); err != nil {
			return nil, fmt.Errorf("%s, line %d: %w", path, line, err)
		}
		users = append(users, u)
	}
	return users, sc.Err()
}

func printReport(w io.Writer, r *prove.Report) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	p("Compared with %s", r.Reference)
	what := "every flag"
	if r.NotCompared > 0 {
		what = "every compared flag"
	}
	p("  users      %d, %d with %s identical (%s)", r.Users, r.UsersIdentical, what, percent(r.UsersIdentical, r.Users))
	p("  answers    %d, %d identical (%s)", r.Answers, r.Identical, percent(r.Identical, r.Answers))
	if r.NotCompared > 0 {
		p("  skipped    %d answers could not be compared, they are not proven (see below)", r.NotCompared)
	}
	exact, unproven := 0, 0
	for _, f := range r.Flags {
		if f.Different == 0 && len(f.NotCompared) == 0 {
			exact++
		}
		if len(f.NeverServed) > 0 {
			unproven++
		}
	}
	p("  flags      %d, %d fully identical", len(r.Flags), exact)
	if r.NotCompared > 0 {
		p("\nThese answers could not be compared, so they are not proven:")
		for _, key := range slices.Sorted(maps.Keys(r.Flags)) {
			skipped := r.Flags[key].NotCompared
			for _, why := range slices.Sorted(maps.Keys(skipped)) {
				p("  %s: %d answers, %s", key, skipped[why], why)
			}
		}
	}
	if unproven > 0 {
		p("\nNo user reached these parts, so they are not proven:")
		for _, key := range slices.Sorted(maps.Keys(r.Flags)) {
			if list := r.Flags[key].NeverServed; len(list) > 0 {
				p("  %s: %s", key, strings.Join(list, ", "))
			}
		}
	}
	for _, warning := range r.Warnings {
		p("\nWarning %s%s: %s", warning.Flag, warning.Segment, warning.Message)
	}
	if len(r.Differences) > 0 {
		p("\nDifferences:")
	}
	for _, d := range r.Differences {
		user, _ := json.Marshal(d.User)
		p("  %s: %s\n    user     %s\n    expected %s\n    got      %s", d.Flag, d.Why, user, show(d.Expected), show(d.Got))
	}
}

// percent never rounds up to 100%.
func percent(n, total int64) string {
	if total == 0 {
		return "0%"
	}
	if n == total {
		return "100%"
	}
	return fmt.Sprintf("%.4f%%", min(float64(n)*100/float64(total), 99.9999))
}

func show(o prove.Outcome) string {
	data, err := json.Marshal(o)
	if err != nil {
		return fmt.Sprintf("%+v", o)
	}
	return string(data)
}
