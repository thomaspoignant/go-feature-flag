// Package cli contains the commands of the migration service.
package cli

import (
	"context"
	"log/slog"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
)

// New returns the root command.
func New() *cobra.Command {
	root := &cobra.Command{
		Use:   "migration",
		Short: "Move to GO Feature Flag from another feature flag service without changing your code",
		Long: `Move to GO Feature Flag from another feature flag service without changing your code.

  1. import  copies the flags, segments and rollouts of every environment into flag files
  2. prove   replays users through the vendor's own evaluator and through the flag files, and lists every difference
  3. serve   answers the SDKs you already use: change their URL, keep their keys

After each edit of a flag file, check says if the service will accept it.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newImport(), newProve(), newCheck(), newServe())
	return root
}

func newServe() *cobra.Command {
	var config string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Answer the SDKs of the configured vendors",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := server.LoadConfig(config)
			if err != nil {
				return err
			}
			s, err := server.New(cfg, slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil)))
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(contextOf(cmd), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return s.Run(ctx)
		},
	}
	cmd.Flags().StringVarP(&config, "config", "c", "migration.yaml", "configuration file")
	return cmd
}

func contextOf(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}
