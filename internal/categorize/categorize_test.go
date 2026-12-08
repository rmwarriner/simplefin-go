package categorize

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/model"
)

func txn(acct, id, amt, desc string, daysAgo int) model.Transaction {
	return model.Transaction{AccountID: acct, ID: id, Amount: decimal.RequireFromString(amt), Description: desc,
		Posted: time.Date(2026, 1, 20, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -daysAgo)}
}

func TestRules(t *testing.T) {
	rules := Compile([]config.Rule{
		{Pattern: "payroll", Account: "Income:Salary", Sign: "in"},
		{Pattern: "^AMZN|amazon", Account: "Expenses:Shopping"},
		{Pattern: "coffee", Account: "Expenses:Coffee", Only: "ACT-2"},
		{Pattern: "(", Account: "Bad"}, // invalid: skipped
	})
	cases := []struct {
		t    model.Transaction
		want string
	}{
		{txn("ACT-1", "1", "100", "ACME PAYROLL", 0), "Income:Salary"},
		{txn("ACT-1", "2", "-100", "ACME PAYROLL REVERSAL", 0), ""},
		{txn("ACT-1", "3", "-5", "AMZN Mktp", 0), "Expenses:Shopping"},
		{txn("ACT-1", "4", "-5", "coffee", 0), ""},
		{txn("ACT-2", "5", "-5", "Coffee", 0), "Expenses:Coffee"},
	}
	for _, c := range cases {
		got := ""
		if r := Match(rules, c.t, ""); r != nil {
			got = r.Account
		}
		if got != c.want {
			t.Errorf("%s: got %q want %q", c.t.Description, got, c.want)
		}
	}
}

func TestHistory(t *testing.T) {
	h := NewHistory()
	h.Add("WHOLE FOODS #123 AUSTIN", "Expenses:Groceries")
	h.Add("Whole Foods #456 austin", "Expenses:Groceries")
	h.Add("WHOLE FOODS #9 AUSTIN", "Expenses:Dining")
	if got := h.Guess("WHOLE FOODS #777 AUSTIN", nil); got != "Expenses:Groceries" {
		t.Errorf("Guess = %q", got)
	}
	if got := h.Guess("Trader Joes", nil); got != "" {
		t.Errorf("Guess unknown = %q", got)
	}
}

func TestTransferPairs(t *testing.T) {
	all := []model.Transaction{
		txn("CHK", "a", "-300", "PAYMENT TO CARD", 5),
		txn("CARD", "b", "300", "THANK YOU", 4),
		txn("CHK", "c", "-50", "ATM", 3),
		txn("SAV", "d", "50", "deposit", 20), // too far apart
		txn("CHK", "e", "-75", "refund twin", 2),
		txn("CHK", "f", "75", "same account twin", 2),
	}
	got := TransferPairs(all, all, 4, func(t model.Transaction) time.Time { return t.Posted })
	if got["CHK/a"] != "CARD/b" || got["CARD/b"] != "CHK/a" {
		t.Errorf("pair missing: %v", got)
	}
	for _, k := range []string{"CHK/c", "SAV/d", "CHK/e", "CHK/f"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s should not pair", k)
		}
	}
}

func TestNormalizePayee(t *testing.T) {
	if got := NormalizePayee("SQ *BLUE BOTTLE COFFEE 0123 OAKLAND CA"); got != "sq blue bottle coffee" {
		t.Errorf("got %q", got)
	}
}
