// Package model holds the normalized SimpleFIN data types shared by every
// other package.
package model

import (
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// Account is a SimpleFIN account with its latest balance.
type Account struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Currency    string           `json:"currency"`
	OrgName     string           `json:"org_name,omitempty"`
	OrgDomain   string           `json:"org_domain,omitempty"`
	OrgID       string           `json:"org_id,omitempty"`
	Balance     decimal.Decimal  `json:"balance"`
	Available   *decimal.Decimal `json:"available_balance,omitempty"`
	BalanceDate time.Time        `json:"balance_date"`
	Raw         string           `json:"-"` // raw JSON of the account object (without transactions)
}

// DisplayName is "Org — Name" when the organization is known.
func (a Account) DisplayName() string {
	if a.OrgName != "" {
		return a.OrgName + " — " + a.Name
	}
	return a.Name
}

// Commodity returns the account's currency as a PTA commodity symbol.
// SimpleFIN uses ISO codes, or a URL for custom currencies.
func (a Account) Commodity(fallback string) string {
	return CommodityFor(a.Currency, fallback)
}

// CommodityFor converts a SimpleFIN currency to a PTA commodity symbol.
func CommodityFor(cur, fallback string) string {
	cur = strings.TrimSpace(cur)
	if cur == "" || strings.Contains(cur, "/") || strings.Contains(cur, ":") {
		if fallback == "" {
			return "USD"
		}
		return fallback
	}
	return strings.ToUpper(cur)
}

// Transaction is a single SimpleFIN transaction.
type Transaction struct {
	ID           string          `json:"id"`
	AccountID    string          `json:"account_id"`
	Posted       time.Time       `json:"posted"`
	TransactedAt time.Time       `json:"transacted_at,omitzero"`
	Amount       decimal.Decimal `json:"amount"`
	Description  string          `json:"description"`
	Payee        string          `json:"payee,omitempty"`
	Memo         string          `json:"memo,omitempty"`
	Pending      bool            `json:"pending"`
	Raw          string          `json:"-"`
}

// Key is the globally unique identifier for a transaction: SimpleFIN
// transaction IDs are only unique within their account.
func (t Transaction) Key() string { return t.AccountID + "/" + t.ID }

// Date returns the transaction date using the preferred field ("posted" or
// "transacted"), falling back to whichever is set.
func (t Transaction) Date(field string) time.Time {
	if field == "transacted" && !t.TransactedAt.IsZero() {
		return t.TransactedAt
	}
	if t.Posted.IsZero() {
		return t.TransactedAt
	}
	return t.Posted
}

// Field returns one of payee, description or memo, falling back to the
// description and then to the payee when the requested field is empty.
func (t Transaction) Field(name string) string {
	var v string
	switch name {
	case "payee":
		v = t.Payee
	case "memo":
		v = t.Memo
	default:
		v = t.Description
	}
	if strings.TrimSpace(v) == "" {
		v = t.Description
	}
	if strings.TrimSpace(v) == "" {
		v = t.Payee
	}
	return strings.TrimSpace(v)
}

// Day truncates a time to midnight in its own location.
func Day(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}
