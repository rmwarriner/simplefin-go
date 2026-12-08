package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/rmwarriner/simplefin-go/internal/app"
	"github.com/rmwarriner/simplefin-go/internal/cache"
	"github.com/rmwarriner/simplefin-go/internal/export"
	"github.com/rmwarriner/simplefin-go/internal/journal"
	"github.com/rmwarriner/simplefin-go/internal/model"
	"github.com/rmwarriner/simplefin-go/internal/pipeline"
)

// ExportFormats lists the export formats.
var ExportFormats = []string{"csv", "tsv", "json", "json-raw", "qif", "ofx", "ofx2", "qfx", "beancount", "hledger", "ledger"}

type exportOpts struct {
	format, output, since, until, dateField, payeeField, columns, dateFormat string
	accounts                                                                 []string
	pending, noHeader, noFetch, refresh                                      bool
}

func newExportCmd(g *globals) *cobra.Command {
	o := &exportOpts{}
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export cached transactions as CSV, JSON, QIF, OFX, QFX or a PTA journal",
		Long: `Export transactions from the local cache. Exports are stateless: they
never modify your journal and do no duplicate detection (use sync for that).

Formats:
  csv, tsv     columns selectable with --columns
  json         normalized JSON;  json-raw  SimpleFIN's original JSON
  qif          one !Account section per account (types from 'account set type=')
  ofx          OFX 1.02 (SGML);  ofx2  OFX 2.2 (XML)
  qfx          Quicken QFX (OFX 1.02 + INTU.BID; set with 'config set qfx.intu_bid')
  beancount, hledger, ledger   journal text using your rules and mappings

Pending transactions are excluded unless --pending is given.`,
		Example: `  simplefin-go export -f qfx --account Checking --since 2026-11-01 -o checking.qfx
  simplefin-go export -f csv --columns date,payee,amount --date-format 01/02/2006
  simplefin-go export -f ledger --since 30d`,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			return runExport(cmd, a, o)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&o.format, "format", "f", "csv", "output format: "+strings.Join(ExportFormats, ", "))
	f.StringVarP(&o.output, "output", "o", "", "write to this file instead of stdout")
	f.StringSliceVarP(&o.accounts, "account", "a", nil, "only these accounts (ID, mapped name or part of the name); repeatable")
	f.StringVar(&o.since, "since", "", "start date (YYYY-MM-DD or 30d/8w/3m)")
	f.StringVar(&o.until, "until", "", "end date, exclusive (YYYY-MM-DD)")
	f.BoolVar(&o.pending, "pending", false, "include pending transactions")
	f.StringVar(&o.dateField, "date", "posted", "date to use: posted or transacted")
	f.StringVar(&o.payeeField, "payee", "payee", "payee source: payee, description or memo")
	f.StringVar(&o.columns, "columns", "", "CSV columns: "+strings.Join(export.CSVColumns, ","))
	f.StringVar(&o.dateFormat, "date-format", "2006-01-02", "CSV date format (Go layout, e.g. 01/02/2006)")
	f.BoolVar(&o.noHeader, "no-header", false, "omit the CSV header row")
	f.BoolVar(&o.noFetch, "no-fetch", false, "use cached data only")
	f.BoolVar(&o.refresh, "refresh", false, "download even if the cache is fresh")
	return cmd
}

func runExport(cmd *cobra.Command, a *app.App, o *exportOpts) error {
	format := strings.ToLower(o.format)
	valid := false
	for _, f := range ExportFormats {
		valid = valid || f == format
	}
	if !valid {
		return fmt.Errorf("unknown format %q (want one of %s)", o.format, strings.Join(ExportFormats, ", "))
	}
	if o.dateField != "posted" && o.dateField != "transacted" {
		return errors.New("--date must be posted or transacted")
	}
	j, err := a.LoadJournal()
	if err != nil {
		fmt.Fprintln(a.Err, "warning: could not read journal (mappings ignored):", err)
		j = nil
	}
	if !o.noFetch {
		r, err := a.Fetch(cmd.Context(), app.FetchOptions{Refresh: o.refresh, Journal: j})
		if err != nil {
			if !errors.Is(err, app.ErrBudget) {
				return err
			}
			fmt.Fprintln(a.Err, "warning:", err, "— using cached data")
		} else if !r.FromCache || r.Note != "" {
			printFetch(a, r)
		}
	}
	maps, accts, err := a.Mappings(j)
	if err != nil {
		return err
	}
	if len(accts) == 0 {
		return cache.ErrEmpty
	}
	if len(o.accounts) > 0 {
		var sel []model.Account
		seen := map[string]bool{}
		for _, arg := range o.accounts {
			ac, err := resolveAccount(accts, maps, arg)
			if err != nil {
				return err
			}
			if !seen[ac.ID] {
				seen[ac.ID] = true
				sel = append(sel, ac)
			}
		}
		accts = sel
	}
	since, err := parseDateFlag(o.since)
	if err != nil {
		return err
	}
	until, err := parseDateFlag(o.until)
	if err != nil {
		return err
	}
	var ids []string
	for _, ac := range accts {
		ids = append(ids, ac.ID)
	}
	txns, err := a.Cache.Transactions(a.ProfileName, cache.Query{AccountIDs: ids, Pending: o.pending})
	if err != nil {
		return err
	}
	// Filter on the chosen date field.
	var filtered []model.Transaction
	for _, t := range txns {
		d := t.Date(o.dateField)
		if (!since.IsZero() && d.Before(model.Day(since))) || (!until.IsZero() && !d.Before(model.Day(until))) {
			continue
		}
		filtered = append(filtered, t)
	}

	w := a.Out
	var file *os.File
	if o.output != "" && o.output != "-" {
		file, err = os.OpenFile(o.output, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }() // no-op after the checked Close below
		w = file
	}
	slog.Info("exporting", "format", format, "accounts", len(accts), "transactions", len(filtered), "pending", o.pending)
	bw := bufio.NewWriter(w)
	data := &export.Data{Accounts: accountInfos(a.Profile, accts, maps), Transactions: filtered,
		Start: since, End: until, DateField: o.dateField, PayeeField: o.payeeField}
	switch format {
	case "csv", "tsv":
		co := export.CSVOptions{DateFormat: o.dateFormat, NoHeader: o.noHeader}
		if format == "tsv" {
			co.Delimiter = '\t'
		}
		if o.columns != "" {
			co.Columns = strings.Split(o.columns, ",")
		}
		err = export.WriteCSV(bw, data, co)
	case "json":
		err = export.WriteJSON(bw, data)
	case "json-raw":
		err = export.WriteRawJSON(bw, data)
	case "qif":
		err = export.WriteQIF(bw, data)
	case "ofx":
		err = export.WriteOFX(bw, data, export.OFXOptions{Version: 102, Org: a.Profile.QFX.Org, FID: a.Profile.QFX.FID})
	case "ofx2":
		err = export.WriteOFX(bw, data, export.OFXOptions{Version: 220, Org: a.Profile.QFX.Org, FID: a.Profile.QFX.FID})
	case "qfx":
		if a.Profile.QFX.IntuBID == "" {
			fmt.Fprintln(a.Err, "note: using INTU.BID 3000; if Quicken rejects the file, set your bank's ID with `simplefin-go config set qfx.intu_bid ID`")
		}
		err = export.WriteOFX(bw, data, export.OFXOptions{Version: 102, QFX: true, IntuBID: a.Profile.QFX.IntuBID, Org: a.Profile.QFX.Org, FID: a.Profile.QFX.FID})
	default:
		err = exportPTA(bw, a, format, accts, maps, filtered, o)
	}
	if err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if file != nil {
		// A failed close can mean the data never reached the disk.
		if err := file.Close(); err != nil {
			return err
		}
		fmt.Fprintf(a.Err, "Wrote %d transaction(s) to %s\n", len(filtered), o.output)
	}
	return nil
}

func exportPTA(w io.Writer, a *app.App, format string, accts []model.Account, maps map[string]*pipeline.Mapping, txns []model.Transaction, o *exportOpts) error {
	f, err := journal.ParseFormat(format)
	if err != nil {
		return err
	}
	// Every selected account needs a PTA name; invent one for unmapped accounts.
	full := map[string]*pipeline.Mapping{}
	for _, ac := range accts {
		m := maps[ac.ID]
		if m == nil {
			m = &pipeline.Mapping{SFID: ac.ID, Account: SuggestAccountName(ac), Contra: a.Profile.Contra(),
				DateField: o.dateField, PayeeField: o.payeeField, Commodity: ac.Commodity(a.Profile.Commodity())}
		} else {
			cp := *m
			m = &cp
		}
		m.Pending = o.pending
		m.OpenDate = time.Time{}
		m.Closed = false
		full[ac.ID] = m
	}
	plan := pipeline.Build(pipeline.Input{Journal: journal.Empty(f, "export"), Profile: a.Profile, Mappings: full,
		Accounts: accts, Txns: txns, All: txns, LastBalance: map[string]time.Time{}})
	var ptas []export.PTATxn
	for _, p := range plan.New {
		ptas = append(ptas, p.PTA)
	}
	sort.SliceStable(ptas, func(i, j int) bool { return ptas[i].Date.Before(ptas[j].Date) })
	lines := export.RenderPTA(f, ptas, plan.Balances)
	if len(lines) == 0 {
		return nil
	}
	_, err = fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}

var nonAcct = regexp.MustCompile(`[^A-Za-z0-9-]+`)

// AccountComponent turns free text into a valid account name component.
func AccountComponent(s string) string {
	var parts []string
	for _, w := range strings.Fields(nonAcct.ReplaceAllString(s, " ")) {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		parts = append(parts, string(r))
	}
	out := strings.Join(parts, "")
	if out == "" {
		return "Account"
	}
	if !unicode.IsUpper([]rune(out)[0]) && !unicode.IsDigit([]rune(out)[0]) {
		out = "X" + out
	}
	return out
}

// SuggestAccountName proposes a PTA account for a SimpleFIN account.
func SuggestAccountName(ac model.Account) string {
	root := "Assets:Bank"
	switch export.GuessType(ac) {
	case "creditcard", "creditline":
		root = "Liabilities:CreditCard"
	case "liability":
		root = "Liabilities:Loan"
	case "investment":
		root = "Assets:Investment"
	}
	name := root
	if ac.OrgName != "" {
		name += ":" + AccountComponent(ac.OrgName)
	}
	return name + ":" + AccountComponent(ac.Name)
}
