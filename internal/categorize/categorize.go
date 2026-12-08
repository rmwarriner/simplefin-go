// Package categorize picks the contra account for a downloaded
// transaction: user rules first, then transfer pairing, then journal
// history, then the account's fallback.
package categorize

import (
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/model"
)

// Rule is a compiled config.Rule.
type Rule struct {
	config.Rule
	re *regexp.Regexp
}

// Compile compiles rules, skipping invalid ones (they are validated on add).
func Compile(rules []config.Rule) []Rule {
	var out []Rule
	for _, r := range rules {
		re, err := regexp.Compile("(?i)" + r.Pattern)
		if err != nil {
			continue
		}
		out = append(out, Rule{Rule: r, re: re})
	}
	return out
}

// Match returns the first rule matching t on the given PTA account.
func Match(rules []Rule, t model.Transaction, ptaAccount string) *Rule {
	for i := range rules {
		r := &rules[i]
		if r.Only != "" && r.Only != t.AccountID && r.Only != ptaAccount {
			continue
		}
		if r.Sign == "in" && t.Amount.Sign() <= 0 || r.Sign == "out" && t.Amount.Sign() >= 0 {
			continue
		}
		var hay []string
		switch r.Field {
		case "payee":
			hay = []string{t.Payee}
		case "description":
			hay = []string{t.Description}
		case "memo":
			hay = []string{t.Memo}
		default:
			hay = []string{t.Payee, t.Description, t.Memo}
		}
		for _, h := range hay {
			if h != "" && r.re.MatchString(h) {
				return r
			}
		}
	}
	return nil
}

// History maps normalized payees to the contra accounts used for them.
type History struct {
	counts map[string]map[string]int
}

// NewHistory starts an empty history.
func NewHistory() *History { return &History{counts: map[string]map[string]int{}} }

// Add records that payee was booked to account.
func (h *History) Add(payee, account string) {
	k := NormalizePayee(payee)
	if k == "" || account == "" {
		return
	}
	if h.counts[k] == nil {
		h.counts[k] = map[string]int{}
	}
	h.counts[k][account]++
}

// Guess returns the most common account for payee, ignoring any in skip.
func (h *History) Guess(payee string, skip func(string) bool) string {
	k := NormalizePayee(payee)
	m := h.counts[k]
	if len(m) == 0 {
		return ""
	}
	type kv struct {
		a string
		n int
	}
	var xs []kv
	for a, n := range m {
		if skip != nil && skip(a) {
			continue
		}
		xs = append(xs, kv{a, n})
	}
	if len(xs) == 0 {
		return ""
	}
	sort.Slice(xs, func(i, j int) bool {
		if xs[i].n != xs[j].n {
			return xs[i].n > xs[j].n
		}
		return xs[i].a < xs[j].a
	})
	return xs[0].a
}

// NormalizePayee reduces a payee to a stable key: lowercase letters only,
// digits and punctuation removed, first four words.
func NormalizePayee(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	words := strings.Fields(b.String())
	var keep []string
	for _, w := range words {
		if len(w) < 2 {
			continue
		}
		keep = append(keep, w)
		if len(keep) == 4 {
			break
		}
	}
	return strings.Join(keep, " ")
}

// TransferPairs finds transactions that have an opposite-amount partner in
// a different account within window days. It returns the set of keys that
// are one side of a transfer.
func TransferPairs(candidates []model.Transaction, all []model.Transaction, window int, dateField func(model.Transaction) time.Time) map[string]string {
	out := map[string]string{}
	byAmt := map[string][]model.Transaction{}
	for _, t := range all {
		byAmt[t.Amount.Neg().String()] = append(byAmt[t.Amount.Neg().String()], t)
	}
	maxGap := time.Duration(window) * 24 * time.Hour
	for _, c := range candidates {
		if c.Amount.IsZero() {
			continue
		}
		var best *model.Transaction
		var bestGap time.Duration
		for _, o := range byAmt[c.Amount.String()] {
			if o.AccountID == c.AccountID {
				continue
			}
			gap := dateField(c).Sub(dateField(o))
			if gap < 0 {
				gap = -gap
			}
			if gap > maxGap {
				continue
			}
			if best == nil || gap < bestGap {
				o := o
				best, bestGap = &o, gap
			}
		}
		if best != nil {
			out[c.Key()] = best.Key()
		}
	}
	return out
}
