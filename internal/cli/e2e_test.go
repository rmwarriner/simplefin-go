package cli

import (
	"bytes"
	"context"
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rmwarriner/simplefin-go/internal/testutil"
)

type env struct {
	t    *testing.T
	dir  string
	srv  *testutil.Server
	jrnl string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SIMPLEFIN_GO_HOME", filepath.Join(dir, "home"))
	t.Setenv("SIMPLEFIN_NO_KEYRING", "1")
	t.Setenv("SIMPLEFIN_GO_NONINTERACTIVE", "1")
	t.Setenv("SIMPLEFIN_ACCESS_URL", "")
	t.Setenv("SIMPLEFIN_PROFILE", "")
	srv := testutil.New()
	t.Cleanup(srv.Close)
	return &env{t: t, dir: dir, srv: srv}
}

func (e *env) run(args ...string) (string, string, error) {
	e.t.Helper()
	root := NewRoot()
	var out, errb bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errb)
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return out.String(), errb.String(), err
}

func (e *env) must(args ...string) string {
	e.t.Helper()
	out, errs, err := e.run(args...)
	if err != nil {
		e.t.Fatalf("simplefin-go %s: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, out, errs)
	}
	return out
}

func day(daysAgo int) time.Time {
	y, m, d := time.Now().AddDate(0, 0, -daysAgo).Date()
	return time.Date(y, m, d, 12, 0, 0, 0, time.Local)
}

func seed(s *testutil.Server) {
	s.Accounts = []*testutil.Account{
		{ID: "ACT-chk", Name: "Everyday Checking", Org: "First Bank", Balance: "1234.56", Txns: []testutil.Txn{
			{ID: "T1", Posted: day(20), Amount: "-45.10", Description: "WHOLE FOODS #123", Payee: "Whole Foods"},
			{ID: "T2", Posted: day(15), Amount: "2500.00", Description: "ACME CORP PAYROLL", Payee: "Acme Corp"},
			{ID: "T3", Posted: day(12), Amount: "-300.00", Description: "ONLINE PAYMENT TO VISA"},
			{ID: "T4", Posted: day(10), Amount: "-12.00", Description: "COFFEE SHOP", Payee: "Corner Coffee"},
			{ID: "P1", TransactedAt: day(1), Amount: "-20.00", Description: "GAS STATION", Pending: true},
		}},
		{ID: "ACT-visa", Name: "Rewards Visa Card", Org: "First Bank", Balance: "-150.00", Txns: []testutil.Txn{
			{ID: "V1", Posted: day(11), Amount: "300.00", Description: "PAYMENT THANK YOU"},
			{ID: "V2", Posted: day(9), Amount: "-150.00", Description: "AMAZON MKTPLACE", Payee: "Amazon"},
		}},
	}
}

var formats = []struct {
	name, ext, header string
	check             func(t *testing.T, path string)
}{
	{"beancount", ".beancount", "option \"operating_currency\" \"USD\"\n", checkBeancount},
	{"hledger", ".journal", "", checkHledger},
	{"ledger", ".ledger", "", checkLedger},
}

func checkBeancount(t *testing.T, path string) {
	if _, err := exec.LookPath("bean-check"); err != nil {
		t.Log("bean-check not installed; skipping validation")
		return
	}
	if out, err := exec.Command("bean-check", path).CombinedOutput(); err != nil {
		b, _ := os.ReadFile(path)
		t.Fatalf("bean-check failed: %v\n%s\n--- journal ---\n%s", err, out, b)
	}
}

func checkHledger(t *testing.T, path string) {
	if _, err := exec.LookPath("hledger"); err != nil {
		t.Log("hledger not installed; skipping validation")
		return
	}
	if out, err := exec.Command("hledger", "-f", path, "check").CombinedOutput(); err != nil {
		b, _ := os.ReadFile(path)
		t.Fatalf("hledger check failed: %v\n%s\n--- journal ---\n%s", err, out, b)
	}
}

func checkLedger(t *testing.T, path string) {
	if _, err := exec.LookPath("ledger"); err != nil {
		t.Log("ledger not installed; skipping validation")
		return
	}
	out, err := exec.Command("ledger", "-f", path, "bal").CombinedOutput()
	if err != nil || bytes.Contains(out, []byte("Error")) {
		b, _ := os.ReadFile(path)
		t.Fatalf("ledger failed: %v\n%s\n--- journal ---\n%s", err, out, b)
	}
}

func countIDs(text, id string) int {
	return len(regexp.MustCompile(`simplefin-txn: "?`+regexp.QuoteMeta(id)+`"?\b`).FindAllString(text, -1))
}

func TestEndToEndSync(t *testing.T) {
	for _, f := range formats {
		t.Run(f.name, func(t *testing.T) {
			e := newEnv(t)
			seed(e.srv)
			e.jrnl = filepath.Join(e.dir, "main"+f.ext)
			// A hand-entered coffee purchase that matches T4 (fuzzy duplicate).
			manual := map[string]string{
				"beancount": f.header + "2020-01-01 open Expenses:Coffee\n2020-01-01 open Assets:Bank:Checking USD\n\n" +
					day(10).AddDate(0, 0, 1).Format("2006-01-02") + " * \"Corner Coffee\" \"latte\"\n  Expenses:Coffee  12.00 USD\n  Assets:Bank:Checking\n",
				"hledger": day(10).AddDate(0, 0, 1).Format("2006-01-02") + " Corner Coffee | latte\n    Expenses:Coffee  12.00 USD\n    Assets:Bank:Checking\n",
				"ledger":  day(10).AddDate(0, 0, 1).Format("2006/01/02") + " Corner Coffee\n    Expenses:Coffee  12.00 USD\n    Assets:Bank:Checking\n",
			}[f.name]
			if err := os.WriteFile(e.jrnl, []byte(manual), 0o644); err != nil {
				t.Fatal(err)
			}

			e.must("setup", "--token", e.srv.SetupToken(), "--format", f.name, "--journal", e.jrnl, "--skip-mapping")
			out := e.must("account", "list")
			if !strings.Contains(out, "ACT-chk") || !strings.Contains(out, "Rewards Visa") {
				t.Fatalf("account list missing accounts:\n%s", out)
			}
			e.must("account", "map", "Checking", "Assets:Bank:Checking", "--pending", "true", "--yes")
			e.must("account", "map", "Visa", "Liabilities:Visa", "--balance", "true", "--start", day(60).Format("2006-01-02"), "--opening-balance", "--yes")
			e.must("rule", "add", "AMAZON", "Expenses:Shopping")
			e.must("rule", "add", "PAYROLL", "Income:Salary", "--sign", "in")

			// Dry run writes nothing.
			before, _ := os.ReadFile(e.jrnl)
			e.must("sync", "--dry-run", "--no-fetch")
			after, _ := os.ReadFile(e.jrnl)
			if !bytes.Equal(before, after) {
				t.Fatal("dry run modified the journal")
			}

			_, stderr, err := e.run("sync", "--yes", "--no-fetch")
			if err != nil {
				t.Fatalf("sync: %v\n%s", err, stderr)
			}
			if !strings.Contains(stderr, "possible duplicate") {
				t.Errorf("expected a possible-duplicate report, got:\n%s", stderr)
			}
			text := string(mustRead(t, e.jrnl))
			for _, id := range []string{"ACT-chk/T1", "ACT-chk/T2", "ACT-chk/T3", "ACT-chk/P1", "ACT-visa/V1", "ACT-visa/V2"} {
				if n := countIDs(text, id); n != 1 {
					t.Errorf("%s appears %d times, want 1\n%s", id, n, text)
				}
			}
			if countIDs(text, "ACT-chk/T4") != 0 {
				t.Errorf("fuzzy duplicate T4 should have been skipped non-interactively\n%s", text)
			}
			if !strings.Contains(text, "Expenses:Shopping") || !strings.Contains(text, "Income:Salary") {
				t.Errorf("rules not applied\n%s", text)
			}
			if strings.Count(text, "Assets:Clearing:Transfers") < 2 {
				t.Errorf("transfer legs should both go to the clearing account\n%s", text)
			}
			if !regexp.MustCompile(`(?m)^\S+ ! .*(GAS STATION|Gas Station)`).MatchString(text) {
				t.Errorf("pending transaction should be flagged !\n%s", text)
			}
			if !strings.Contains(text, "-150.00 USD") {
				t.Errorf("balance assertion missing\n%s", text)
			}
			f.check(t, e.jrnl)

			// Second sync: nothing new.
			_, stderr, _ = e.run("sync", "--yes", "--no-fetch")
			if !strings.Contains(stderr, "0 new transaction") {
				t.Errorf("second sync should add nothing:\n%s", stderr)
			}
			if got := string(mustRead(t, e.jrnl)); got != text {
				t.Errorf("second sync changed the journal")
			}

			// Bank side: pending P1 posts with a new ID and final amount, T5 is new.
			e.srv.Update(func(s *testutil.Server) {
				chk := s.Account("ACT-chk")
				chk.Txns = append(chk.Txns[:4],
					testutil.Txn{ID: "T6", Posted: day(0), TransactedAt: day(1), Amount: "-21.50", Description: "GAS STATION"},
					testutil.Txn{ID: "T5", Posted: day(0), Amount: "-8.00", Description: "BAKERY"})
				s.Account("ACT-visa").BalanceDate = time.Now().Add(24 * time.Hour)
			})
			_, stderr, err = e.run("sync", "--yes", "--refresh")
			if err != nil {
				t.Fatalf("sync 3: %v\n%s", err, stderr)
			}
			text = string(mustRead(t, e.jrnl))
			if countIDs(text, "ACT-chk/P1") != 0 || countIDs(text, "ACT-chk/T6") != 1 {
				t.Errorf("pending P1 should be re-identified as T6\n%s", text)
			}
			if strings.Contains(text, "-20.00 USD") {
				t.Errorf("re-identified entry should carry the final amount\n%s", text)
			}
			if regexp.MustCompile(`(?m)^\S+ ! `).MatchString(text) {
				t.Errorf("no entry should remain pending\n%s", text)
			}
			if countIDs(text, "ACT-chk/T5") != 1 {
				t.Errorf("T5 missing\n%s", text)
			}
			if out := e.must("backup", "list"); !strings.Contains(out, "simplefin-go sync") {
				t.Errorf("sync should have been backed up:\n%s", out)
			}
			f.check(t, e.jrnl)
		})
	}
}

func TestPendingUpgradeSameID(t *testing.T) {
	e := newEnv(t)
	seed(e.srv)
	e.jrnl = filepath.Join(e.dir, "main.beancount")
	if err := os.WriteFile(e.jrnl, []byte("option \"operating_currency\" \"USD\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.must("setup", "--token", e.srv.SetupToken(), "--format", "beancount", "--journal", e.jrnl, "--skip-mapping")
	e.must("account", "map", "ACT-chk", "Assets:Bank:Checking", "--pending", "true", "--yes")
	e.must("sync", "--yes", "--no-fetch")
	e.srv.Update(func(s *testutil.Server) {
		chk := s.Account("ACT-chk")
		chk.Txns[4] = testutil.Txn{ID: "P1", Posted: day(0), Amount: "-20.00", Description: "GAS STATION"}
	})
	e.must("sync", "--yes", "--refresh")
	text := string(mustRead(t, e.jrnl))
	if countIDs(text, "ACT-chk/P1") != 1 {
		t.Fatalf("P1 should appear once\n%s", text)
	}
	if regexp.MustCompile(`(?m)^\S+ ! `).MatchString(text) {
		t.Fatalf("P1 should be upgraded to *\n%s", text)
	}
	if !strings.Contains(text, day(0).Format("2006-01-02")+" * \"Gas Station\"") && !strings.Contains(text, day(0).Format("2006-01-02")+" * \"GAS STATION\"") {
		t.Fatalf("P1 should be re-dated to its posted date\n%s", text)
	}
	checkBeancount(t, e.jrnl)
}

// Entries without a flag count as pending: they get * once the bank posts them,
// and old ones outside the cached window are not reported as vanished.
func TestUnflaggedIsPending(t *testing.T) {
	for _, f := range formats[1:] { // hledger, ledger (beancount always has a flag)
		t.Run(f.name, func(t *testing.T) {
			e := newEnv(t)
			seed(e.srv)
			e.jrnl = filepath.Join(e.dir, "main"+f.ext)
			date := func(d time.Time) string {
				if f.name == "ledger" {
					return d.Format("2006/01/02")
				}
				return d.Format("2006-01-02")
			}
			// An old imported entry (outside the cache) with no flag.
			old := date(day(400)) + " Old Import\n    Assets:Bank:Checking  -1.00 USD\n      ; simplefin-txn: ACT-chk/OLD\n    Expenses:Misc\n"
			if err := os.WriteFile(e.jrnl, []byte(old), 0o644); err != nil {
				t.Fatal(err)
			}
			e.must("setup", "--token", e.srv.SetupToken(), "--format", f.name, "--journal", e.jrnl, "--skip-mapping")
			e.must("account", "map", "Checking", "Assets:Bank:Checking", "--pending", "true", "--yes")
			_, stderr, err := e.run("sync", "--yes", "--no-fetch")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(stderr, "Old Import") {
				t.Errorf("an entry older than the cache must not be reported as vanished:\n%s", stderr)
			}
			// The user clears the flag on the pending gas purchase.
			text := string(mustRead(t, e.jrnl))
			re := regexp.MustCompile(`(?m)^(\S+) ! (.*GAS STATION.*)$`)
			if !re.MatchString(text) {
				t.Fatalf("pending entry missing:\n%s", text)
			}
			if err := os.WriteFile(e.jrnl, []byte(re.ReplaceAllString(text, "$1 $2")), 0o644); err != nil {
				t.Fatal(err)
			}
			// The bank posts it under the same ID.
			e.srv.Update(func(s *testutil.Server) {
				s.Account("ACT-chk").Txns[4] = testutil.Txn{ID: "P1", Posted: day(0), Amount: "-20.00", Description: "GAS STATION"}
			})
			e.must("sync", "--yes", "--refresh")
			text = string(mustRead(t, e.jrnl))
			if !regexp.MustCompile(`(?m)^\S+ \* .*GAS STATION`).MatchString(text) {
				t.Errorf("unflagged pending entry should become *:\n%s", text)
			}
			if countIDs(text, "ACT-chk/P1") != 1 {
				t.Errorf("P1 should appear once:\n%s", text)
			}
			f.check(t, e.jrnl)
		})
	}
}

func TestExportFormats(t *testing.T) {
	e := newEnv(t)
	seed(e.srv)
	e.must("setup", "--token", e.srv.SetupToken(), "--format", "none", "--skip-mapping")
	e.must("account", "set", "Visa", "type=creditcard")
	for _, f := range ExportFormats {
		out := e.must("export", "-f", f, "--no-fetch")
		if strings.TrimSpace(out) == "" {
			t.Errorf("%s: empty output", f)
		}
		switch f {
		case "ofx2":
			dec := xml.NewDecoder(strings.NewReader(out))
			for {
				_, err := dec.Token()
				if err != nil {
					if err.Error() != "EOF" {
						t.Errorf("ofx2 is not well-formed XML: %v\n%s", err, out)
					}
					break
				}
			}
			if !strings.Contains(out, "<CCSTMTRS>") || !strings.Contains(out, "<STMTRS>") {
				t.Errorf("ofx2 should contain bank and card statements\n%s", out)
			}
		case "qfx":
			if !strings.Contains(out, "<INTU.BID>") {
				t.Errorf("qfx missing INTU.BID")
			}
		case "qif":
			if !strings.Contains(out, "!Type:CCard") || !strings.Contains(out, "!Type:Bank") {
				t.Errorf("qif types wrong\n%s", out)
			}
		case "beancount", "hledger", "ledger":
			if strings.Contains(out, "GAS STATION") || strings.Contains(out, "Gas Station") {
				t.Errorf("%s: pending should be excluded by default", f)
			}
		}
	}
	out := e.must("export", "-f", "csv", "--no-fetch", "--pending", "--columns", "date,amount,status", "--account", "Checking")
	if !strings.Contains(out, "pending") || strings.Contains(out, "300.00,") && strings.Contains(out, "PAYMENT THANK") {
		t.Errorf("csv filters wrong\n%s", out)
	}
	// PTA exports must be valid journals.
	for _, f := range formats {
		out := e.must("export", "-f", f.name, "--no-fetch")
		path := filepath.Join(e.dir, "export"+f.ext)
		content := f.header + out
		if f.name == "beancount" {
			content = f.header + "plugin \"beancount.plugins.auto_accounts\"\n" + out
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		f.check(t, path)
	}
}

func TestRequestBudget(t *testing.T) {
	e := newEnv(t)
	seed(e.srv)
	e.must("setup", "--token", e.srv.SetupToken(), "--format", "none", "--skip-mapping")
	e.must("config", "set", "daily_request_cap", "3") // setup used 2 (two 45-day windows)
	e.must("fetch")
	if _, _, err := e.run("fetch"); err == nil || !strings.Contains(err.Error(), "cap") {
		t.Fatalf("expected the request cap to stop the third request, got %v", err)
	}
	e.must("fetch", "--force")
}

func TestAutoRefresh(t *testing.T) {
	e := newEnv(t)
	seed(e.srv)
	e.must("setup", "--token", e.srv.SetupToken(), "--format", "none", "--skip-mapping")
	n := e.srv.RequestCount()

	// Default 4h: a fresh cache is used as is.
	_, stderr, err := e.run("export", "-f", "csv")
	if err != nil {
		t.Fatal(err)
	}
	if got := e.srv.RequestCount(); got != n {
		t.Fatalf("fresh cache should not be refreshed: %d requests, want %d\n%s", got, n, stderr)
	}
	if out := e.must("status"); !strings.Contains(out, "older than 4h") {
		t.Errorf("status should show the auto-refresh interval:\n%s", out)
	}

	// A stale cache is refreshed automatically.
	e.must("config", "set", "auto_refresh", "1ms")
	time.Sleep(5 * time.Millisecond)
	_, stderr, err = e.run("balances")
	if err != nil {
		t.Fatal(err)
	}
	if got := e.srv.RequestCount(); got != n+1 {
		t.Fatalf("stale cache should be refreshed once: %d requests, want %d\n%s", got, n+1, stderr)
	}
	if !strings.Contains(stderr, "automatically (cache was older than 1ms)") {
		t.Errorf("expected an automatic-refresh message:\n%s", stderr)
	}

	// off: never refresh automatically, and say so.
	e.must("config", "set", "auto_refresh", "off")
	time.Sleep(5 * time.Millisecond)
	_, stderr, _ = e.run("balances")
	if got := e.srv.RequestCount(); got != n+1 {
		t.Fatalf("auto_refresh off should not download: %d requests", got)
	}
	if !strings.Contains(stderr, "automatic refresh is off") {
		t.Errorf("expected an off note:\n%s", stderr)
	}
	// An explicit fetch still works.
	e.must("fetch")
	if got := e.srv.RequestCount(); got != n+2 {
		t.Fatalf("fetch should download: %d requests", got)
	}
}

func TestVerbosityAndYes(t *testing.T) {
	e := newEnv(t)
	seed(e.srv)
	e.jrnl = filepath.Join(e.dir, "main.journal")
	if err := os.WriteFile(e.jrnl, []byte("account Assets:Bank:Checking\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// -vvv: TRACE goes to stderr only; the password never appears.
	out, stderr, err := e.run("-vvv", "setup", "--token", e.srv.SetupToken(), "--format", "hledger", "--journal", e.jrnl, "--skip-mapping")
	if err != nil {
		t.Fatal(err)
	}
	for _, lvl := range []string{"INFO ", "DEBUG ", "TRACE "} {
		if !strings.Contains(stderr, lvl) {
			t.Errorf("-vvv should log %s:\n%s", lvl, stderr)
		}
	}
	if strings.Contains(out, "TRACE") || strings.Contains(out, "DEBUG") {
		t.Errorf("logs leaked to stdout:\n%s", out)
	}
	if strings.Contains(stderr, "secret") {
		t.Errorf("credentials leaked into logs:\n%s", stderr)
	}
	// Exports stay clean CSV at any verbosity.
	out, _, err = e.run("export", "-f", "csv", "--no-fetch", "-v", "-v", "-v")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "date,account,") || strings.Contains(out, "TRACE") {
		t.Errorf("stdout should be pure CSV:\n%s", out)
	}
	// Each form sets the level.
	for args, want := range map[string]string{"": "", "-v": "INFO ", "-vv": "DEBUG ", "-vvv": "TRACE "} {
		cmd := []string{"status"}
		if args != "" {
			cmd = append(cmd, args)
		}
		_, stderr, _ := e.run(cmd...)
		if want == "" && stderr != "" || want != "" && !strings.Contains(stderr, want) {
			t.Errorf("status %s: stderr %q should contain %q", args, stderr, want)
		}
	}
	// Without -y and without a terminal, writes are refused with a hint.
	_, _, err = e.run("account", "map", "Checking", "Assets:Bank:Checking")
	if err == nil || !strings.Contains(err.Error(), "-y") {
		t.Fatalf("expected a refusal mentioning -y, got %v", err)
	}
	// -y before or after the subcommand both work.
	e.must("-y", "account", "map", "Checking", "Assets:Bank:Checking")
	e.must("account", "set", "Checking", "pending=true", "-y")
	if !strings.Contains(string(mustRead(t, e.jrnl)), "simplefin-pending: true") {
		t.Error("account set -y should have written the metadata")
	}
}

func TestBackups(t *testing.T) {
	e := newEnv(t)
	seed(e.srv)
	e.jrnl = filepath.Join(e.dir, "main.journal")
	orig := "account Assets:Bank:Checking\n"
	if err := os.WriteFile(e.jrnl, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	e.must("setup", "--token", e.srv.SetupToken(), "--format", "hledger", "--journal", e.jrnl, "--skip-mapping")
	e.must("-y", "account", "map", "Checking", "Assets:Bank:Checking")
	mapped := string(mustRead(t, e.jrnl))
	e.must("-y", "sync", "--no-fetch")
	synced := string(mustRead(t, e.jrnl))
	if synced == mapped {
		t.Fatal("sync should have changed the journal")
	}
	if _, err := os.Stat(e.jrnl + ".bak"); err == nil {
		t.Error("no .bak should be left next to the journal")
	}
	out := e.must("backup", "list")
	if strings.Count(out, e.jrnl) != 2 || !strings.Contains(out, "account map") || strings.Contains(out, e.srv.SetupToken()) {
		t.Errorf("backup list:\n%s", out)
	}
	// Restore the newest: back to the state before sync.
	e.must("-y", "backup", "restore")
	if got := string(mustRead(t, e.jrnl)); got != mapped {
		t.Errorf("after restore:\n%s\nwant:\n%s", got, mapped)
	}
	// The restore itself is undoable: restoring the newest again brings sync back.
	e.must("-y", "backup", "restore")
	if got := string(mustRead(t, e.jrnl)); got != synced {
		t.Errorf("undoing the restore:\n%s", got)
	}
	// Restoring needs confirmation without a terminal.
	if _, _, err := e.run("backup", "restore"); err == nil || !strings.Contains(err.Error(), "-y") {
		t.Errorf("expected refusal, got %v", err)
	}
	// backups=0 turns them off; the keep count prunes.
	e.must("config", "set", "backups", "1")
	e.must("-y", "account", "set", "Checking", "balance=true")
	if out := e.must("backup", "list"); strings.Count(out, "  simplefin-go") != 1 {
		t.Errorf("backups=1 should keep one run:\n%s", out)
	}
}

// Hand-written checks and other pending manual entries match downloads that
// arrive weeks later; check numbers widen the window and rule out mismatches.
func TestManualEntriesMatchLate(t *testing.T) {
	e := newEnv(t)
	e.srv.Accounts = []*testutil.Account{{ID: "ACT-chk", Name: "Checking", Org: "Bank", Balance: "1000.00", Txns: []testutil.Txn{
		{ID: "C1042", Posted: day(3), Amount: "-250.00", Description: "CHECK 1042"},
		{ID: "C1050", Posted: day(2), Amount: "-75.00", Description: "CHECK # 1050"},
		{ID: "C1045", Posted: day(3), Amount: "-80.00", Description: "CHECK 1045"},
		{ID: "H1", Posted: day(3), Amount: "-60.00", Description: "HARDWARE STORE"},
		{ID: "H2", Posted: day(3), Amount: "-35.00", Description: "BOOKSHOP"},
	}}}
	e.jrnl = filepath.Join(e.dir, "main.journal")
	d := func(n int) string { return day(n).Format("2006-01-02") }
	journal := "account Assets:Bank:Checking\n\n" +
		d(25) + " ! (1042) Joe's Plumbing\n    Assets:Bank:Checking  -250.00 USD\n    Expenses:Repairs\n\n" + // pending check, 22 days
		d(60) + " * Dentist | check 1050\n    Assets:Bank:Checking  -75.00 USD\n    Expenses:Health\n\n" + // check number, 58 days
		d(10) + " (1044) Bob\n    Assets:Bank:Checking  -80.00 USD\n    Expenses:Misc\n\n" + // different check number
		d(15) + " * Hardware\n    Assets:Bank:Checking  -60.00 USD\n    Expenses:Home\n\n" + // cleared, 12 days: too old
		d(20) + " Bookshop\n    Assets:Bank:Checking  -35.00 USD\n    Expenses:Books\n" // unflagged = pending, 17 days
	if err := os.WriteFile(e.jrnl, []byte(journal), 0o644); err != nil {
		t.Fatal(err)
	}
	e.must("setup", "--token", e.srv.SetupToken(), "--format", "hledger", "--journal", e.jrnl, "--skip-mapping")
	e.must("-y", "account", "map", "Checking", "Assets:Bank:Checking", "--start", d(90))
	_, stderr, err := e.run("-y", "sync", "--no-fetch")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Joe's Plumbing", "(check #1042)", "Dentist", "(check #1050)", "Bookshop"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("expected %q among the possible duplicates:\n%s", want, stderr)
		}
	}
	text := string(mustRead(t, e.jrnl))
	for id, want := range map[string]int{"ACT-chk/C1042": 0, "ACT-chk/C1050": 0, "ACT-chk/H2": 0, "ACT-chk/C1045": 1, "ACT-chk/H1": 1} {
		if got := countIDs(text, id); got != want {
			t.Errorf("%s imported %d times, want %d:\n%s", id, got, want, text)
		}
	}
	checkHledger(t, e.jrnl)
}

func TestSetupWritesIncludeForSeparateTarget(t *testing.T) {
	e := newEnv(t)
	seed(e.srv)
	e.jrnl = filepath.Join(e.dir, "main.journal")
	if err := os.WriteFile(e.jrnl, []byte("account Assets:Bank:Checking\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	imports := filepath.Join(e.dir, "imports.journal")
	e.must("setup", "--token", e.srv.SetupToken(), "--format", "hledger", "--journal", e.jrnl, "--target", imports, "--skip-mapping")
	e.must("account", "map", "Checking", "Assets:Bank:Checking", "--yes")
	_, stderr, err := e.run("sync", "--yes", "--no-fetch")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "not included") {
		t.Errorf("expected an include warning:\n%s", stderr)
	}
	if b := mustRead(t, imports); countIDs(string(b), "ACT-chk/T1") != 1 {
		t.Errorf("imports file should hold the transactions:\n%s", b)
	}
	main := string(mustRead(t, e.jrnl))
	if !strings.Contains(main, "; simplefin-id: ACT-chk") {
		t.Errorf("mapping metadata missing from main journal:\n%s", main)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
