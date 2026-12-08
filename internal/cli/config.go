package cli

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/rmwarriner/simplefin-go/internal/categorize"
	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/model"
	"github.com/rmwarriner/simplefin-go/internal/ui"
)

func newConfigCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show or change profile settings (no file editing needed)",
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List all settings with their current values",
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			tw := tabwriter.NewWriter(a.Out, 0, 2, 2, ' ', 0)
			fmt.Fprintf(tw, "KEY\tVALUE\tDESCRIPTION\n")
			for _, kv := range config.Keys() {
				v, _ := a.Profile.Get(kv[0])
				fmt.Fprintf(tw, "%s\t%s\t%s\n", kv[0], v, kv[1])
			}
			return tw.Flush()
		},
	}
	get := &cobra.Command{
		Use:   "get KEY",
		Short: "Print one setting",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			v, err := a.Profile.Get(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintln(a.Out, v)
			return nil
		},
	}
	set := &cobra.Command{
		Use:   "set KEY VALUE",
		Short: "Change one setting (empty VALUE resets it to the default)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, true)
			if err != nil {
				return err
			}
			defer a.Close()
			val := ""
			if len(args) == 2 {
				val = args[1]
			}
			if err := a.Profile.Set(args[0], val); err != nil {
				return err
			}
			if err := a.Save(); err != nil {
				return err
			}
			v, _ := a.Profile.Get(args[0])
			fmt.Fprintf(a.Err, "%s = %s\n", args[0], v)
			return nil
		},
	}
	path := &cobra.Command{
		Use:   "path",
		Short: "Print the config file location",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), cfg.Path())
			return nil
		},
	}
	cmd.AddCommand(list, get, set, path)
	return cmd
}

func newProfileCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Manage named profiles (separate SimpleFIN connections)",
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List profiles",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			var names []string
			for n := range cfg.Profiles {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				mark := "  "
				if n == cfg.CurrentProfile {
					mark = "* "
				}
				p := cfg.Profiles[n]
				desc := "exports only"
				if p.Format != "" {
					desc = p.Format + ": " + p.Journal
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s%s\t%s\n", mark, n, desc)
			}
			if len(names) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "No profiles yet: run `simplefin-go setup`.")
			}
			return nil
		},
	}
	use := &cobra.Command{
		Use:   "use NAME",
		Short: "Make NAME the default profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			if _, ok := cfg.Profiles[args[0]]; !ok {
				return fmt.Errorf("profile %q does not exist", args[0])
			}
			cfg.CurrentProfile = args[0]
			return cfg.Save()
		},
	}
	rm := &cobra.Command{
		Use:   "rm NAME",
		Short: "Delete a profile, its stored credentials and cached data",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			g2 := *g
			g2.profile = args[0]
			a, err := g2.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			{
				if !ui.AssumeYes && !ui.Interactive() {
					return errors.New("refusing to delete a profile without confirmation; re-run with -y")
				}
				ok, err := ui.Accept(fmt.Sprintf("Delete profile %q, its credentials and cached data?", args[0]), "Your journals are not touched.", false)
				if err != nil {
					return err
				}
				if !ok {
					return ui.ErrAborted
				}
			}
			if err := a.Creds.Delete(a.ProfileName); err != nil {
				return err
			}
			if err := a.Cache.DeleteProfile(a.ProfileName); err != nil {
				return err
			}
			delete(a.Cfg.Profiles, a.ProfileName)
			if a.Cfg.CurrentProfile == a.ProfileName {
				a.Cfg.CurrentProfile = ""
				for n := range a.Cfg.Profiles {
					a.Cfg.CurrentProfile = n
					break
				}
			}
			return a.Save()
		},
	}
	add := &cobra.Command{
		Use:   "add NAME",
		Short: "Create a profile and run setup for it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			g.profile = args[0]
			setup := newSetupCmd(g)
			setup.SetContext(cmd.Context())
			setup.SetOut(cmd.OutOrStdout())
			setup.SetErr(cmd.ErrOrStderr())
			return setup.RunE(setup, nil)
		},
	}
	cmd.AddCommand(list, use, rm, add)
	return cmd
}

func newRuleCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rule",
		Short: "Manage categorization rules (regex → contra account)",
		Long: `Rules choose the contra account for downloaded transactions. They are
tried in order; the first match wins. Patterns are case-insensitive Go
regular expressions matched against payee, description and memo.

When no rule matches, transfers between your own accounts go to the
clearing account, then the journal's history for the payee is used, then
the account's simplefin-contra fallback.`,
	}
	var field, only, sign, payee string
	var pos int
	add := &cobra.Command{
		Use:   "add PATTERN ACCOUNT",
		Short: "Add a rule",
		Example: `  simplefin-go rule add 'AMAZON|AMZN' Expenses:Shopping
  simplefin-go rule add '^PAYROLL' Income:Salary --sign in
  simplefin-go rule add 'STARBUCKS' Expenses:Coffee --payee Starbucks`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, true)
			if err != nil {
				return err
			}
			defer a.Close()
			r := config.Rule{Pattern: args[0], Account: args[1], Field: field, Only: only, Sign: sign, Payee: payee}
			if err := r.Validate(); err != nil {
				return err
			}
			rules := a.Profile.Rules
			if pos <= 0 || pos > len(rules) {
				rules = append(rules, r)
			} else {
				rules = append(rules[:pos-1], append([]config.Rule{r}, rules[pos-1:]...)...)
			}
			a.Profile.Rules = rules
			if err := a.Save(); err != nil {
				return err
			}
			fmt.Fprintf(a.Err, "Added rule: /%s/ → %s\n", r.Pattern, r.Account)
			return nil
		},
	}
	add.Flags().StringVar(&field, "field", "any", "field to match: any, payee, description or memo")
	add.Flags().StringVar(&only, "only", "", "only apply to this SimpleFIN account ID or PTA account")
	add.Flags().StringVar(&sign, "sign", "", "only money in (in) or out (out)")
	add.Flags().StringVar(&payee, "payee", "", "rewrite the payee to this value")
	add.Flags().IntVar(&pos, "position", 0, "insert at this position (1 = first)")

	list := &cobra.Command{
		Use:   "list",
		Short: "List rules in order",
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			tw := tabwriter.NewWriter(a.Out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "#\tPATTERN\tACCOUNT\tFIELD\tSIGN\tONLY\tPAYEE")
			for i, r := range a.Profile.Rules {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", i+1, r.Pattern, r.Account, dash(r.Field), dash(r.Sign), dash(r.Only), dash(r.Payee))
			}
			return tw.Flush()
		},
	}
	rm := &cobra.Command{
		Use:   "rm NUMBER",
		Short: "Remove a rule by its number in `rule list`",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			var n int
			if _, err := fmt.Sscanf(args[0], "%d", &n); err != nil || n < 1 || n > len(a.Profile.Rules) {
				return fmt.Errorf("no rule number %s", args[0])
			}
			r := a.Profile.Rules[n-1]
			a.Profile.Rules = append(a.Profile.Rules[:n-1], a.Profile.Rules[n:]...)
			if err := a.Save(); err != nil {
				return err
			}
			fmt.Fprintf(a.Err, "Removed rule %d: /%s/ → %s\n", n, r.Pattern, r.Account)
			return nil
		},
	}
	test := &cobra.Command{
		Use:   "test TEXT",
		Short: "Show which rule matches a payee/description",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			rules := categorize.Compile(a.Profile.Rules)
			t := model.Transaction{Description: args[0], Payee: args[0], Memo: args[0]}
			for _, s := range []string{"out", "in"} {
				t.Amount = model.Transaction{}.Amount
				if s == "out" {
					t.Amount = t.Amount.Sub(one)
				} else {
					t.Amount = t.Amount.Add(one)
				}
				if r := categorize.Match(rules, t, ""); r != nil {
					fmt.Fprintf(a.Out, "money %s: /%s/ → %s\n", s, r.Pattern, r.Account)
				} else {
					fmt.Fprintf(a.Out, "money %s: no rule matches\n", s)
				}
			}
			return nil
		},
	}
	cmd.AddCommand(add, list, rm, test)
	return cmd
}

func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
