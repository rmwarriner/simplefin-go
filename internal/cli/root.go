// Package cli defines the simplefin-go command tree.
package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/rmwarriner/simplefin-go/internal/app"
	"github.com/rmwarriner/simplefin-go/internal/logx"
	"github.com/rmwarriner/simplefin-go/internal/ui"
)

// Version is set at build time by GoReleaser (-ldflags -X). For
// `go install ...@vX.Y.Z` builds it falls back to the module version Go
// records in the binary.
var Version = "dev"

func version() string {
	if Version != "dev" {
		return Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := bi.Main.Version; v != "" && v != "(devel)" {
			return strings.TrimPrefix(v, "v")
		}
	}
	return Version
}

type globals struct {
	profile string
	verbose int
	yes     bool
}

// Execute runs the CLI.
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	root := NewRoot()
	if err := root.ExecuteContext(ctx); err != nil {
		if errors.Is(err, ui.ErrAborted) {
			fmt.Fprintln(os.Stderr, "aborted")
			return 130
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

// NewRoot builds the command tree.
func NewRoot() *cobra.Command {
	g := &globals{}
	root := &cobra.Command{
		Use:   "simplefin-go",
		Short: "SimpleFIN Bridge client: sync to Beancount/hledger/Ledger, export OFX/QFX/QIF/CSV/JSON",
		Long: `simplefin-go downloads bank data from SimpleFIN Bridge and writes it to
plain-text accounting journals (Beancount, hledger, Ledger) or exports it as
OFX, QFX, QIF, CSV or JSON.

Start with:  simplefin-go setup

Per-account settings for PTA syncing live as simplefin-* metadata on the
account directives in your journal; setup and 'account set' write them for
you (showing a diff first).`,
		Version:       version(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVarP(&g.profile, "profile", "p", os.Getenv("SIMPLEFIN_PROFILE"), "profile to use (default: current profile)")
	root.PersistentFlags().CountVarP(&g.verbose, "verbose", "v", "log more: -v info, -vv debug, -vvv trace (to stderr)")
	root.PersistentFlags().BoolVarP(&g.yes, "yes", "y", false, "accept every confirmation (write changes, delete) without asking")
	root.PersistentPreRun = func(cmd *cobra.Command, args []string) {
		logx.Setup(cmd.ErrOrStderr(), g.verbose)
		ui.AssumeYes = g.yes
		slog.Debug("starting", "command", cmd.CommandPath(), "version", version())
		var set []string
		cmd.Flags().Visit(func(f *pflag.Flag) {
			v := f.Value.String()
			if f.Name == "token" {
				v = "…" // the setup token is a credential
			}
			set = append(set, "--"+f.Name+"="+v)
		})
		logx.Trace("flags", "set", strings.Join(set, " "), "args", strings.Join(args, " "))
		invocation = strings.Join(append(append([]string{cmd.CommandPath()}, args...), set...), " ")
	}
	root.AddCommand(
		newSetupCmd(g),
		newFetchCmd(g),
		newSyncCmd(g),
		newExportCmd(g),
		newAccountCmd(g),
		newRuleCmd(g),
		newConfigCmd(g),
		newProfileCmd(g),
		newBalancesCmd(g),
		newStatusCmd(g),
		newBackupCmd(g),
	)
	return root
}

func (g *globals) open(cmd *cobra.Command, create bool) (*app.App, error) {
	return app.Open(g.profile, create, cmd.OutOrStdout(), cmd.ErrOrStderr())
}
