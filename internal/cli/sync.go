package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	"github.com/spf13/cobra"

	"github.com/rmwarriner/simplefin-go/internal/app"
	"github.com/rmwarriner/simplefin-go/internal/cache"
	"github.com/rmwarriner/simplefin-go/internal/export"
	"github.com/rmwarriner/simplefin-go/internal/journal"
	"github.com/rmwarriner/simplefin-go/internal/pipeline"
	"github.com/rmwarriner/simplefin-go/internal/ui"
)

type syncOpts struct {
	dryRun, stdout, noFetch, refresh, force, noInteractive bool
	output, since                                          string
}

func newSyncCmd(g *globals) *cobra.Command {
	o := &syncOpts{}
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Append new transactions to your journal (dedup, pending upgrades, categorization)",
		Long: `Sync downloads new data (when the cache is stale), reads your journal and
appends transactions that are not in it yet.

  • Transactions already imported are recognized by their simplefin-txn ID.
  • Pending entries (flag !) are upgraded in place to * once they post.
  • Hand-entered entries that look like a download (same account and amount,
    within fuzzy_days) are offered for linking instead of importing a
    duplicate. Without a terminal they are skipped and reported.
  • Contra accounts come from rules, transfer pairing (clearing account),
    journal history, then the account's simplefin-contra fallback.

The diff is shown before anything is written, and the files are backed up
first (see simplefin-go backup list).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			return runSync(cmd, a, o)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&o.dryRun, "dry-run", "n", false, "show what would change without writing")
	f.BoolVar(&o.stdout, "stdout", false, "print new transactions instead of writing the journal")
	f.StringVarP(&o.output, "output", "o", "", "append new transactions to this file instead of the configured target")
	f.BoolVar(&o.noFetch, "no-fetch", false, "use cached data only")
	f.BoolVar(&o.refresh, "refresh", false, "download even if the cache is fresh")
	f.BoolVar(&o.force, "force", false, "exceed the daily request cap")
	f.BoolVar(&o.noInteractive, "no-interactive", false, "never prompt; skip possible duplicates")
	f.BoolVar(&showDiff, "show-diff", false, "print the diff even with -y")
	f.StringVar(&o.since, "since", "", "only consider transactions from this date (YYYY-MM-DD or 30d)")
	return cmd
}

func runSync(cmd *cobra.Command, a *app.App, o *syncOpts) error {
	if !a.HasJournal() {
		return errors.New("no journal configured for this profile; run `simplefin-go setup` (or use `export` for one-off output)")
	}
	j, err := a.LoadJournal()
	if err != nil {
		return fmt.Errorf("reading journal: %w", err)
	}
	if !o.noFetch {
		r, err := a.Fetch(cmd.Context(), app.FetchOptions{Refresh: o.refresh, Force: o.force, Journal: j})
		if err != nil {
			if errors.Is(err, app.ErrBudget) {
				fmt.Fprintln(a.Err, "warning:", err, "— using cached data")
			} else {
				return err
			}
		} else {
			printFetch(a, r)
		}
	}
	maps, accts, err := a.Mappings(j)
	if err != nil {
		return err
	}
	if len(maps) == 0 {
		return errors.New("no accounts are mapped yet; run `simplefin-go setup` or `simplefin-go account map`")
	}
	var ids []string
	for id := range maps {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	all, err := a.Cache.Transactions(a.ProfileName, cache.Query{AccountIDs: ids, Pending: true})
	if err != nil {
		return err
	}
	since, err := parseDateFlag(o.since)
	if err != nil {
		return err
	}
	txns := all
	if !since.IsZero() {
		txns = nil
		for _, t := range all {
			if !t.Date("posted").Before(since) {
				txns = append(txns, t)
			}
		}
	}
	states, err := a.Cache.States(a.ProfileName)
	if err != nil {
		return err
	}
	lastBal := map[string]time.Time{}
	covered := map[string]time.Time{}
	for id, s := range states {
		if !s.FetchedFrom.IsZero() {
			covered[id] = s.FetchedFrom
		}
		if !s.LastBalanceDate.IsZero() {
			lastBal[id] = s.LastBalanceDate
		}
	}
	plan := pipeline.Build(pipeline.Input{Journal: j, Profile: a.Profile, Mappings: maps, Accounts: accts,
		Txns: txns, All: all, LastBalance: lastBal, CoveredFrom: covered})
	printPlan(a.Err, plan)

	// Resolve possible duplicates.
	accepted := map[int]int{}
	// -y means no prompts at all; possible duplicates are then skipped and
	// reported, never linked on a guess.
	interactive := ui.Interactive() && !o.noInteractive && !o.stdout && !ui.AssumeYes
	for i, f := range plan.Fuzzy {
		if !interactive {
			fmt.Fprintf(a.Err, "  skipped (possible duplicate): %s\n", describeTxn(f.Prepared))
			for _, c := range f.Candidates {
				note := ""
				if c.Check != "" {
					note = " (check #" + c.Check + ")"
				}
				fmt.Fprintf(a.Err, "      matches %s%s\n", describeEntry(c.Entry, c.Amount), note)
			}
			continue
		}
		choices := []ui.Choice[int]{}
		for k, c := range f.Candidates {
			label := "Same transaction as " + describeEntry(c.Entry, c.Amount)
			if c.Check != "" {
				label += " — check #" + c.Check + " matches"
			}
			choices = append(choices, ui.Choice[int]{Label: label, Value: k})
		}
		choices = append(choices,
			ui.Choice[int]{Label: "Different transaction: import it as new", Value: -1},
			ui.Choice[int]{Label: "Skip for now", Value: -2})
		v, err := ui.Select("Possible duplicate: "+describeTxn(f.Prepared),
			"Linking adds its simplefin-txn ID to your entry instead of importing a copy.", choices, 0)
		if err != nil {
			return err
		}
		if v != -2 {
			accepted[i] = v
		}
	}

	if o.stdout {
		var ptas []export.PTATxn
		for _, p := range plan.New {
			ptas = append(ptas, p.PTA)
		}
		for i, f := range plan.Fuzzy {
			if accepted[i] == -1 {
				ptas = append(ptas, f.Prepared.PTA)
			}
		}
		lines := export.RenderPTA(j.Format, ptas, plan.Balances)
		if len(lines) > 0 {
			fmt.Fprintln(a.Out, strings.Join(lines, "\n"))
		}
		if len(plan.Upgrades) > 0 {
			fmt.Fprintf(a.Err, "note: %d pending upgrade(s) were not applied (--stdout never modifies the journal)\n", len(plan.Upgrades))
		}
		return nil
	}

	target := a.Profile.TargetFile()
	if o.output != "" {
		target, _ = filepath.Abs(o.output)
	}
	if !included(j, target) {
		fmt.Fprintf(a.Err, "warning: %s is not included from %s; add an include directive so your tools see it\n", target, j.Root)
	}
	p := j.NewPatch()
	header := fmt.Sprintf("; simplefin-go sync %s", time.Now().Format("2006-01-02 15:04"))
	written := plan.Apply(p, target, accepted, header)
	addMissingAccounts(j, p, written, maps)
	ok, err := confirmAndWrite(a, p, o.dryRun, "Apply these changes to your journal?")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	now := time.Now()
	balDate := map[string]time.Time{}
	for i, id := range plan.BalanceAccts {
		balDate[id] = plan.Balances[i].Date
	}
	for _, id := range ids {
		if err := a.Cache.MarkSynced(a.ProfileName, id, now, balDate[id]); err != nil {
			return err
		}
	}
	return nil
}

// included reports whether file is part of the journal tree (or will be
// the root).
func included(j *journal.Journal, file string) bool {
	abs, _ := filepath.Abs(file)
	if abs == j.Root {
		return true
	}
	for _, f := range j.Files {
		if f == abs {
			return true
		}
	}
	_, err := os.Stat(j.Root)
	return os.IsNotExist(err)
}

// addMissingAccounts declares contra accounts the journal doesn't know.
// Beancount requires it; for hledger/ledger it is only done when the
// journal already declares accounts beyond the mapped ones (strict users).
func addMissingAccounts(j *journal.Journal, p *journal.Patch, written []pipeline.Prepared, maps map[string]*pipeline.Mapping) {
	if j.Format != journal.Beancount && len(j.Accounts) <= len(maps) {
		return
	}
	first := map[string]time.Time{}
	for _, w := range written {
		c := w.PTA.Contra
		if _, ok := j.Accounts[c]; ok {
			continue
		}
		if d, ok := first[c]; !ok || w.PTA.Date.Before(d) {
			first[c] = w.PTA.Date
		}
	}
	var names []string
	for n := range first {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p.AddAccount(journal.NewAccount{Account: n, OpenDate: first[n]})
	}
}

func printPlan(w io.Writer, pl *pipeline.Plan) {
	reasons := map[string]int{}
	pending := 0
	for _, p := range pl.New {
		reasons[p.Reason]++
		if p.Txn.Pending {
			pending++
		}
	}
	fmt.Fprintf(w, "%d new transaction(s)", len(pl.New))
	if len(pl.New) > 0 {
		var parts []string
		for _, r := range []string{"rule", "transfer", "history", "default"} {
			if reasons[r] > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", reasons[r], r))
			}
		}
		fmt.Fprintf(w, " [%s]", strings.Join(parts, ", "))
		if pending > 0 {
			fmt.Fprintf(w, ", %d PENDING", pending)
		}
	}
	fmt.Fprintf(w, "; %d already imported", pl.Skipped)
	if n := len(pl.Upgrades); n > 0 {
		fmt.Fprintf(w, "; %d pending entr%s to update", n, plural(n, "y", "ies"))
	}
	if n := len(pl.Fuzzy); n > 0 {
		fmt.Fprintf(w, "; %d possible duplicate(s)", n)
	}
	if n := len(pl.Balances); n > 0 {
		fmt.Fprintf(w, "; %d balance assertion(s)", n)
	}
	if pl.BeforeOpen > 0 {
		fmt.Fprintf(w, "; %d before the account's start date (ignored)", pl.BeforeOpen)
	}
	fmt.Fprintln(w, ".")
	for _, s := range pl.StalePending {
		fmt.Fprintf(w, "  note: PENDING %s is no longer reported by the bank (cancelled or re-issued); review it\n", describeEntry(s.Entry, entryAmount(s)))
	}
	for _, m := range pl.Warnings {
		fmt.Fprintln(w, "warning:", m)
	}
}

func entryAmount(r journal.Ref) (out decimal.Decimal) {
	p := r.Posting
	if p == nil && len(r.Entry.Postings) > 0 {
		p = r.Entry.Postings[0]
	}
	if p != nil {
		if a, ok := r.Entry.AmountOf(p); ok {
			return a
		}
	}
	return decimal.Decimal{}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func describeTxn(p pipeline.Prepared) string {
	status := ""
	if p.Txn.Pending {
		status = " [PENDING]"
	}
	return fmt.Sprintf("%s %s %s %s%s", p.PTA.Date.Format("2006-01-02"), p.Map.Account, journal.FormatAmount(p.Txn.Amount), p.PTA.Payee, status)
}

func describeEntry(e *journal.Entry, amt decimal.Decimal) string {
	payee := e.Payee
	if payee == "" {
		payee = e.Narration
	}
	return fmt.Sprintf("%s %s %s (%s:%d)", e.Date.Format("2006-01-02"), journal.FormatAmount(amt), payee, shortPath(e.File), e.Line+1)
}

func shortPath(p string) string {
	if wd, err := os.Getwd(); err == nil {
		if r, err := filepath.Rel(wd, p); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
	}
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h) {
		return "~" + p[len(h):]
	}
	return p
}

// cacheQuery selects posted transactions for accounts.
func cacheQuery(ids ...string) cache.Query { return cache.Query{AccountIDs: ids} }
