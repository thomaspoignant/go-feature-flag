package cli

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

type importOptions struct {
	fetch vendors.FetchOptions
	input string
	out   string
	force bool
}

func newImport() *cobra.Command {
	o := importOptions{}
	cmd := &cobra.Command{
		Use:   "import <vendor>",
		Short: "Copy the flags of every environment into flag files",
		Long: `Copy the flags, segments and rollouts of every environment into flag files.

Each environment gives two files: <environment>.yaml, that you own from now on, and <environment>.original.json, the
document of the vendor that the prove command compares with. Vendors: ` + strings.Join(vendors.Names(), ", "),
		Example: `  migration import launchdarkly --key production=$LD_SDK_KEY --key staging=$LD_STAGING_KEY
  migration import launchdarkly --token $LD_API_TOKEN --project my-project
  migration import unleash --url https://unleash.example.com/api --key production=$UNLEASH_TOKEN`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return runImport(cmd, args[0], o) },
	}
	f := cmd.Flags()
	f.StringArrayVar(&o.fetch.Keys, "key", nil, "SDK key of an environment, as name=key (repeatable)")
	f.StringVar(&o.fetch.Token, "token", "", "API token, to list every environment of the project")
	f.StringVar(&o.fetch.Project, "project", "", "project to import with --token")
	f.StringVar(&o.fetch.URL, "url", "", "URL of the vendor, when it is not the public one")
	f.StringVar(&o.fetch.Version, "server-version", "",
		"version of the server of the vendor, when its answers depend on it and it cannot be read (Flipt)")
	f.StringVar(&o.input, "input", "", "document already downloaded, to use instead of the network")
	f.StringVarP(&o.out, "out", "o", ".", "directory of the flag files")
	f.BoolVar(&o.force, "force", false, "replace the files that exist")
	return cmd
}

func runImport(cmd *cobra.Command, name string, o importOptions) error {
	v, err := vendors.Get(name)
	if err != nil {
		return err
	}
	if o.fetch.Version != "" && name != "flipt" {
		return errors.New("--server-version is only used for flipt")
	}
	envs, err := download(cmd, v, o)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(o.out, 0o750); err != nil {
		return err
	}
	used := map[string]bool{}
	for _, env := range envs {
		base := fileName(env.Name)
		if used[base] {
			return fmt.Errorf("two environments would be written to %q", base)
		}
		used[base] = true
		if err := importOne(cmd, v, env, filepath.Join(o.out, base), o.force); err != nil {
			return fmt.Errorf("environment %q: %w", env.Name, err)
		}
	}
	return nil
}

func download(cmd *cobra.Command, v vendors.Vendor, o importOptions) ([]vendors.Environment, error) {
	if o.input == "" {
		envs, err := v.Fetch(contextOf(cmd), o.fetch)
		if err == nil && len(envs) == 0 {
			err = errors.New("no environment found")
		}
		return envs, err
	}
	raw, err := os.ReadFile(o.input)
	if err != nil {
		return nil, err
	}
	if o.fetch.Version != "" { // the vendor writes it in the document
		o.fetch.Snapshot = raw
		envs, err := v.Fetch(contextOf(cmd), o.fetch)
		if err != nil {
			return nil, err
		}
		raw = envs[0].Raw
	}
	name := strings.TrimSuffix(filepath.Base(o.input), filepath.Ext(o.input))
	return []vendors.Environment{{Name: strings.TrimSuffix(name, ".original"), Raw: raw}}, nil
}

func importOne(cmd *cobra.Command, v vendors.Vendor, env vendors.Environment, base string, force bool) error {
	file, warnings, err := v.Import(env.Raw)
	if err != nil {
		return err
	}
	// The name in the document comes first: conditions can read it, and the label of --key can be another one. Without a
	// name, the label is only shown: Import has noted what the conditions read.
	file.Source.Environment = cmp.Or(file.Source.Environment, env.Name)
	file.Source.Project = cmp.Or(file.Source.Project, env.Project)
	file.Source.ImportedAt = time.Now().UTC().Truncate(time.Second)
	flags, original := base+".yaml", base+".original.json"
	if !force {
		for _, p := range []string{flags, original} {
			if _, err := os.Stat(p); err == nil {
				return fmt.Errorf("%s exists, use --force to replace it", p)
			}
		}
	}
	if err := flagfile.WriteAtomic(original, env.Raw); err != nil {
		return err
	}
	if err := file.Save(flags); err != nil {
		return err
	}
	cmd.Printf("%s: %d flags, %d segments → %s\n", env.Name, len(file.Flags), len(file.Segments), flags)
	for _, w := range warnings {
		cmd.Printf("  warning %s%s: %s\n", w.Flag, w.Segment, w.Message)
	}
	printNoOff(cmd, v, file)
	cmd.Printf("  check it: migration prove --original %s --file %s\n", original, flags)
	return nil
}

// fileName keeps the name of an environment readable and inside the output directory.
func fileName(name string) string {
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, name)
	if clean == "" {
		return "environment"
	}
	return clean
}
