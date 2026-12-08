package journal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func TestParseAmount(t *testing.T) {
	cases := []struct {
		in, amt, comm string
		ok            bool
	}{
		{"-12.34 USD", "-12.34", "USD", true},
		{"$1,234.50", "1234.5", "$", true},
		{"-$3", "-3", "$", true},
		{"$-3.00", "-3", "$", true},
		{"USD -5", "-5", "USD", true},
		{"10 EUR @ 1.1 USD", "10", "EUR", true},
		{"0 USD = 150.00 USD", "0", "USD", true},
		{`5 "AB 12"`, "5", "AB 12", true},
		{"", "0", "", false},
		{"USD", "0", "", false},
	}
	for _, c := range cases {
		a, comm, ok := ParseAmount(c.in)
		if ok != c.ok || (ok && (!a.Equal(decimal.RequireFromString(c.amt)) || comm != c.comm)) {
			t.Errorf("ParseAmount(%q) = %s %q %v, want %s %q %v", c.in, a, comm, ok, c.amt, c.comm, c.ok)
		}
	}
	if got := FormatAmount(decimal.RequireFromString("-4.5")); got != "-4.50" {
		t.Errorf("FormatAmount = %s", got)
	}
	if got := FormatAmount(decimal.RequireFromString("1.2345")); got != "1.2345" {
		t.Errorf("FormatAmount keeps precision: %s", got)
	}
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const beanMain = `option "operating_currency" "USD"
include "accounts.beancount"
include "txns/*.beancount"

2026-01-05 balance Assets:Checking  100.00 USD
`

const beanAccounts = `2026-01-01 open Assets:Checking USD
  simplefin-id: "ACT-1"
  simplefin-pending: TRUE
  simplefin-date: "transacted"
2026-01-01 open Expenses:Food
2026-01-01 open Equity:Opening
`

const beanTxns = `2026-01-02 * "Grocer" "weekly shop" #food
  memo: "x"
  Assets:Checking  -12.34 USD
    simplefin-txn: "ACT-1/T1"
  Expenses:Food

2026-01-03 ! "Cafe" "latte"
  Assets:Checking
    simplefin-txn: "ACT-1/P1"
  Expenses:Food  4.50 USD

2026-01-04 txn "Manual"
  Expenses:Food  9.99 USD
  Assets:Checking
`

func TestLoadBeancount(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, "main.beancount", beanMain)
	write(t, dir, "accounts.beancount", beanAccounts)
	write(t, dir, "txns/2026.beancount", beanTxns)
	j, err := Load(Beancount, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Files) != 3 {
		t.Fatalf("files = %v", j.Files)
	}
	d := j.Accounts["Assets:Checking"]
	if d == nil || d.Meta[KeyID] != "ACT-1" || d.Meta[KeyPending] != "true" || d.Meta[KeyDate] != "transacted" {
		t.Fatalf("directive = %+v", d)
	}
	if !d.OpenDate.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("open date %v", d.OpenDate)
	}
	if len(j.Entries) != 3 {
		t.Fatalf("entries = %d", len(j.Entries))
	}
	ref, ok := j.IDs["ACT-1/P1"]
	if !ok || ref.Entry.Flag != "!" || ref.Posting.Account != "Assets:Checking" {
		t.Fatalf("P1 ref = %+v", ref)
	}
	amt, ok := ref.Entry.AmountOf(ref.Posting)
	if !ok || !amt.Equal(decimal.RequireFromString("-4.50")) {
		t.Errorf("inferred amount = %s", amt)
	}
	e := j.Entries[0]
	if e.Payee != "Grocer" || e.Narration != "weekly shop" || e.Meta["memo"] != "x" {
		t.Errorf("entry = %+v", e)
	}
	if j.Entries[2].Flag != "*" || j.Entries[2].Narration != "Manual" {
		t.Errorf("txn keyword entry = %+v", j.Entries[2])
	}
	if !j.Assertions["Assets:Checking|2026-01-04"] {
		t.Errorf("balance assertion not recorded: %v", j.Assertions)
	}
}

const hledgerMain = `include accounts.journal

2026-01-02 * Grocer | weekly shop  ; food:
    Assets:Checking        -12.34 USD
    ; simplefin-txn: ACT-1/T1
    Expenses:Food

2026/01/03 ! (123) Cafe
    Assets:Checking  ; simplefin-txn: ACT-1/P1, other: x
    Expenses:Food     $4.50

2026-01-04=2026-01-05 Manual entry
    Expenses:Food   9.99 USD
    Assets:Checking  = 50 USD

~ monthly
    Expenses:Rent  1000 USD
    Assets:Checking
`

const hledgerAccounts = `account Assets:Checking  ; simplefin-id: ACT-1, simplefin-pending: true
    ; simplefin-date: transacted
account Expenses:Food
account Assets:Savings Account   ; type: A
`

func TestLoadHledger(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, "main.journal", hledgerMain)
	write(t, dir, "accounts.journal", hledgerAccounts)
	j, err := Load(HLedger, root)
	if err != nil {
		t.Fatal(err)
	}
	d := j.Accounts["Assets:Checking"]
	if d == nil || d.Meta[KeyID] != "ACT-1" || d.Meta[KeyPending] != "true" || d.Meta[KeyDate] != "transacted" {
		t.Fatalf("directive = %+v", d)
	}
	if j.Accounts["Assets:Savings Account"] == nil {
		t.Errorf("account names with spaces: %v", j.Accounts)
	}
	if len(j.Entries) != 3 {
		t.Fatalf("entries = %d (periodic transactions must be skipped)", len(j.Entries))
	}
	if e := j.Entries[0]; e.Payee != "Grocer" || e.Narration != "weekly shop" || e.Flag != "*" {
		t.Errorf("entry 0 = %+v", e)
	}
	ref := j.IDs["ACT-1/P1"]
	if ref.Entry == nil || ref.Entry.Flag != "!" || ref.Entry.Payee != "Cafe" {
		t.Fatalf("P1 = %+v", ref)
	}
	if ref.Posting.Meta["other"] != "x" {
		t.Errorf("inline tags: %v", ref.Posting.Meta)
	}
	if _, ok := j.IDs["ACT-1/T1"]; !ok {
		t.Errorf("T1 continuation comment tag not found")
	}
	if !j.Assertions["Assets:Checking|2026-01-04"] {
		t.Errorf("assertion not recorded: %v", j.Assertions)
	}
}

const ledgerMain = `account Assets:Checking
    note Main account
    ; simplefin-id: ACT-1
    ; simplefin-contra: Expenses:Misc

2026/01/02 * Grocer
    ; weekly shop
    Assets:Checking        $-12.34
    ; simplefin-txn: ACT-1/T1
    Expenses:Food

comment
2026/01/03 * Hidden
    A  1
    B
end comment
`

func TestLoadLedger(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, "main.ledger", ledgerMain)
	j, err := Load(Ledger, root)
	if err != nil {
		t.Fatal(err)
	}
	d := j.Accounts["Assets:Checking"]
	if d == nil || d.Meta[KeyID] != "ACT-1" || d.Meta[KeyContra] != "Expenses:Misc" {
		t.Fatalf("directive = %+v", d)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("entries = %d (comment blocks must be skipped)", len(j.Entries))
	}
	ref := j.IDs["ACT-1/T1"]
	if ref.Posting == nil || !ref.Posting.Amount.Equal(decimal.RequireFromString("-12.34")) {
		t.Fatalf("T1 = %+v", ref)
	}
}

func TestMissingInclude(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, "main.journal", "include nope.journal\n")
	if _, err := Load(HLedger, root); err == nil {
		t.Fatal("expected an error for a missing include")
	}
	root = write(t, dir, "glob.journal", "include none/*.journal\n")
	if _, err := Load(HLedger, root); err != nil {
		t.Fatalf("an empty glob is fine: %v", err)
	}
}

// Patches must leave every untouched line byte-identical.
func TestPatchPreservesUntouched(t *testing.T) {
	dir := t.TempDir()
	content := "account Assets:Checking  ; simplefin-id: ACT-1, simplefin-pending: false\n\taccount-ish tab line\n\n2026-01-03 ! Cafe\n    Assets:Checking  -4.50 USD  ; simplefin-txn: ACT-1/P1\n    Expenses:Food\n\n; trailing comment with  odd   spacing\t\n"
	root := write(t, dir, "main.journal", content)
	j, err := Load(HLedger, root)
	if err != nil {
		t.Fatal(err)
	}
	p := j.NewPatch()
	p.SetAccountMeta(j.Accounts["Assets:Checking"], [][2]string{{KeyPending, "true"}, {KeyBalance, "true"}})
	ref := j.IDs["ACT-1/P1"]
	amt := decimal.RequireFromString("-5.25")
	p.MarkPosted(ref.Entry, time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC), ref.Posting, &amt)
	got := p.Result()[root]
	// The tab-indented line belongs to the directive's block, so new metadata goes after it with its indent.
	want := "account Assets:Checking  ; simplefin-id: ACT-1, simplefin-pending: true\n\taccount-ish tab line\n\t; simplefin-balance: true\n\n2026-01-04 * Cafe\n    Assets:Checking  -5.25 USD  ; simplefin-txn: ACT-1/P1\n    Expenses:Food\n\n; trailing comment with  odd   spacing\t\n"
	if got != want {
		t.Fatalf("patched:\n%q\nwant:\n%q", got, want)
	}
	var backedUp []string
	var bak []byte
	if _, err := p.Write(func(files []string) error {
		backedUp = files
		bak, _ = os.ReadFile(root) // still the original when the hook runs
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(backedUp) != 1 || backedUp[0] != root || string(bak) != content {
		t.Errorf("backup hook got %v, content changed=%v", backedUp, string(bak) != content)
	}
	if _, err := os.Stat(root + ".bak"); err == nil {
		t.Error("no FILE.bak should be written next to the journal")
	}
	// The re-read journal sees the new metadata.
	j2, err := Load(HLedger, root)
	if err != nil {
		t.Fatal(err)
	}
	if j2.Accounts["Assets:Checking"].Meta[KeyBalance] != "true" || j2.IDs["ACT-1/P1"].Entry.Flag != "*" {
		t.Errorf("re-read: %+v", j2.Accounts["Assets:Checking"].Meta)
	}
}

func TestPatchDetectsConcurrentEdit(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, "main.beancount", beanAccounts)
	j, err := Load(Beancount, root)
	if err != nil {
		t.Fatal(err)
	}
	p := j.NewPatch()
	p.SetAccountMeta(j.Accounts["Assets:Checking"], [][2]string{{KeyBalance, "true"}})
	if err := os.WriteFile(root, []byte(beanAccounts+"; edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write(nil); err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("expected ErrChanged, got %v", err)
	}
}

func TestBeancountMetaPatchAndRemove(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, "main.beancount", beanAccounts)
	j, _ := Load(Beancount, root)
	p := j.NewPatch()
	p.SetAccountMeta(j.Accounts["Assets:Checking"], [][2]string{{KeyPending, "false"}, {KeyDate, ""}, {KeyContra, "Expenses:Misc"}})
	p.AddAccount(NewAccount{Account: "Liabilities:Visa", OpenDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Commodity: "USD",
		Meta: [][2]string{{KeyID, "ACT-2"}}})
	got := p.Result()[root]
	for _, want := range []string{
		"  simplefin-pending: FALSE\n",
		"  simplefin-contra: \"Expenses:Misc\"\n",
		"2026-01-01 open Liabilities:Visa USD\n  simplefin-id: \"ACT-2\"\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "simplefin-date") {
		t.Errorf("simplefin-date should be removed:\n%s", got)
	}
}

func TestAppendCreatesFile(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, "main.ledger", "account Assets:Checking\n")
	j, _ := Load(Ledger, root)
	p := j.NewPatch()
	target := filepath.Join(dir, "sub", "imports.ledger")
	p.Append(target, "2026/01/01 * X", "    A  1 USD", "    B")
	if !strings.Contains(p.Diff(), "/dev/null") {
		t.Errorf("diff should show a new file:\n%s", p.Diff())
	}
	if _, err := p.Write(nil); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(target)
	if string(b) != "2026/01/01 * X\n    A  1 USD\n    B\n" {
		t.Errorf("new file = %q", b)
	}
}

func TestUnflaggedIsPending(t *testing.T) {
	posted := time.Time{} // keep the date
	cases := []struct {
		f          Format
		header     string
		wantHeader string
	}{
		{HLedger, "2026-01-02 Grocer", "2026-01-02 * Grocer"},
		{HLedger, "2026-01-02=2026-01-05 (12) Grocer  ; note", "2026-01-02=2026-01-05 * (12) Grocer  ; note"},
		{HLedger, "2026-01-02", "2026-01-02 *"},
		{Ledger, "2026/01/02 Grocer", "2026/01/02 * Grocer"},
		{HLedger, "2026-01-02 ! Grocer", "2026-01-02 * Grocer"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		root := write(t, dir, "j", c.header+"\n    Assets:Checking  -1 USD\n    Expenses:Food\n")
		j, err := Load(c.f, root)
		if err != nil {
			t.Fatal(err)
		}
		e := j.Entries[0]
		if !e.Pending() {
			t.Errorf("%q should be pending", c.header)
		}
		p := j.NewPatch()
		p.MarkPosted(e, posted, nil, nil)
		got := strings.SplitN(p.Result()[root], "\n", 2)[0]
		if got != c.wantHeader {
			t.Errorf("MarkPosted(%q) = %q, want %q", c.header, got, c.wantHeader)
		}
	}
	// Cleared entries, and every beancount entry (txn means *), are not pending.
	dir := t.TempDir()
	j, _ := Load(HLedger, write(t, dir, "c.journal", "2026-01-02 * Grocer\n    A  1 USD\n    B\n"))
	if j.Entries[0].Pending() {
		t.Error("* entry should not be pending")
	}
	j, _ = Load(Beancount, write(t, dir, "b.beancount", "2026-01-02 txn \"Grocer\"\n  Assets:A  1 USD\n  Assets:B\n"))
	if j.Entries[0].Pending() {
		t.Error("beancount txn entry should not be pending")
	}
}
