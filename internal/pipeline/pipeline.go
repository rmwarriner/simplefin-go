// Package pipeline turns cached SimpleFIN data plus a parsed journal into a
// sync plan: new entries to append, pending entries to upgrade, possible
// duplicates to confirm, and balance assertions.
package pipeline

import (
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rmwarriner/simplefin-go/internal/categorize"
	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/export"
	"github.com/rmwarriner/simplefin-go/internal/journal"
	"github.com/rmwarriner/simplefin-go/internal/logx"
	"github.com/rmwarriner/simplefin-go/internal/model"
)

// Mapping is the effective configuration for one SimpleFIN account.
type Mapping struct {
	SFID        string
	Account     string // PTA account name
	Pending     bool
	DateField   string // posted | transacted
	Contra      string
	Balance     bool
	PayeeField  string // payee | description | memo
	PayeeClean  *regexp.Regexp
	Commodity   string
	OpenDate    time.Time // zero if unknown
	Closed      bool
	FromJournal bool
}

// Mappings resolves account settings from journal metadata, falling back to
// the profile's per-account config and then to defaults.
func Mappings(j *journal.Journal, p *config.Profile, accts []model.Account) (map[string]*Mapping, []string) {
	out := map[string]*Mapping{}
	var warnings []string
	byID := map[string]model.Account{}
	for _, a := range accts {
		byID[a.ID] = a
	}
	build := func(id, acct string, meta map[string]string, open time.Time, closed, fromJ bool) {
		cfg := p.Accounts[id]
		if cfg == nil {
			cfg = &config.AccountSettings{}
		}
		m := &Mapping{SFID: id, Account: acct, OpenDate: open, Closed: closed, FromJournal: fromJ,
			Contra: p.Contra(), DateField: "posted", PayeeField: "payee"}
		if cfg.Pending != nil {
			m.Pending = *cfg.Pending
		}
		if cfg.Balance != nil {
			m.Balance = *cfg.Balance
		}
		if cfg.DateField != "" {
			m.DateField = cfg.DateField
		}
		if cfg.Contra != "" {
			m.Contra = cfg.Contra
		}
		if cfg.PayeeField != "" {
			m.PayeeField = cfg.PayeeField
		}
		clean := cfg.PayeeClean
		if v, ok := meta[journal.KeyPending]; ok {
			m.Pending, _ = strconv.ParseBool(v)
		}
		if v, ok := meta[journal.KeyBalance]; ok {
			m.Balance, _ = strconv.ParseBool(v)
		}
		if v := meta[journal.KeyDate]; v == "posted" || v == "transacted" {
			m.DateField = v
		}
		if v := meta[journal.KeyContra]; v != "" {
			m.Contra = v
		}
		if v := meta[journal.KeyPayee]; v == "payee" || v == "description" || v == "memo" {
			m.PayeeField = v
		}
		if v := meta[journal.KeyPayeeClean]; v != "" {
			clean = v
		}
		if v := meta[journal.KeyStart]; v != "" {
			if t, err := time.Parse("2006-01-02", v); err == nil && (m.OpenDate.IsZero() || t.After(m.OpenDate)) {
				m.OpenDate = t
			}
		}
		if clean != "" {
			re, err := regexp.Compile(clean)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s: invalid payee cleanup regex: %v", acct, err))
			} else {
				m.PayeeClean = re
			}
		}
		m.Commodity = model.CommodityFor(byID[id].Currency, p.Commodity())
		if prev, dup := out[id]; dup {
			warnings = append(warnings, fmt.Sprintf("SimpleFIN account %s is mapped to both %s and %s; using %s", id, prev.Account, acct, prev.Account))
			return
		}
		out[id] = m
		slog.Debug("mapping", "simplefin_id", id, "account", acct, "from_journal", fromJ, "pending", m.Pending,
			"date", m.DateField, "contra", m.Contra, "balance", m.Balance, "payee", m.PayeeField, "start", fmtDay(m.OpenDate), "closed", closed)
	}
	if j != nil {
		names := make([]string, 0, len(j.Accounts))
		for n := range j.Accounts {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			d := j.Accounts[n]
			if id := d.Meta[journal.KeyID]; id != "" {
				build(id, d.Account, d.Meta, d.OpenDate, d.Closed, true)
			}
		}
	}
	// Accounts mapped only in config (no journal, or journal-less exports).
	ids := make([]string, 0, len(p.Accounts))
	for id := range p.Accounts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, ok := out[id]; ok || p.Accounts[id].Alias == "" {
			continue
		}
		build(id, p.Accounts[id].Alias, nil, time.Time{}, false, false)
	}
	return out, warnings
}

// Prepared is a new transaction ready to write.
type Prepared struct {
	Txn    model.Transaction
	Map    *Mapping
	PTA    export.PTATxn
	Reason string // rule | transfer | history | default
}

// Upgrade is an existing journal entry to update.
type Upgrade struct {
	Txn     model.Transaction
	Map     *Mapping
	Ref     journal.Ref
	Posting *journal.Posting
	NewID   string // set when the pending entry had a different ID
	Kind    string // posted | changed | reidentified
}

// Candidate is a possible duplicate of a downloaded transaction among
// hand-entered entries.
type Candidate struct {
	Entry   *journal.Entry
	Posting *journal.Posting
	Amount  decimal.Decimal
	Check   string // check number found on both sides, when they agree
}

// Fuzzy is a downloaded transaction with possible hand-entered duplicates.
type Fuzzy struct {
	Prepared   Prepared
	Candidates []Candidate
}

// Plan is the result of planning a sync.
type Plan struct {
	New          []Prepared
	Upgrades     []Upgrade
	Fuzzy        []Fuzzy
	StalePending []journal.Ref // pending entries whose transaction vanished
	Balances     []export.PTABalance
	BalanceAccts []string // SimpleFIN IDs with an emitted balance
	Skipped      int      // already imported, unchanged
	BeforeOpen   int      // dated before the account's open date
	Warnings     []string
}

// Input is everything Build needs.
type Input struct {
	Journal  *journal.Journal
	Profile  *config.Profile
	Mappings map[string]*Mapping
	Accounts []model.Account
	// Txns are cached transactions (pending included) for mapped accounts in the sync window.
	Txns []model.Transaction
	// All is every cached transaction for mapped accounts (for transfer pairing and pending-vanished checks).
	All []model.Transaction
	// LastBalance is the last emitted balance date per SimpleFIN account.
	LastBalance map[string]time.Time
	// CoveredFrom is, per SimpleFIN account, the oldest date the cache holds
	// complete data for. A pending entry only counts as vanished upstream if
	// it is dated inside that window.
	CoveredFrom map[string]time.Time
}

// Build computes a sync plan. It does not touch the filesystem.
func Build(in Input) *Plan {
	pl := &Plan{}
	j := in.Journal
	known := map[string]model.Transaction{}
	for _, t := range in.All {
		known[t.Key()] = t
	}
	for _, t := range in.Txns {
		known[t.Key()] = t
	}

	// Journal-side indexes.
	usedEntries := map[*journal.Entry]bool{}
	mappedAccts := map[string]*Mapping{}
	for _, m := range in.Mappings {
		mappedAccts[m.Account] = m
	}
	// Pending SimpleFIN entries whose ID no longer exists upstream.
	type pendRef struct {
		id  string
		ref journal.Ref
	}
	var vanished []pendRef
	for id, ref := range j.IDs {
		if !ref.Entry.Pending() {
			continue
		}
		if _, ok := known[id]; ok {
			continue
		}
		acct, _, _ := strings.Cut(id, "/")
		if from, ok := in.CoveredFrom[acct]; !ok || ref.Entry.Date.Before(model.Day(from)) {
			continue // older than the cache: absence proves nothing
		}
		vanished = append(vanished, pendRef{id, ref})
	}
	sort.Slice(vanished, func(a, b int) bool { return vanished[a].id < vanished[b].id })
	reidentified := map[string]bool{}

	hist := categorize.NewHistory()
	if in.Profile.UseHistory() {
		for _, e := range j.Entries {
			var bank bool
			for _, p := range e.Postings {
				if mappedAccts[p.Account] != nil {
					bank = true
				}
			}
			if !bank {
				continue
			}
			payee := e.Payee
			if payee == "" {
				payee = e.Narration
			}
			for _, p := range e.Postings {
				if mappedAccts[p.Account] == nil {
					hist.Add(payee, p.Account)
				}
			}
		}
	}
	rules := categorize.Compile(in.Profile.Rules)
	dateOf := func(t model.Transaction) time.Time {
		if m := in.Mappings[t.AccountID]; m != nil {
			return model.Day(t.Date(m.DateField))
		}
		return model.Day(t.Date("posted"))
	}

	var fresh []model.Transaction
	for _, t := range in.Txns {
		m := in.Mappings[t.AccountID]
		if m == nil || m.Closed {
			continue
		}
		if !m.OpenDate.IsZero() && dateOf(t).Before(m.OpenDate) {
			logx.Trace("before start date; ignored", "txn", t.Key(), "date", fmtDay(dateOf(t)), "start", fmtDay(m.OpenDate))
			pl.BeforeOpen++
			continue
		}
		if ref, ok := j.IDs[t.Key()]; ok {
			post := ref.Posting
			if post == nil {
				post = ref.Entry.PostingFor(m.Account)
			}
			if u, changed := upgradeFor(t, m, ref, post, dateOf(t)); changed {
				slog.Debug("update existing entry", "txn", t.Key(), "kind", u.Kind, "at", fmt.Sprintf("%s:%d", ref.Entry.File, ref.Entry.Line+1))
				pl.Upgrades = append(pl.Upgrades, u)
			} else {
				logx.Trace("already imported", "txn", t.Key())
				pl.Skipped++
			}
			continue
		}
		if t.Pending && !m.Pending {
			logx.Trace("pending; account excludes pending", "txn", t.Key())
			continue
		}
		// A posted transaction may replace a pending one that changed ID.
		if !t.Pending {
			var hit *pendRef
			for i := range vanished {
				v := &vanished[i]
				if reidentified[v.id] || !strings.HasPrefix(v.id, t.AccountID+"/") {
					continue
				}
				post := v.ref.Posting
				if post == nil {
					post = v.ref.Entry.PostingFor(m.Account)
				}
				if post == nil {
					continue
				}
				amt, ok := v.ref.Entry.AmountOf(post)
				if !ok || !closeAmount(amt, t.Amount) || absDays(v.ref.Entry.Date, dateOf(t)) > in.Profile.Fuzzy() {
					continue
				}
				hit = v
				break
			}
			if hit != nil {
				reidentified[hit.id] = true
				post := hit.ref.Posting
				if post == nil {
					post = hit.ref.Entry.PostingFor(m.Account)
				}
				u, _ := upgradeFor(t, m, hit.ref, post, dateOf(t))
				u.NewID, u.Kind = t.Key(), "reidentified"
				slog.Debug("pending entry posted under a new ID", "old", hit.id, "new", t.Key())
				pl.Upgrades = append(pl.Upgrades, u)
				continue
			}
		}
		fresh = append(fresh, t)
	}
	for _, v := range vanished {
		if !reidentified[v.id] {
			if m := in.Mappings[strings.SplitN(v.id, "/", 2)[0]]; m != nil {
				slog.Debug("pending entry no longer reported by the bank", "txn", v.id)
				pl.StalePending = append(pl.StalePending, v.ref)
			}
		}
	}

	// Transfers: pair against everything cached for mapped accounts.
	var pairPool []model.Transaction
	for _, t := range in.All {
		if in.Mappings[t.AccountID] != nil {
			pairPool = append(pairPool, t)
		}
	}
	transfers := categorize.TransferPairs(fresh, pairPool, in.Profile.TransferWindow(), dateOf)
	for k, v := range transfers {
		logx.Trace("transfer pair", "txn", k, "other", v)
	}

	for _, t := range fresh {
		m := in.Mappings[t.AccountID]
		prep := Prepared{Txn: t, Map: m}
		payee := cleanPayee(t.Field(m.PayeeField), m.PayeeClean)
		narr := narration(t, m.PayeeField)
		contra, reason := "", ""
		if r := categorize.Match(rules, t, m.Account); r != nil {
			contra, reason = r.Account, "rule"
			if r.Payee != "" {
				payee = r.Payee
			}
		} else if _, ok := transfers[t.Key()]; ok {
			contra, reason = in.Profile.Clearing(), "transfer"
		} else if g := hist.Guess(payee, nil); g != "" {
			contra, reason = g, "history"
		} else {
			contra, reason = m.Contra, "default"
		}
		if contra == m.Account {
			contra, reason = m.Contra, "default"
		}
		prep.Reason = reason
		logx.Trace("categorized", "txn", t.Key(), "payee", payee, "contra", contra, "reason", reason)
		flag := "*"
		if t.Pending {
			flag = "!"
		}
		prep.PTA = export.PTATxn{
			Date: dateOf(t), Flag: flag, Payee: payee, Narration: narr,
			Account: m.Account, Amount: t.Amount, Commodity: m.Commodity, Contra: contra, ID: t.Key(),
		}
		// Fuzzy duplicates among hand-entered entries (no SimpleFIN ID on this account's posting).
		var cands []Candidate
		bankCheck := TxnCheckNumber(t)
		for _, e := range j.Entries {
			if usedEntries[e] {
				continue
			}
			check, ok := matchWindow(e, dateOf(t), bankCheck, in.Profile)
			if !ok {
				continue
			}
			for _, p := range e.Postings {
				if p.Account != m.Account || p.Meta[journal.KeyTxn] != "" {
					continue
				}
				if e.Meta[journal.KeyTxn] != "" && len(e.IDs()) > 0 {
					continue
				}
				amt, ok := e.AmountOf(p)
				if ok && amt.Equal(t.Amount) {
					cands = append(cands, Candidate{Entry: e, Posting: p, Amount: amt, Check: check})
				}
			}
		}
		if len(cands) > 0 {
			sort.SliceStable(cands, func(a, b int) bool {
				if (cands[a].Check != "") != (cands[b].Check != "") {
					return cands[a].Check != "" // a matching check number first
				}
				return absDays(cands[a].Entry.Date, dateOf(t)) < absDays(cands[b].Entry.Date, dateOf(t))
			})
			for _, c := range cands {
				usedEntries[c.Entry] = true
			}
			slog.Debug("possible duplicate", "txn", t.Key(), "candidates", len(cands),
				"closest", fmt.Sprintf("%s:%d", cands[0].Entry.File, cands[0].Entry.Line+1))
			pl.Fuzzy = append(pl.Fuzzy, Fuzzy{Prepared: prep, Candidates: cands})
			continue
		}
		slog.Debug("new transaction", "txn", t.Key(), "date", fmtDay(prep.PTA.Date), "amount", t.Amount.String(),
			"pending", t.Pending, "contra", contra, "reason", reason)
		pl.New = append(pl.New, prep)
	}
	sort.SliceStable(pl.New, func(a, b int) bool {
		x, y := pl.New[a].PTA, pl.New[b].PTA
		if !x.Date.Equal(y.Date) {
			return x.Date.Before(y.Date)
		}
		return x.Account < y.Account
	})

	// Balance assertions.
	for _, a := range in.Accounts {
		m := in.Mappings[a.ID]
		if m == nil || !m.Balance || m.Closed || a.BalanceDate.IsZero() {
			continue
		}
		day := model.Day(a.BalanceDate)
		if last, ok := in.LastBalance[a.ID]; ok && !day.After(model.Day(last)) {
			continue
		}
		if j.Assertions[m.Account+"|"+day.Format("2006-01-02")] {
			continue
		}
		slog.Debug("balance assertion", "account", m.Account, "date", fmtDay(day), "balance", a.Balance.String())
		pl.Balances = append(pl.Balances, export.PTABalance{Date: day, Account: m.Account, Amount: a.Balance, Commodity: m.Commodity})
		pl.BalanceAccts = append(pl.BalanceAccts, a.ID)
	}
	return pl
}

func fmtDay(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Format("2006-01-02")
}

func upgradeFor(t model.Transaction, m *Mapping, ref journal.Ref, post *journal.Posting, date time.Time) (Upgrade, bool) {
	u := Upgrade{Txn: t, Map: m, Ref: ref, Posting: post, Kind: "changed"}
	e := ref.Entry
	changed := false
	if e.Pending() && !t.Pending {
		u.Kind = "posted"
		changed = true
	}
	// Only follow amount/date changes on entries still pending (the bank
	// can adjust them until they post), never on settled ones.
	if e.Pending() {
		if !e.Date.Equal(date) {
			changed = true
		}
		if post != nil {
			if amt, ok := e.AmountOf(post); ok && !amt.Equal(t.Amount) {
				changed = true
			}
		}
	}
	return u, changed
}

func closeAmount(a, b decimal.Decimal) bool {
	if a.Equal(b) {
		return true
	}
	if a.Sign() != b.Sign() {
		return false
	}
	// Allow up to 25% drift (tips, holds settling to final amounts).
	diff := a.Sub(b).Abs()
	return diff.LessThanOrEqual(b.Abs().Mul(decimal.NewFromFloat(0.25)))
}

func absDays(a, b time.Time) int {
	d := model.Day(a).Sub(model.Day(b)).Hours() / 24
	if d < 0 {
		d = -d
	}
	return int(d + 0.5)
}

var spaceRe = regexp.MustCompile(`\s+`)

func cleanPayee(s string, re *regexp.Regexp) string {
	if re != nil {
		s = re.ReplaceAllString(s, "")
	}
	s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
	if s == "" {
		s = "Unknown"
	}
	return s
}

func narration(t model.Transaction, payeeField string) string {
	payee := t.Field(payeeField)
	for _, s := range []string{t.Description, t.Memo, t.Payee} {
		s = strings.TrimSpace(s)
		if s != "" && !strings.EqualFold(s, payee) {
			return s
		}
	}
	return ""
}

// Apply adds the plan's changes to a patch. accepted maps fuzzy index to
// the chosen candidate index (-1 = import as new, missing = skip).
func (pl *Plan) Apply(p *journal.Patch, target string, accepted map[int]int, header string) []Prepared {
	for _, u := range pl.Upgrades {
		var amt *decimal.Decimal
		if u.Posting != nil {
			if cur, ok := u.Ref.Entry.AmountOf(u.Posting); ok && !cur.Equal(u.Txn.Amount) && u.Posting.Amount != nil {
				a := u.Txn.Amount
				amt = &a
			}
		}
		date := model.Day(u.Txn.Date(u.Map.DateField))
		if u.Txn.Pending {
			p.MarkPendingChanged(u.Ref.Entry, date, u.Posting, amt)
		} else {
			p.MarkPosted(u.Ref.Entry, date, u.Posting, amt)
		}
		if u.NewID != "" && u.Posting != nil {
			p.SetPostingID(u.Ref.Entry, u.Posting, u.NewID)
		}
	}
	var toWrite []Prepared
	toWrite = append(toWrite, pl.New...)
	for i, f := range pl.Fuzzy {
		choice, ok := accepted[i]
		if !ok {
			continue
		}
		if choice < 0 {
			toWrite = append(toWrite, f.Prepared)
			continue
		}
		c := f.Candidates[choice]
		p.SetPostingID(c.Entry, c.Posting, f.Prepared.Txn.Key())
		if c.Entry.Pending() && !f.Prepared.Txn.Pending {
			p.MarkPosted(c.Entry, time.Time{}, nil, nil)
		}
	}
	sort.SliceStable(toWrite, func(a, b int) bool {
		x, y := toWrite[a].PTA, toWrite[b].PTA
		if !x.Date.Equal(y.Date) {
			return x.Date.Before(y.Date)
		}
		return x.Account < y.Account
	})
	if len(toWrite) > 0 || len(pl.Balances) > 0 {
		var txns []export.PTATxn
		for _, t := range toWrite {
			txns = append(txns, t.PTA)
		}
		lines := export.RenderPTA(p.Journal().Format, txns, pl.Balances)
		if header != "" {
			lines = append([]string{header}, lines...)
		}
		p.Append(target, lines...)
	}
	return toWrite
}
