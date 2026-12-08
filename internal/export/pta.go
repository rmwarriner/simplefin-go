// Package export renders transactions as PTA journals and financial
// interchange formats.
package export

import (
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rmwarriner/simplefin-go/internal/journal"
)

// PTATxn is a two-posting transaction ready to render.
type PTATxn struct {
	Date      time.Time
	Flag      string // "*" or "!"
	Payee     string
	Narration string
	Account   string // the bank account
	Amount    decimal.Decimal
	Commodity string
	Contra    string
	ID        string // simplefin-txn value
}

// PTABalance is a balance assertion.
type PTABalance struct {
	Date      time.Time // the day the balance is as of (end of day)
	Account   string
	Amount    decimal.Decimal
	Commodity string
}

const amountCol = 52

func pad(indent, acct string) string {
	s := indent + acct
	n := amountCol - len(s)
	if n < 2 {
		n = 2
	}
	return s + strings.Repeat(" ", n)
}

func clean(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return s
}

// RenderPTA renders transactions and balance assertions in a format.
func RenderPTA(f journal.Format, txns []PTATxn, bals []PTABalance) []string {
	var out []string
	for i, t := range txns {
		if i > 0 {
			out = append(out, "")
		}
		out = append(out, renderTxn(f, t)...)
	}
	for _, b := range bals {
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, renderBalance(f, b)...)
	}
	return out
}

func renderTxn(f journal.Format, t PTATxn) []string {
	amt := journal.FormatAmount(t.Amount) + " " + t.Commodity
	payee, narr := clean(t.Payee), clean(t.Narration)
	if strings.EqualFold(payee, narr) {
		narr = ""
	}
	flag := t.Flag
	if flag == "" {
		flag = "*"
	}
	switch f {
	case journal.Beancount:
		return []string{
			fmt.Sprintf("%s %s %s %s", t.Date.Format("2006-01-02"), flag, journal.Quote(payee), journal.Quote(narr)),
			pad("  ", t.Account) + amt,
			"    " + journal.KeyTxn + ": " + journal.Quote(t.ID),
			"  " + t.Contra,
		}
	case journal.HLedger:
		desc := hlSafe(payee)
		if narr != "" {
			desc += " | " + hlSafe(narr)
		}
		return []string{
			fmt.Sprintf("%s %s %s", t.Date.Format("2006-01-02"), flag, desc),
			pad("    ", t.Account) + amt,
			"      ; " + journal.KeyTxn + ": " + t.ID,
			"    " + t.Contra,
		}
	default: // Ledger
		lines := []string{fmt.Sprintf("%s %s %s", t.Date.Format("2006/01/02"), flag, ledgerSafe(payee))}
		if narr != "" {
			lines = append(lines, "    ; "+ledgerSafe(narr))
		}
		return append(lines,
			pad("    ", t.Account)+amt,
			"      ; "+journal.KeyTxn+": "+t.ID,
			"    "+t.Contra,
		)
	}
}

func renderBalance(f journal.Format, b PTABalance) []string {
	amt := journal.FormatAmount(b.Amount) + " " + b.Commodity
	switch f {
	case journal.Beancount:
		// Beancount checks balances at the start of the day.
		return []string{fmt.Sprintf("%s balance %s  %s", b.Date.AddDate(0, 0, 1).Format("2006-01-02"), b.Account, amt)}
	case journal.HLedger:
		return []string{
			b.Date.Format("2006-01-02") + " * SimpleFIN balance",
			pad("    ", b.Account) + "0 " + b.Commodity + " = " + amt,
		}
	default:
		return []string{
			b.Date.Format("2006/01/02") + " * SimpleFIN balance",
			pad("    ", b.Account) + "0 " + b.Commodity + " = " + amt,
		}
	}
}

// hledger: ';' starts a comment and '|' splits payee from note.
func hlSafe(s string) string {
	return strings.NewReplacer(";", ",", "|", "/").Replace(s)
}

// ledger: ';' starts a note, and "word: " inside a note is read as metadata.
func ledgerSafe(s string) string {
	s = strings.ReplaceAll(s, ";", ",")
	return strings.ReplaceAll(s, ": ", " - ")
}
