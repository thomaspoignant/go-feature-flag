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

// ErrNotReceived is returned when every answer is the same, but some applications would not receive the same flags.
var ErrNotReceived = errors.New("the answers are the same, but some applications would not receive the same flags")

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
SDKs. Generated users get their values from the conditions of the flags. Then more users are built for each rule and
each outcome of a split that nobody reached yet, and they are compared in the same way.

The report lists what is still not reached. For some parts the reason is certain: a weight of 0, a rule hidden by
another one, conditions that contradict each other. For the others no user was found: they are not proven.

Users cannot show everything, so the original is also imported again, in memory, and the whole file is compared with the
result: every flag, every segment and every setting. The order of the names, the names of the variations, the comments
and the metadata do not count.

Exit codes:
  0  no difference was found, and the file has the same definitions as the original
  1  some answers differ, some applications would not receive the same flags, or the command failed
  2  no difference was found, but this is not proven: a flag, a segment or a setting is not as the import makes it from
     the original, or some flags were not compared, or not for every user, because the evaluator of the vendor would
     take too long. Answers that the vendor draws at random do not count.`,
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
	f.Float64Var(&o.run.Aim, "aim", 1, "work spent on users built for the parts not reached yet, relative to --random: "+
		"1 takes at most about as long as the generated users, 0 is off")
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
	if o.run.File = file; o.run.Aim == 0 {
		o.run.Aim = -1 // zero is the default for prove.Options
	}
	if o.run.Raw, err = os.ReadFile(o.original); err != nil {
		return err
	}
	if o.users != "" {
		if o.run.Users, err = readUsers(o.users); err != nil {
			return err
		}
	}
	report, err := prove.Run(vendor, ref, o.run)
	if errors.Is(err, prove.ErrTooLong) {
		return fmt.Errorf("%w: nothing was compared, %w", ErrIncomplete, err)
	}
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
	switch {
	case report.Answers != report.Identical:
		return ErrDifferent
	case len(report.Visibility) > 0:
		return ErrNotReceived
	case len(report.Incomplete)+len(report.Changed) > 0:
		return incomplete(report, "not as the import makes it from the original")
	case report.Answers+report.NotCompared == 0:
		return errors.New("nothing was compared")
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
	if r.Aimed > 0 {
		p("  aimed      %d of these users were built for a rule or an outcome that nobody had reached", r.Aimed)
	}
	if r.Values > 0 {
		p("  values     %d of the %d values of the conditions were tried, %d users have one of them or one beside it",
			r.ValuesTried, r.Values, r.Beside)
	}
	if r.NotCompared > 0 {
		p("  skipped    %d answers could not be compared, they are not proven (see below)", r.NotCompared)
	}
	exact := 0
	for _, f := range r.Flags {
		if f.Different == 0 && len(f.NotCompared) == 0 {
			exact++
		}
	}
	p("  flags      %d, %d fully identical", len(r.Flags), exact)
	if tooLong := false; r.NotCompared > 0 {
		p("\nThese answers could not be compared, so they are not proven:")
		for _, key := range slices.Sorted(maps.Keys(r.Flags)) {
			skipped := r.Flags[key].NotCompared
			for _, why := range slices.Sorted(maps.Keys(skipped)) {
				p("  %s: %d answers, %s", key, skipped[why], why)
				tooLong = tooLong || why == prove.TooLong
			}
		}
		if tooLong {
			p("  With fewer users (--random), a larger part of them can be compared.")
		}
	}
	if r.Answers+r.NotCompared > 0 {
		printUnreached(w, r)
	}
	printDefinitions(w, r)
	for _, warning := range r.Warnings {
		p("\nWarning %s%s: %s", warning.Flag, warning.Segment, warning.Message)
	}
	printVisibility(w, r)
	if len(r.Differences) > 0 {
		p("\nDifferences:")
	}
	for _, d := range r.Differences {
		user, _ := json.Marshal(d.User)
		p("  %s: %s\n    user     %s\n    expected %s\n    got      %s", d.Flag, d.Why, user, show(d.Expected), show(d.Got))
	}
}

// printVisibility lists the flags that browsers, phones or the SDKs of a project would begin or stop to receive.
func printVisibility(w io.Writer, r *prove.Report) {
	if len(r.Visibility) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "\nSome applications would not receive the same flags:\n")
	for _, v := range r.Visibility {
		if v.Flag == "" {
			_, _ = fmt.Fprintf(w, "  %s, a setting of the environment, is not the same\n", v.Setting)
			continue
		}
		_, _ = fmt.Fprintf(w, "  %s: %s: %v expected, got %v\n", v.Flag, v.Setting, v.Expected, v.Got)
	}
}

// printDefinitions says if the file is the one that the import makes from the original.
func printDefinitions(w io.Writer, r *prove.Report) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	if len(r.Changed) == 0 {
		if len(r.Visibility) > 0 {
			return // see printVisibility
		}
		p("\nEvery flag, segment and setting is as the import makes it from the original.")
		return
	}
	if r.Answers == r.Identical {
		p("\nNo compared user shows a difference, but this is not as the import makes it from the original:")
	} else {
		p("\nThis is not as the import makes it from the original:")
	}
	printChanges(w, r.Changed)
	p("  If nobody edited this, another version of this command made the file: import the original again, with\n"+
		"  migration import %s --input <original> --out <another folder>", r.Vendor)
}

func printChanges(w io.Writer, changes []prove.Change) {
	for _, c := range changes {
		_, _ = fmt.Fprintf(w, "  %s\n", c.Part)
		for _, what := range c.What {
			_, _ = fmt.Fprintf(w, "    %s\n", what)
		}
	}
}

// printUnreached lists what nobody reached: first what is not proven, then what no user can reach.
func printUnreached(w io.Writer, r *prove.Report) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	var notFound, notCompared, impossible []string
	notSearched := 0
	list := func(key string, parts []string) string {
		return fmt.Sprintf("  %s: %s", key, strings.Join(parts, ", "))
	}
	for _, key := range slices.Sorted(maps.Keys(r.Flags)) {
		var parts, skipped []string
		for _, u := range r.Flags[key].Unreached {
			switch {
			case u.Certain:
				impossible = append(impossible, fmt.Sprintf("  %s: %s, %s", key, u.Part, u.Why))
			case u.Why == prove.NotCompared:
				skipped = append(skipped, u.Part)
			default:
				if u.Why == prove.NotSearched {
					notSearched++
				}
				if _, hint, ok := strings.Cut(u.Why, prove.NotFound+": "); ok {
					u.Part += " (" + hint + ")"
				}
				parts = append(parts, u.Part)
			}
		}
		if len(parts) > 0 {
			notFound = append(notFound, list(key, parts))
		}
		if len(skipped) > 0 {
			notCompared = append(notCompared, list(key, skipped))
		}
	}
	if len(notCompared) > 0 {
		p("\nUsers reached these parts, but none of their answers could be compared, so they are not proven:\n%s",
			strings.Join(notCompared, "\n"))
	}
	printValues(w, r)
	if len(notFound)+len(notCompared) == 0 && r.ValuesTried == r.Values && len(r.Incomplete)+len(r.Changed) == 0 {
		p("\nEvery rule and every outcome that a user can reach was exercised at least once.")
	}
	if len(notFound) > 0 {
		p("\nNo user was found for these parts, so they are not proven:\n%s", strings.Join(notFound, "\n"))
		if r.AimStopped {
			p("  The search for these users was stopped because it took too long: run it again with a larger --aim.")
		}
	}
	if notSearched > 0 {
		p("  Some flags are too long to look at everything. For %d of these parts, the search for a reason stopped at its"+
			" limit: maybe no user can reach them.", notSearched)
	}
	if len(impossible) > 0 {
		p("\nNo user can reach these parts:\n%s", strings.Join(impossible, "\n"))
	}
}

// printValues lists the values of the conditions that no user had.
func printValues(w io.Writer, r *prove.Report) {
	if r.ValuesTried == r.Values {
		return
	}
	_, _ = fmt.Fprintf(w, "\nThese values of the conditions were not tried, so they are not proven:\n")
	for _, key := range slices.Sorted(maps.Keys(r.Flags)) {
		left := r.Flags[key].ValuesNotTried
		for _, why := range slices.Sorted(maps.Keys(left)) {
			_, _ = fmt.Fprintf(w, "  %s: %d values, %s\n", key, left[why], why)
		}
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
