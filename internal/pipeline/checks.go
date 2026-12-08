package pipeline

import (
	"regexp"
	"strings"
	"time"

	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/journal"
	"github.com/rmwarriner/simplefin-go/internal/model"
)

// CheckClearDays is how long after its date an entry with a matching check
// number can still match: banks may honor checks for about six months.
const CheckClearDays = 180

// "CHECK 1042", "Check #1042", "CHK# 1042", "CHECK PAID 1042", "ck no. 1042".
var checkRe = regexp.MustCompile(`(?i)\b(?:check|chk|cheque|ck)(?:\s+paid)?\s*(?:no\.?|num(?:ber)?\.?|#)?\s*#?\s*(\d{2,10})\b`)

func checkIn(texts ...string) string {
	for _, s := range texts {
		if m := checkRe.FindStringSubmatch(s); m != nil {
			return strings.TrimLeft(m[1], "0")
		}
	}
	return ""
}

// TxnCheckNumber finds a check number in a downloaded transaction.
func TxnCheckNumber(t model.Transaction) string {
	return checkIn(t.Description, t.Payee, t.Memo)
}

// EntryCheckNumber finds a check number on a journal entry: an all-digit
// hledger/Ledger code like (1042), a check/check-number metadata value, or
// "check 1042" / "#1042" in the payee or narration.
func EntryCheckNumber(e *journal.Entry) string {
	if isDigits(e.Code) {
		return strings.TrimLeft(e.Code, "0")
	}
	for _, k := range []string{"check", "check-number", "check_number", "checknum"} {
		if v := strings.Trim(e.Meta[k], `" `); isDigits(v) {
			return strings.TrimLeft(v, "0")
		}
	}
	if n := checkIn(e.Payee, e.Narration); n != "" {
		return n
	}
	for _, s := range []string{e.Payee, e.Narration} {
		if m := hashNumRe.FindStringSubmatch(s); m != nil {
			return strings.TrimLeft(m[1], "0")
		}
	}
	return ""
}

var hashNumRe = regexp.MustCompile(`(?:^|\s)#(\d{2,10})\b`)

func isDigits(s string) bool {
	if s == "" || len(s) > 10 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// matchWindow decides whether a hand-entered entry is close enough in time to
// a download dated bank to be offered as the same transaction, and returns
// the check number when both sides carry the same one.
//
//   - Check numbers on both sides that differ: never the same transaction.
//   - Matching check numbers: up to CheckClearDays after the entry's date.
//   - Pending entries (! or no flag): up to pending_match_days after.
//   - Otherwise: within fuzzy_days either way.
//
// A download is never matched to an entry dated more than fuzzy_days after it.
func matchWindow(e *journal.Entry, bank time.Time, bankCheck string, p *config.Profile) (string, bool) {
	lag := int(model.Day(bank).Sub(model.Day(e.Date)).Hours() / 24) // days from the entry to the bank date
	if lag < -p.Fuzzy() {
		return "", false
	}
	entryCheck := ""
	if bankCheck != "" {
		entryCheck = EntryCheckNumber(e)
	}
	switch {
	case bankCheck != "" && entryCheck != "":
		if bankCheck != entryCheck {
			return "", false
		}
		return bankCheck, lag <= CheckClearDays
	case e.Pending():
		return "", lag <= max(p.PendingMatch(), p.Fuzzy())
	}
	return "", lag <= p.Fuzzy()
}
