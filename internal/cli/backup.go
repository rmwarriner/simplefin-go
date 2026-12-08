package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/rmwarriner/simplefin-go/internal/ui"
)

func newBackupCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "List and restore journal backups",
		Long: `Before every journal write, the files about to change are copied into
a timestamped folder in simplefin-go's config directory (not next to your
journal). The newest 10 are kept; change that with ` + "`config set backups N`" + `
(0 turns backups off).`,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List backups, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			s, err := a.Backups()
			if err != nil {
				return err
			}
			runs, err := s.List()
			if err != nil {
				return err
			}
			fmt.Fprintf(a.Err, "Backups in %s (keeping %d)\n", s.Dir, s.Keep)
			if len(runs) == 0 {
				fmt.Fprintln(a.Err, "None yet.")
				return nil
			}
			for _, r := range runs {
				fmt.Fprintf(a.Out, "%s  %s  %s\n", r.ID, r.Created.Local().Format("2006-01-02 15:04"), r.Command)
				for _, f := range r.Files {
					note := ""
					if !f.Existed {
						note = " (created by this write)"
					}
					fmt.Fprintf(a.Out, "    %s%s\n", f.Original, note)
				}
			}
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "restore [ID]",
		Short: "Put the journal files back as they were in a backup (default: the newest)",
		Long: `Restores every file in a backup. Files the backed-up write created are
removed. The current versions are backed up first, so a restore can itself be
undone with another restore.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			s, err := a.Backups()
			if err != nil {
				return err
			}
			var id string
			if len(args) == 1 {
				id = args[0]
			} else {
				runs, err := s.List()
				if err != nil {
					return err
				}
				if len(runs) == 0 {
					return errors.New("there are no backups")
				}
				id = runs[0].ID
			}
			r, err := s.Get(id)
			if err != nil {
				return err
			}
			var files, lines []string
			for _, f := range r.Files {
				files = append(files, f.Original)
				if f.Existed {
					lines = append(lines, "  restore "+f.Original)
				} else {
					lines = append(lines, "  remove  "+f.Original)
				}
			}
			fmt.Fprintf(a.Err, "Backup %s from %s (%s):\n%s\n", r.ID, r.Created.Local().Format("2006-01-02 15:04"), r.Command, strings.Join(lines, "\n"))
			if !ui.AssumeYes && !ui.Interactive() {
				return errors.New("refusing to restore without confirmation; re-run with -y")
			}
			ok, err := ui.Accept("Restore these files?", "The current versions are backed up first.", false)
			if err != nil {
				return err
			}
			if !ok {
				return ui.ErrAborted
			}
			// Back up the current state, keeping the run being restored even
			// if pruning would remove it.
			if s.Keep > 0 {
				s.Keep++
			}
			undo, err := s.Save(commandLine(), files)
			if err != nil {
				return fmt.Errorf("backing up the current files: %w", err)
			}
			if err := s.Restore(r); err != nil {
				return err
			}
			fmt.Fprintf(a.Err, "Restored backup %s.\n", r.ID)
			if undo != "" {
				fmt.Fprintf(a.Err, "The previous versions are in backup %s.\n", undo[strings.LastIndexAny(undo, `/\`)+1:])
			}
			return nil
		},
	})
	return cmd
}
