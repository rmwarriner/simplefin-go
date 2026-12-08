package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/rmwarriner/simplefin-go/internal/app"
	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/export"
	"github.com/rmwarriner/simplefin-go/internal/journal"
	"github.com/rmwarriner/simplefin-go/internal/model"
	"github.com/rmwarriner/simplefin-go/internal/simplefin"
	"github.com/rmwarriner/simplefin-go/internal/ui"
)

type setupOpts struct {
	token, format, journalPath, target string
	skipMapping, yes                   bool
}

func newSetupCmd(g *globals) *cobra.Command {
	o := &setupOpts{}
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Guided setup: connect to SimpleFIN, choose a journal, map accounts",
		Long: `Guided setup. Every step can be re-run safely:

  1. Connect: paste a SimpleFIN setup token (from beta-bridge.simplefin.org).
     The resulting access URL is stored in your OS keychain.
  2. Journal: choose Beancount, hledger, Ledger (or exports only) and your
     main journal file.
  3. Accounts: map each SimpleFIN account to a journal account and choose its
     options. The wizard writes simplefin-* metadata onto the account
     directives, showing a diff first and keeping FILE.bak.

The token and journal can also be passed as flags for scripted setups.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, true)
			if err != nil {
				return err
			}
			defer a.Close()
			return runSetup(cmd, a, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.token, "token", "", "SimpleFIN setup token (otherwise prompted)")
	f.StringVar(&o.format, "format", "", "PTA format: beancount, hledger, ledger or none")
	f.StringVar(&o.journalPath, "journal", "", "main journal file")
	f.StringVar(&o.target, "target", "", "file new transactions are appended to (default: the journal)")
	f.BoolVar(&o.skipMapping, "skip-mapping", false, "don't walk through account mapping")
	f.BoolVarP(&o.yes, "yes", "y", false, "write journal changes without asking")
	return cmd
}

func runSetup(cmd *cobra.Command, a *app.App, o *setupOpts) error {
	interactive := ui.Interactive()
	fmt.Fprintf(a.Err, "Setting up profile %q\n\n", a.ProfileName)

	// 1. Credentials.
	existing, src, credErr := a.Creds.Get(a.ProfileName)
	needToken := credErr != nil || o.token != ""
	if credErr == nil && o.token == "" && interactive {
		keep, err := ui.Confirm("Keep the existing SimpleFIN connection?",
			fmt.Sprintf("%s (stored in %s)", simplefin.Redacted(existing), src), true)
		if err != nil {
			return err
		}
		needToken = !keep
	}
	if needToken {
		token := o.token
		if token == "" {
			if !interactive {
				return errors.New("no SimpleFIN credentials: pass --token SETUP_TOKEN")
			}
			var err error
			token, err = ui.Password("Paste your SimpleFIN setup token",
				"Get one at https://beta-bridge.simplefin.org (My Account → New connection). Tokens can only be used once.",
				func(s string) error {
					_, err := simplefin.DecodeSetupToken(s)
					return err
				})
			if err != nil {
				return err
			}
		}
		fmt.Fprintln(a.Err, "Claiming setup token…")
		access, err := a.Client.Claim(cmd.Context(), token)
		if err != nil {
			return err
		}
		where, err := a.Creds.Set(a.ProfileName, access)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.Err, "Connected. Access URL stored in %s.\n", where)
	}
	if err := a.Save(); err != nil {
		return err
	}

	// 2. Journal.
	if err := setupJournal(a, o, interactive); err != nil {
		return err
	}
	if err := a.Save(); err != nil {
		return err
	}

	// Fetch accounts (uses the cache when fresh).
	j, err := a.LoadJournal()
	if err != nil {
		return fmt.Errorf("reading journal: %w", err)
	}
	// Setup's first download is something the user asked for, not automatic.
	last, err := a.Cache.LastRequest(a.ProfileName)
	if err != nil {
		return err
	}
	r, err := a.Fetch(cmd.Context(), app.FetchOptions{Journal: j, Refresh: needToken || last.IsZero()})
	if err != nil {
		return err
	}
	printFetch(a, r)

	// 3. Accounts.
	if !o.skipMapping && interactive {
		if j != nil {
			if err := setupMappings(a, j, o); err != nil {
				return err
			}
		}
		if err := setupExportTypes(a, j); err != nil {
			return err
		}
	} else if !interactive && !o.skipMapping {
		fmt.Fprintln(a.Err, "Not a terminal: map accounts with `simplefin-go account map`.")
	}
	fmt.Fprintln(a.Err, "\nSetup complete. Next steps:")
	if a.HasJournal() {
		fmt.Fprintln(a.Err, "  simplefin-go sync --dry-run   # preview what would be added")
		fmt.Fprintln(a.Err, "  simplefin-go sync             # append to your journal")
	}
	fmt.Fprintln(a.Err, "  simplefin-go export -f qfx -o bank.qfx")
	fmt.Fprintln(a.Err, "  simplefin-go rule add 'AMAZON' Expenses:Shopping")
	return nil
}

func setupJournal(a *app.App, o *setupOpts, interactive bool) error {
	p := a.Profile
	format := o.format
	if format == "" && interactive {
		def := p.Format
		if def == "" {
			def = "beancount"
		}
		var err error
		format, err = ui.Select("Which plain-text accounting format do you use?", "", []ui.Choice[string]{
			{Label: "Beancount", Value: "beancount"},
			{Label: "hledger", Value: "hledger"},
			{Label: "Ledger", Value: "ledger"},
			{Label: "None: only export files (OFX/QFX/QIF/CSV/JSON)", Value: "none"},
		}, def)
		if err != nil {
			return err
		}
	}
	if format == "" {
		return nil // keep current
	}
	if format == "none" {
		p.Format, p.Journal, p.Target = "", "", ""
		return nil
	}
	if _, err := journal.ParseFormat(format); err != nil {
		return err
	}
	p.Format = format
	path := o.journalPath
	if path == "" && interactive {
		def := p.Journal
		if def == "" {
			def = guessJournal(format)
		}
		var err error
		path, err = ui.Input("Main journal file", "Includes are followed, so point this at your top-level file.", def, func(s string) error {
			if strings.TrimSpace(s) == "" {
				return errors.New("required")
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if path != "" {
		if err := p.Set("journal", path); err != nil {
			return err
		}
	}
	if p.Journal == "" {
		return errors.New("a journal file is required for PTA syncing (pass --journal)")
	}
	if _, err := os.Stat(p.Journal); os.IsNotExist(err) {
		if interactive {
			ok, err := ui.Confirm(p.Journal+" does not exist. Create it when the first changes are written?", "", true)
			if err != nil {
				return err
			}
			if !ok {
				return ui.ErrAborted
			}
		}
	} else if _, err := journal.Load(journal.Format(format), p.Journal); err != nil {
		return fmt.Errorf("could not read %s: %w", p.Journal, err)
	}
	target := o.target
	if target == "" && interactive {
		var err error
		target, err = ui.Input("Append new transactions to", "Use a separate file (e.g. imports.beancount) if you prefer; it will be included from the journal.", p.TargetFile(), nil)
		if err != nil {
			return err
		}
	}
	if target != "" {
		abs, _ := filepath.Abs(config.ExpandHome(target))
		if abs == p.Journal {
			p.Target = ""
		} else if err := p.Set("target", target); err != nil {
			return err
		}
	}
	return nil
}

func guessJournal(format string) string {
	home, _ := os.UserHomeDir()
	if v := os.Getenv("LEDGER_FILE"); v != "" && format != "beancount" {
		return v
	}
	if format == "beancount" {
		return filepath.Join(home, "finances", "main.beancount")
	}
	if format == "hledger" {
		return filepath.Join(home, ".hledger.journal")
	}
	return filepath.Join(home, "finances", "main.ledger")
}

const (
	choiceNew  = "\x00new"
	choiceSkip = "\x00skip"
	choiceKeep = "\x00keep"
)

func setupMappings(a *app.App, j *journal.Journal, o *setupOpts) error {
	maps, accts, err := a.Mappings(j)
	if err != nil {
		return err
	}
	if len(accts) == 0 {
		fmt.Fprintln(a.Err, "SimpleFIN returned no accounts.")
		return nil
	}
	var existing []string
	for n, d := range j.Accounts {
		if !d.Closed {
			existing = append(existing, n)
		}
	}
	sort.Strings(existing)
	p := j.NewPatch()
	planned := map[string]bool{} // PTA accounts already used in this session

	fmt.Fprintf(a.Err, "\nMapping %d SimpleFIN account(s) to %s accounts.\n", len(accts), j.Format)
	for _, ac := range accts {
		m := maps[ac.ID]
		title := fmt.Sprintf("%s  (balance %s %s)", ac.DisplayName(), ac.Balance.StringFixed(2), ac.Commodity("USD"))
		var choices []ui.Choice[string]
		def := choiceNew
		if m != nil {
			choices = append(choices, ui.Choice[string]{Label: "Keep: " + m.Account, Value: choiceKeep})
			def = choiceKeep
		}
		choices = append(choices, ui.Choice[string]{Label: "＋ New account…", Value: choiceNew})
		for _, n := range existing {
			if m != nil && n == m.Account {
				continue
			}
			if d := j.Accounts[n]; d.Meta[journal.KeyID] != "" && d.Meta[journal.KeyID] != ac.ID {
				continue // mapped to another SimpleFIN account
			}
			choices = append(choices, ui.Choice[string]{Label: n, Value: n})
		}
		choices = append(choices, ui.Choice[string]{Label: "Skip: don't sync this account", Value: choiceSkip})
		pick, err := ui.Select(title, "Which journal account receives these transactions?", choices, def)
		if err != nil {
			return err
		}
		if pick == choiceSkip {
			if m != nil && m.FromJournal {
				drop, err := ui.Confirm("Remove the existing mapping to "+m.Account+"?", "", false)
				if err != nil {
					return err
				}
				if drop {
					p.SetAccountMeta(j.Accounts[m.Account], [][2]string{{journal.KeyID, ""}})
				}
			}
			continue
		}
		target := pick
		if pick == choiceKeep {
			target = m.Account
		}
		var start time.Time
		opening := false
		if pick == choiceNew {
			target, err = ui.InputSuggest("New account name", "", SuggestAccountName(ac), existing, func(s string) error {
				if strings.TrimSpace(s) == "" || !strings.Contains(s, ":") {
					return errors.New("use a full account name like Assets:Bank:Checking")
				}
				if planned[s] {
					return errors.New("already used for another account in this setup")
				}
				return nil
			})
			if err != nil {
				return err
			}
			def := earliestTxn(a, ac.ID)
			if def.IsZero() {
				def = model.Day(time.Now()).AddDate(0, 0, -a.Profile.StartDays())
			}
			label := "Import transactions from (the account's open date)"
			s, err := ui.Input(label, "SimpleFIN usually keeps about 90 days of history.", def.Format("2006-01-02"), func(s string) error {
				_, err := time.Parse("2006-01-02", s)
				return err
			})
			if err != nil {
				return err
			}
			start, _ = time.Parse("2006-01-02", s)
			ob := openingBalance(a, ac, start)
			opening, err = ui.Confirm(fmt.Sprintf("Add an opening balance of %s %s on %s?", ob.StringFixed(2), ac.Commodity("USD"), s),
				"Computed from SimpleFIN's balance minus the transactions since then, so the journal balance matches the bank.", true)
			if err != nil {
				return err
			}
		}
		planned[target] = true
		kv, err := askAccountOptions(a, j, target)
		if err != nil {
			return err
		}
		planMapping(a, j, p, ac, target, append([][2]string{{journal.KeyID, ac.ID}}, kv...), start, opening)
	}

	// Beancount needs open directives for the fallback and clearing accounts.
	if j.Format == journal.Beancount {
		for _, acct := range []string{a.Profile.Contra(), a.Profile.Clearing()} {
			if _, ok := j.Accounts[acct]; !ok && !planned[acct] {
				p.AddAccount(journal.NewAccount{Account: acct, OpenDate: model.Day(time.Now()).AddDate(-1, 0, 0)})
				planned[acct] = true
			}
		}
	}
	// Make sure the target file is included.
	if t := a.Profile.TargetFile(); !included(j, t) {
		rel, err := filepath.Rel(filepath.Dir(j.Root), t)
		if err != nil {
			rel = t
		}
		line := "include " + rel
		if j.Format == journal.Beancount {
			line = "include " + journal.Quote(rel)
		}
		p.Append(j.Root, line)
		if _, err := os.Stat(t); os.IsNotExist(err) {
			p.Append(t, "; Transactions imported by simplefin-go")
		}
	}
	fmt.Fprintln(a.Err)
	_, err = confirmAndWrite(a, p, o.yes, false, "Write these changes to your journal?")
	return err
}

func askAccountOptions(a *app.App, j *journal.Journal, target string) ([][2]string, error) {
	cur := map[string]string{}
	if d := j.Accounts[target]; d != nil {
		cur = d.Meta
	}
	pending := cur[journal.KeyPending] == "true"
	pending, err := ui.Confirm("Include PENDING transactions for "+target+"?",
		"They are written with the ! flag and upgraded to * once they post.", pending)
	if err != nil {
		return nil, err
	}
	dateField := cur[journal.KeyDate]
	if dateField == "" {
		dateField = "posted"
	}
	dateField, err = ui.Select("Which date should entries use?", "", []ui.Choice[string]{
		{Label: "Posted date (when it cleared the bank)", Value: "posted"},
		{Label: "Transaction date (when you made the purchase), if the bank provides it", Value: "transacted"},
	}, dateField)
	if err != nil {
		return nil, err
	}
	contra := cur[journal.KeyContra]
	if contra == "" {
		contra = a.Profile.Contra()
	}
	contra, err = ui.Input("Fallback contra account", "Used when no rule, transfer or history match is found.", contra, func(s string) error {
		if !strings.Contains(s, ":") {
			return errors.New("use a full account name")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	balance := cur[journal.KeyBalance] == "true"
	balance, err = ui.Confirm("Add balance assertions from SimpleFIN's reported balance?",
		"Useful for catching missing transactions; may fail if pending items or dates differ from the bank's view.", balance)
	if err != nil {
		return nil, err
	}
	payee := cur[journal.KeyPayee]
	if payee == "" {
		payee = "payee"
	}
	payee, err = ui.Select("Which field should become the payee?", "", []ui.Choice[string]{
		{Label: "Payee (cleaned-up merchant name, when the bank provides one)", Value: "payee"},
		{Label: "Description (raw bank text)", Value: "description"},
		{Label: "Memo", Value: "memo"},
	}, payee)
	if err != nil {
		return nil, err
	}
	kv := [][2]string{
		{journal.KeyPending, fmt.Sprint(pending)},
		{journal.KeyDate, dateField},
		{journal.KeyBalance, fmt.Sprint(balance)},
		{journal.KeyPayee, payee},
	}
	if contra != a.Profile.Contra() || cur[journal.KeyContra] != "" {
		kv = append(kv, [2]string{journal.KeyContra, contra})
	}
	return kv, nil
}

func setupExportTypes(a *app.App, j *journal.Journal) error {
	ok, err := ui.Confirm("Review account types for OFX/QFX/QIF exports?",
		"Types are guessed from account names; you can change them later with `account set NAME type=…`.", j == nil)
	if err != nil || !ok {
		return err
	}
	accts, err := a.Cache.Accounts(a.ProfileName)
	if err != nil {
		return err
	}
	types := []ui.Choice[string]{
		{Label: "Checking", Value: "checking"}, {Label: "Savings", Value: "savings"},
		{Label: "Credit card", Value: "creditcard"}, {Label: "Money market", Value: "moneymarket"},
		{Label: "Line of credit", Value: "creditline"}, {Label: "Cash", Value: "cash"},
		{Label: "Investment", Value: "investment"}, {Label: "Other asset", Value: "asset"},
		{Label: "Loan / other liability", Value: "liability"},
	}
	for _, ac := range accts {
		def := export.GuessType(ac)
		if s := a.Profile.Accounts[ac.ID]; s != nil && s.Type != "" {
			def = s.Type
		}
		t, err := ui.Select(ac.DisplayName(), "Account type", types, def)
		if err != nil {
			return err
		}
		a.Profile.Account(ac.ID).Type = t
	}
	return a.Save()
}
