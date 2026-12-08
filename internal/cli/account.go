package cli

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/shopspring/decimal"
	"github.com/spf13/cobra"

	"github.com/rmwarriner/simplefin-go/internal/app"
	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/export"
	"github.com/rmwarriner/simplefin-go/internal/journal"
	"github.com/rmwarriner/simplefin-go/internal/model"
	"github.com/rmwarriner/simplefin-go/internal/pipeline"
	"github.com/rmwarriner/simplefin-go/internal/ui"
)

var one = decimal.NewFromInt(1)

// resolveAccount finds a SimpleFIN account by ID, mapped PTA name, or a
// unique case-insensitive substring of its name.
func resolveAccount(accts []model.Account, maps map[string]*pipeline.Mapping, arg string) (model.Account, error) {
	for _, a := range accts {
		if a.ID == arg {
			return a, nil
		}
	}
	for _, a := range accts {
		if m := maps[a.ID]; m != nil && m.Account == arg {
			return a, nil
		}
	}
	var hits []model.Account
	low := strings.ToLower(arg)
	for _, a := range accts {
		if strings.Contains(strings.ToLower(a.DisplayName()), low) {
			hits = append(hits, a)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		if len(accts) == 0 {
			return model.Account{}, errors.New("no accounts cached yet; run `simplefin-go fetch` first")
		}
		return model.Account{}, fmt.Errorf("no SimpleFIN account matches %q (see `simplefin-go account list`)", arg)
	}
	var names []string
	for _, h := range hits {
		names = append(names, h.DisplayName()+" ("+h.ID+")")
	}
	return model.Account{}, fmt.Errorf("%q matches several accounts: %s", arg, strings.Join(names, "; "))
}

// showDiff forces diff output even with --yes (set by sync --show-diff).
var showDiff bool

// confirmAndWrite shows a patch's diff and writes it after confirmation.
func confirmAndWrite(a *app.App, p *journal.Patch, dryRun bool, question string) (bool, error) {
	yes := ui.AssumeYes
	if p.Empty() {
		fmt.Fprintln(a.Err, "No journal changes needed.")
		return false, nil
	}
	// With --yes (scripted runs) the diff is only printed on request.
	if !yes || dryRun || showDiff {
		fmt.Fprint(a.Out, colorDiff(p.Diff()))
	}
	if dryRun {
		fmt.Fprintln(a.Err, "Dry run: nothing written.")
		return false, nil
	}
	if !yes && !ui.Interactive() {
		return false, errors.New("refusing to modify the journal without confirmation; re-run with -y")
	}
	ok, err := ui.Accept(question, backupNote(a), true)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, ui.ErrAborted
	}
	store, err := a.Backups()
	if err != nil {
		return false, err
	}
	var saved string
	files, err := p.Write(func(files []string) error {
		saved, err = store.Save(commandLine(), files)
		return err
	})
	if err != nil {
		return false, err
	}
	for _, f := range files {
		fmt.Fprintf(a.Err, "Wrote %s\n", f)
	}
	if saved != "" {
		fmt.Fprintf(a.Err, "Backup: %s (undo with `simplefin-go backup restore %s`)\n", saved, filepath.Base(saved))
	}
	return true, nil
}

func backupNote(a *app.App) string {
	if a.Profile.BackupsToKeep() == 0 {
		return "Backups are off (config set backups N to turn them on)."
	}
	return "The current version is backed up first; undo with `simplefin-go backup restore`."
}

// invocation describes the running command (secrets redacted); it is
// recorded in each backup to show what made it. Set before each command runs.
var invocation = "simplefin-go"

func commandLine() string { return invocation }

// colorDiff adds ANSI colors when stdout is a terminal.
func colorDiff(d string) string {
	if !ui.Interactive() {
		return d
	}
	lines := strings.Split(d, "\n")
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---"):
			lines[i] = "\x1b[1m" + l + "\x1b[0m"
		case strings.HasPrefix(l, "+"):
			lines[i] = "\x1b[32m" + l + "\x1b[0m"
		case strings.HasPrefix(l, "-"):
			lines[i] = "\x1b[31m" + l + "\x1b[0m"
		case strings.HasPrefix(l, "@@"):
			lines[i] = "\x1b[36m" + l + "\x1b[0m"
		}
	}
	return strings.Join(lines, "\n")
}

// metaKey maps friendly option names to journal metadata keys.
func metaKey(k string) (string, bool) {
	k = strings.TrimPrefix(strings.ToLower(k), "simplefin-")
	switch strings.ReplaceAll(k, "_", "-") {
	case "id":
		return journal.KeyID, true
	case "pending":
		return journal.KeyPending, true
	case "date", "date-field":
		return journal.KeyDate, true
	case "contra":
		return journal.KeyContra, true
	case "balance", "balance-assertion", "balances":
		return journal.KeyBalance, true
	case "payee", "payee-field":
		return journal.KeyPayee, true
	case "payee-clean":
		return journal.KeyPayeeClean, true
	case "start":
		return journal.KeyStart, true
	}
	return "", false
}

func validateMeta(key, v string) (string, error) {
	switch key {
	case journal.KeyPending, journal.KeyBalance:
		if v == "" {
			return v, nil
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			return "", fmt.Errorf("%s must be true or false", key)
		}
		return strconv.FormatBool(b), nil
	case journal.KeyDate:
		if v != "" && v != "posted" && v != "transacted" {
			return "", fmt.Errorf("%s must be posted or transacted", key)
		}
	case journal.KeyPayee:
		if v != "" && v != "payee" && v != "description" && v != "memo" {
			return "", fmt.Errorf("%s must be payee, description or memo", key)
		}
	case journal.KeyStart:
		if v != "" {
			if _, err := time.Parse("2006-01-02", v); err != nil {
				return "", fmt.Errorf("%s must be a YYYY-MM-DD date", key)
			}
		}
	}
	return v, nil
}

// accountMetaToConfig maps journal metadata keys to config account keys.
var accountMetaToConfig = map[string]string{
	journal.KeyPending: "pending", journal.KeyDate: "date_field", journal.KeyContra: "contra",
	journal.KeyBalance: "balance", journal.KeyPayee: "payee_field", journal.KeyPayeeClean: "payee_clean",
}

// openingBalance is the bank balance minus every cached posted transaction
// dated on or after start: the balance the account had when it opened.
func openingBalance(a *app.App, ac model.Account, start time.Time) decimal.Decimal {
	ts, err := a.Cache.Transactions(a.ProfileName, cacheQuery(ac.ID))
	if err != nil {
		return ac.Balance
	}
	ob := ac.Balance
	for _, t := range ts {
		if !model.Day(t.Date("posted")).Before(start) {
			ob = ob.Sub(t.Amount)
		}
	}
	return ob
}

// earliestTxn returns the earliest cached transaction date for an account.
func earliestTxn(a *app.App, id string) time.Time {
	ts, err := a.Cache.Transactions(a.ProfileName, cacheQuery(id))
	if err != nil || len(ts) == 0 {
		return time.Time{}
	}
	return model.Day(ts[0].Date("posted"))
}

func newAccountCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "account",
		Aliases: []string{"accounts"},
		Short:   "List SimpleFIN accounts and manage their mapping and settings",
	}
	cmd.AddCommand(newAccountListCmd(g), newAccountMapCmd(g), newAccountSetCmd(g), newAccountUnmapCmd(g))
	return cmd
}

func newAccountListCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List SimpleFIN accounts with their mapping and settings",
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			j, err := a.LoadJournal()
			if err != nil {
				return fmt.Errorf("reading journal: %w", err)
			}
			maps, accts, err := a.Mappings(j)
			if err != nil {
				return err
			}
			if len(accts) == 0 {
				fmt.Fprintln(a.Err, "No accounts cached yet: run `simplefin-go fetch`.")
				return nil
			}
			tw := tabwriter.NewWriter(a.Out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "SIMPLEFIN ID\tNAME\tBALANCE\tMAPPED TO\tPENDING\tDATE\tCONTRA\tBALANCE ASSERT\tTYPE")
			for _, ac := range accts {
				m := maps[ac.ID]
				typ := export.GuessType(ac)
				if s := a.Profile.Accounts[ac.ID]; s != nil && s.Type != "" {
					typ = s.Type
				}
				if m == nil {
					fmt.Fprintf(tw, "%s\t%s\t%s\t-\t\t\t\t\t%s\n", ac.ID, ac.DisplayName(), ac.Balance.StringFixed(2), typ)
					continue
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\t%s\t%s\t%v\t%s\n", ac.ID, ac.DisplayName(), ac.Balance.StringFixed(2),
					m.Account, m.Pending, m.DateField, m.Contra, m.Balance, typ)
			}
			return tw.Flush()
		},
	}
}

type mapOpts struct {
	pending, balance           string
	date, contra, payee, clean string
	start                      string
	dry, opening               bool
}

func (o *mapOpts) flags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&o.pending, "pending", "", "include pending transactions (true/false)")
	cmd.Flags().StringVar(&o.date, "date", "", "date field: posted or transacted")
	cmd.Flags().StringVar(&o.contra, "contra", "", "fallback contra account")
	cmd.Flags().StringVar(&o.balance, "balance", "", "emit balance assertions (true/false)")
	cmd.Flags().StringVar(&o.payee, "payee", "", "payee source: payee, description or memo")
	cmd.Flags().StringVar(&o.clean, "payee-clean", "", "regex removed from payees")
	cmd.Flags().BoolVar(&o.dry, "dry-run", false, "show the diff only")
}

func (o *mapOpts) kv() ([][2]string, error) {
	var kv [][2]string
	for _, e := range [][2]string{{journal.KeyPending, o.pending}, {journal.KeyDate, o.date}, {journal.KeyContra, o.contra},
		{journal.KeyBalance, o.balance}, {journal.KeyPayee, o.payee}, {journal.KeyPayeeClean, o.clean}} {
		if e[1] == "" {
			continue
		}
		v, err := validateMeta(e[0], e[1])
		if err != nil {
			return nil, err
		}
		kv = append(kv, [2]string{e[0], v})
	}
	return kv, nil
}

func newAccountMapCmd(g *globals) *cobra.Command {
	o := &mapOpts{}
	cmd := &cobra.Command{
		Use:   "map SIMPLEFIN_ACCOUNT PTA_ACCOUNT",
		Short: "Map a SimpleFIN account to a journal account",
		Long: `Map a SimpleFIN account (ID, or a unique part of its name) to a journal
account. The simplefin-id and any given options are written as metadata on
the account's directive; the directive is created if it does not exist.
Without a journal, the mapping is stored in the profile config.`,
		Example: `  simplefin-go account map "Checking" Assets:Bank:Checking --pending true
  simplefin-go account map ACT-123 Liabilities:Card:Visa --balance true --start 2026-01-01`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			j, err := a.LoadJournal()
			if err != nil {
				return fmt.Errorf("reading journal: %w", err)
			}
			maps, accts, err := a.Mappings(j)
			if err != nil {
				return err
			}
			ac, err := resolveAccount(accts, maps, args[0])
			if err != nil {
				return err
			}
			target := args[1]
			kv, err := o.kv()
			if err != nil {
				return err
			}
			if j == nil {
				s := a.Profile.Account(ac.ID)
				s.Alias = target
				for _, e := range kv {
					if err := s.Set(accountMetaToConfig[e[0]], e[1]); err != nil {
						return err
					}
				}
				if err := a.Save(); err != nil {
					return err
				}
				fmt.Fprintf(a.Err, "Mapped %s → %s (stored in profile config)\n", ac.DisplayName(), target)
				return nil
			}
			start, err := parseDateFlag(o.start)
			if err != nil {
				return err
			}
			p := j.NewPatch()
			planMapping(a, j, p, ac, target, append([][2]string{{journal.KeyID, ac.ID}}, kv...), start, o.opening)
			_, err = confirmAndWrite(a, p, o.dry, "Write this mapping to your journal?")
			return err
		},
	}
	o.flags(cmd)
	cmd.Flags().StringVar(&o.start, "start", "", "open/start date for a new account (default: earliest cached transaction)")
	cmd.Flags().BoolVar(&o.opening, "opening-balance", false, "for a new account, add an opening balance so its balance matches the bank")
	return cmd
}

// planMapping adds the edits that map SimpleFIN account ac to PTA account
// target: unmapping any other directive that holds the ID, and creating the
// directive if needed.
func planMapping(a *app.App, j *journal.Journal, p *journal.Patch, ac model.Account, target string, kv [][2]string, start time.Time, opening bool) {
	for name, d := range j.Accounts {
		if name != target && d.Meta[journal.KeyID] == ac.ID {
			p.SetAccountMeta(d, [][2]string{{journal.KeyID, ""}})
		}
	}
	if d := j.Accounts[target]; d != nil {
		p.SetAccountMeta(d, kv)
		return
	}
	if start.IsZero() {
		start = earliestTxn(a, ac.ID)
	}
	if start.IsZero() {
		start = model.Day(time.Now()).AddDate(0, 0, -a.Profile.StartDays())
	}
	na := journal.NewAccount{Account: target, OpenDate: start, Commodity: ac.Commodity(a.Profile.Commodity()), Meta: kv}
	if opening {
		ob := openingBalance(a, ac, start)
		na.Opening = &ob
	}
	if j.Format != journal.Beancount {
		na.Meta = append(na.Meta, [2]string{journal.KeyStart, start.Format("2006-01-02")})
	}
	p.AddAccount(na)
}

func newAccountSetCmd(g *globals) *cobra.Command {
	var dry bool
	cmd := &cobra.Command{
		Use:   "set SIMPLEFIN_ACCOUNT KEY=VALUE...",
		Short: "Change per-account settings",
		Long: `Change per-account settings. Sync settings are written to the journal's
account directive (when the account is mapped there); export settings are
stored in the profile config. An empty value removes a setting.

Sync settings (journal metadata):
  pending=true|false        include pending transactions (written with the ! flag)
  date=posted|transacted    which SimpleFIN date to use
  contra=ACCOUNT            fallback contra account
  balance=true|false        emit balance assertions
  payee=payee|description|memo
  payee-clean=REGEX         text removed from payees
  start=YYYY-MM-DD          ignore transactions before this date

Export settings (profile config):
  type=checking|savings|creditcard|moneymarket|creditline|cash|asset|liability|investment
  bank_id=ROUTING  acct_id=ID  intu_bid=BID  alias=PTA:Account`,
		Example: `  simplefin-go account set Checking pending=true date=transacted
  simplefin-go account set Visa type=creditcard balance=true`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			j, err := a.LoadJournal()
			if err != nil {
				return fmt.Errorf("reading journal: %w", err)
			}
			maps, accts, err := a.Mappings(j)
			if err != nil {
				return err
			}
			ac, err := resolveAccount(accts, maps, args[0])
			if err != nil {
				return err
			}
			m := maps[ac.ID]
			var kv [][2]string
			cfgChanged := false
			for _, arg := range args[1:] {
				k, v, ok := strings.Cut(arg, "=")
				if !ok {
					return fmt.Errorf("expected KEY=VALUE, got %q", arg)
				}
				if mk, isMeta := metaKey(k); isMeta && mk != journal.KeyID {
					v, err := validateMeta(mk, v)
					if err != nil {
						return err
					}
					if j != nil && m != nil && m.FromJournal {
						kv = append(kv, [2]string{mk, v})
						continue
					}
					ck, ok := accountMetaToConfig[mk]
					if !ok {
						return fmt.Errorf("%s can only be set on journal-mapped accounts", k)
					}
					k = ck
				}
				if err := a.Profile.Account(ac.ID).Set(strings.ReplaceAll(k, "-", "_"), v); err != nil {
					return err
				}
				cfgChanged = true
			}
			if cfgChanged {
				if err := a.Save(); err != nil {
					return err
				}
				fmt.Fprintf(a.Err, "Updated profile settings for %s\n", ac.DisplayName())
			}
			if len(kv) > 0 {
				p := j.NewPatch()
				p.SetAccountMeta(j.Accounts[m.Account], kv)
				_, err := confirmAndWrite(a, p, dry, "Update this account's metadata?")
				return err
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dry, "dry-run", false, "show the diff only")
	return cmd
}

func newAccountUnmapCmd(g *globals) *cobra.Command {
	var dry bool
	cmd := &cobra.Command{
		Use:   "unmap SIMPLEFIN_ACCOUNT",
		Short: "Stop syncing a SimpleFIN account (removes its simplefin-id)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			j, err := a.LoadJournal()
			if err != nil {
				return fmt.Errorf("reading journal: %w", err)
			}
			maps, accts, err := a.Mappings(j)
			if err != nil {
				return err
			}
			ac, err := resolveAccount(accts, maps, args[0])
			if err != nil {
				return err
			}
			if s := a.Profile.Accounts[ac.ID]; s != nil && s.Alias != "" {
				s.Alias = ""
				if err := a.Save(); err != nil {
					return err
				}
			}
			if j == nil {
				return nil
			}
			p := j.NewPatch()
			var names []string
			for n := range j.Accounts {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				if d := j.Accounts[n]; d.Meta[journal.KeyID] == ac.ID {
					p.SetAccountMeta(d, [][2]string{{journal.KeyID, ""}})
				}
			}
			_, err = confirmAndWrite(a, p, dry, "Remove the mapping?")
			return err
		},
	}
	cmd.Flags().BoolVar(&dry, "dry-run", false, "show the diff only")
	return cmd
}

// accountInfos builds export metadata for accounts.
func accountInfos(p *config.Profile, accts []model.Account, maps map[string]*pipeline.Mapping) []export.AccountInfo {
	var out []export.AccountInfo
	for _, ac := range accts {
		info := export.AccountInfo{Account: ac, Type: export.GuessType(ac), Label: ac.DisplayName()}
		if s := p.Accounts[ac.ID]; s != nil {
			if s.Type != "" {
				info.Type = s.Type
			}
			info.BankID, info.AcctID, info.IntuBID = s.BankID, s.AcctID, s.IntuBID
		}
		if info.IntuBID == "" {
			info.IntuBID = p.QFX.IntuBID
		}
		if m := maps[ac.ID]; m != nil {
			info.Label = m.Account
		}
		out = append(out, info)
	}
	return out
}
