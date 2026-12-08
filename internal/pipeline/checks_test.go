package pipeline

import (
	"testing"
	"time"

	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/journal"
	"github.com/rmwarriner/simplefin-go/internal/model"
)

func TestCheckNumbers(t *testing.T) {
	for in, want := range map[string]string{
		"CHECK 1042": "1042", "Check #1042": "1042", "CHK# 01042": "1042", "CHECK PAID 1042": "1042",
		"ck no. 1042": "1042", "cheque 77": "77", "CHECKCARD 0412 STARBUCKS": "", "WHOLE FOODS #123": "",
		"CHECKING TRANSFER": "",
	} {
		if got := TxnCheckNumber(model.Transaction{Description: in}); got != want {
			t.Errorf("TxnCheckNumber(%q) = %q, want %q", in, got, want)
		}
	}
	for e, want := range map[*journal.Entry]string{
		{Code: "1042"}: "1042",
		{Code: "ABC"}:  "",
		{Payee: "Joe's Plumbing", Narration: "check 1042"}: "1042",
		{Payee: "Joe's Plumbing #1042"}:                    "1042",
		{Meta: map[string]string{"check": `"1042"`}}:       "1042",
		{Payee: "Whole Foods"}:                             "",
	} {
		if got := EntryCheckNumber(e); got != want {
			t.Errorf("EntryCheckNumber(%+v) = %q, want %q", e, got, want)
		}
	}
}

func TestMatchWindow(t *testing.T) {
	p := &config.Profile{}
	bank := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	ago := func(d int) time.Time { return bank.AddDate(0, 0, -d) }
	cases := []struct {
		name      string
		e         *journal.Entry
		bankCheck string
		ok        bool
		check     string
	}{
		{"cleared, near", &journal.Entry{Date: ago(3), Flag: "*"}, "", true, ""},
		{"cleared, too old", &journal.Entry{Date: ago(10), Flag: "*"}, "", false, ""},
		{"pending, 25 days", &journal.Entry{Date: ago(25), Flag: "!"}, "", true, ""},
		{"unflagged, 25 days", &journal.Entry{Date: ago(25), Flag: ""}, "", true, ""},
		{"pending, 40 days", &journal.Entry{Date: ago(40), Flag: "!"}, "", false, ""},
		{"entry far after bank", &journal.Entry{Date: bank.AddDate(0, 0, 10), Flag: "!"}, "", false, ""},
		{"check matches, 90 days, cleared flag", &journal.Entry{Date: ago(90), Flag: "*", Code: "1042"}, "1042", true, "1042"},
		{"check matches, too old", &journal.Entry{Date: ago(200), Flag: "!", Code: "1042"}, "1042", false, ""},
		{"check differs", &journal.Entry{Date: ago(1), Flag: "!", Code: "1043"}, "1042", false, ""},
		{"bank has check, entry none, pending", &journal.Entry{Date: ago(20), Flag: "!"}, "1042", true, ""},
	}
	for _, c := range cases {
		check, ok := matchWindow(c.e, bank, c.bankCheck, p)
		if ok != c.ok || (ok && check != c.check) {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", c.name, check, ok, c.check, c.ok)
		}
	}
	p.PendingMatchDays = 45
	if _, ok := matchWindow(&journal.Entry{Date: ago(40), Flag: "!"}, bank, "", p); !ok {
		t.Error("pending_match_days should widen the window")
	}
}
