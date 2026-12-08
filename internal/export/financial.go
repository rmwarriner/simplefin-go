package export

import (
	"crypto/sha1"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rmwarriner/simplefin-go/internal/model"
)

// AccountInfo is per-account export metadata.
type AccountInfo struct {
	Account model.Account
	Type    string // checking | savings | creditcard | moneymarket | creditline | cash | asset | liability | investment
	BankID  string
	AcctID  string
	IntuBID string
	Label   string // PTA name or display name
}

// GuessType infers an account type from its name and balance.
func GuessType(a model.Account) string {
	n := strings.ToLower(a.Name)
	switch {
	case containsAny(n, "credit card", "card", "visa", "mastercard", "amex", "discover"):
		return "creditcard"
	case containsAny(n, "line of credit", "heloc", "loc"):
		return "creditline"
	case containsAny(n, "money market"):
		return "moneymarket"
	case containsAny(n, "saving"):
		return "savings"
	case containsAny(n, "brokerage", "ira", "401k", "401(k)", "invest", "roth"):
		return "investment"
	case containsAny(n, "loan", "mortgage"):
		return "liability"
	}
	return "checking"
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// Data is what the exporters work from.
type Data struct {
	Accounts     []AccountInfo
	Transactions []model.Transaction
	Start, End   time.Time // requested range (zero = unbounded)
	DateField    string    // posted | transacted
	PayeeField   string    // payee | description | memo
	Now          time.Time
}

func (d *Data) byAccount() map[string][]model.Transaction {
	m := map[string][]model.Transaction{}
	for _, t := range d.Transactions {
		m[t.AccountID] = append(m[t.AccountID], t)
	}
	for _, ts := range m {
		sort.SliceStable(ts, func(i, j int) bool { return ts[i].Date(d.DateField).Before(ts[j].Date(d.DateField)) })
	}
	return m
}

func (d *Data) now() time.Time {
	if d.Now.IsZero() {
		return time.Now()
	}
	return d.Now
}

// ---------------------------------------------------------------------------
// CSV

// CSVColumns are the available CSV columns.
var CSVColumns = []string{"date", "posted", "transacted", "account", "account_id", "org", "payee", "description", "memo", "amount", "currency", "status", "id"}

// DefaultCSVColumns is the default column set.
var DefaultCSVColumns = []string{"date", "account", "payee", "description", "memo", "amount", "currency", "status", "id"}

// CSVOptions control CSV output.
type CSVOptions struct {
	Columns    []string
	DateFormat string // Go layout
	Delimiter  rune
	NoHeader   bool
}

// WriteCSV writes transactions as CSV.
func WriteCSV(w io.Writer, d *Data, o CSVOptions) error {
	if len(o.Columns) == 0 {
		o.Columns = DefaultCSVColumns
	}
	for _, c := range o.Columns {
		if !contains(CSVColumns, c) {
			return fmt.Errorf("unknown CSV column %q (available: %s)", c, strings.Join(CSVColumns, ", "))
		}
	}
	if o.DateFormat == "" {
		o.DateFormat = "2006-01-02"
	}
	accts := map[string]AccountInfo{}
	for _, a := range d.Accounts {
		accts[a.Account.ID] = a
	}
	cw := csv.NewWriter(w)
	if o.Delimiter != 0 {
		cw.Comma = o.Delimiter
	}
	if !o.NoHeader {
		if err := cw.Write(o.Columns); err != nil {
			return err
		}
	}
	fmtDate := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Format(o.DateFormat)
	}
	for _, t := range d.Transactions {
		a := accts[t.AccountID]
		row := make([]string, len(o.Columns))
		for i, c := range o.Columns {
			switch c {
			case "date":
				row[i] = fmtDate(t.Date(d.DateField))
			case "posted":
				row[i] = fmtDate(t.Posted)
			case "transacted":
				row[i] = fmtDate(t.TransactedAt)
			case "account":
				row[i] = a.Label
			case "account_id":
				row[i] = t.AccountID
			case "org":
				row[i] = a.Account.OrgName
			case "payee":
				row[i] = t.Field(orDefault(d.PayeeField, "payee"))
			case "description":
				row[i] = t.Description
			case "memo":
				row[i] = t.Memo
			case "amount":
				row[i] = t.Amount.StringFixed(2)
			case "currency":
				row[i] = a.Account.Commodity("USD")
			case "status":
				row[i] = status(t)
			case "id":
				row[i] = t.ID
			}
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func status(t model.Transaction) string {
	if t.Pending {
		return "pending"
	}
	return "posted"
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// ---------------------------------------------------------------------------
// JSON

// WriteJSON writes normalized JSON: {"accounts": [...], "transactions": [...]}.
func WriteJSON(w io.Writer, d *Data) error {
	type acct struct {
		model.Account
		Type  string `json:"type"`
		Label string `json:"label,omitempty"`
	}
	out := struct {
		Accounts     []acct              `json:"accounts"`
		Transactions []model.Transaction `json:"transactions"`
	}{Accounts: []acct{}, Transactions: d.Transactions}
	if out.Transactions == nil {
		out.Transactions = []model.Transaction{}
	}
	for _, a := range d.Accounts {
		out.Accounts = append(out.Accounts, acct{a.Account, a.Type, a.Label})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// WriteRawJSON reconstructs a SimpleFIN /accounts response from the raw
// JSON stored in the cache.
func WriteRawJSON(w io.Writer, d *Data) error {
	by := d.byAccount()
	var accts []map[string]json.RawMessage
	for _, a := range d.Accounts {
		m := map[string]json.RawMessage{}
		if a.Account.Raw != "" {
			if err := json.Unmarshal([]byte(a.Account.Raw), &m); err != nil {
				return err
			}
		}
		var txns []json.RawMessage
		for _, t := range by[a.Account.ID] {
			if t.Raw != "" {
				txns = append(txns, json.RawMessage(t.Raw))
			}
		}
		if txns == nil {
			txns = []json.RawMessage{}
		}
		b, _ := json.Marshal(txns)
		m["transactions"] = b
		accts = append(accts, m)
	}
	if accts == nil {
		accts = []map[string]json.RawMessage{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"errors": []string{}, "accounts": accts})
}

// ---------------------------------------------------------------------------
// QIF

func qifType(t string) string {
	switch t {
	case "creditcard", "creditline":
		return "CCard"
	case "cash":
		return "Cash"
	case "asset", "investment":
		return "Oth A"
	case "liability":
		return "Oth L"
	}
	return "Bank"
}

// WriteQIF writes a QIF file with one !Account section per account.
func WriteQIF(w io.Writer, d *Data) error {
	by := d.byAccount()
	var b strings.Builder
	multi := len(d.Accounts) > 1
	if multi {
		b.WriteString("!Option:AutoSwitch\n")
	}
	for _, a := range d.Accounts {
		ts := by[a.Account.ID]
		typ := qifType(a.Type)
		if multi {
			b.WriteString("!Account\n")
			b.WriteString("N" + qifText(a.Label) + "\n")
			b.WriteString("T" + typ + "\n")
			if a.Account.Balance.Sign() != 0 || !a.Account.BalanceDate.IsZero() {
				b.WriteString("$" + a.Account.Balance.StringFixed(2) + "\n")
			}
			b.WriteString("^\n")
		}
		if len(ts) == 0 && multi {
			continue
		}
		b.WriteString("!Type:" + typ + "\n")
		for _, t := range ts {
			b.WriteString("D" + t.Date(d.DateField).Format("01/02/2006") + "\n")
			b.WriteString("T" + t.Amount.StringFixed(2) + "\n")
			b.WriteString("U" + t.Amount.StringFixed(2) + "\n")
			if t.Pending {
				b.WriteString("C\n")
			} else {
				b.WriteString("C*\n")
			}
			b.WriteString("P" + qifText(t.Field(orDefault(d.PayeeField, "payee"))) + "\n")
			if memo := memoFor(t, d.PayeeField); memo != "" {
				b.WriteString("M" + qifText(memo) + "\n")
			}
			b.WriteString("^\n")
		}
	}
	if multi {
		b.WriteString("!Clear:AutoSwitch\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// memoFor returns descriptive text not already used as the payee.
func memoFor(t model.Transaction, payeeField string) string {
	payee := t.Field(orDefault(payeeField, "payee"))
	var parts []string
	for _, s := range []string{t.Description, t.Memo} {
		if s != "" && !strings.EqualFold(s, payee) && !contains(parts, s) {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " — ")
}

func qifText(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\r", " ")
}

// ---------------------------------------------------------------------------
// OFX / QFX

// OFXOptions select the OFX dialect.
type OFXOptions struct {
	Version int    // 102 (SGML) or 220 (XML)
	QFX     bool   // add Intuit fields
	IntuBID string // default INTU.BID
	Org     string
	FID     string
}

func ofxAcctType(t string) string {
	switch t {
	case "savings":
		return "SAVINGS"
	case "moneymarket":
		return "MONEYMRKT"
	case "creditline":
		return "CREDITLINE"
	}
	return "CHECKING"
}

func isCard(t string) bool { return t == "creditcard" }

// AcctID derives a stable OFX ACCTID (max 22 characters).
func AcctID(a AccountInfo) string {
	if a.AcctID != "" {
		return a.AcctID
	}
	// ACCTID is up to 22 alphanumerics; Quicken rejects spaces and most punctuation.
	id := strings.Map(func(r rune) rune {
		if r < 128 && (r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-') {
			return r
		}
		return -1
	}, a.Account.ID)
	if id != "" && len(id) <= 22 {
		return id
	}
	h := sha1.Sum([]byte(a.Account.ID))
	return strings.ToUpper(hex.EncodeToString(h[:]))[:22]
}

type ofxW struct {
	b   strings.Builder
	xml bool
	ind int
}

func (o *ofxW) open(tag string) {
	o.b.WriteString(strings.Repeat("  ", o.ind) + "<" + tag + ">\n")
	o.ind++
}

func (o *ofxW) close(tag string) {
	o.ind--
	o.b.WriteString(strings.Repeat("  ", o.ind) + "</" + tag + ">\n")
}

func (o *ofxW) leaf(tag, v string) {
	v = ofxEscape(v)
	if o.xml {
		o.b.WriteString(strings.Repeat("  ", o.ind) + "<" + tag + ">" + v + "</" + tag + ">\n")
	} else {
		o.b.WriteString(strings.Repeat("  ", o.ind) + "<" + tag + ">" + v + "\n")
	}
}

func ofxEscape(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func ofxDate(t time.Time) string {
	_, off := t.Zone()
	sign := "+"
	if off < 0 {
		sign = "-"
		off = -off
	}
	h := off / 3600
	name, _ := t.Zone()
	if len(name) > 0 && (name[0] == '+' || name[0] == '-') {
		name = "UTC"
	}
	return fmt.Sprintf("%s.000[%s%d:%s]", t.Format("20060102150405"), sign, h, name)
}

func truncRunes(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// WriteOFX writes an OFX (or QFX) statement download.
func WriteOFX(w io.Writer, d *Data, opt OFXOptions) error {
	if opt.Version == 0 {
		opt.Version = 102
	}
	o := &ofxW{xml: opt.Version >= 200}
	now := d.now()
	uid := func(s string) string {
		h := sha1.Sum([]byte(s))
		return hex.EncodeToString(h[:])[:32]
	}
	if o.xml {
		o.b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="no"?>` + "\n")
		fmt.Fprintf(&o.b, `<?OFX OFXHEADER="200" VERSION="%d" SECURITY="NONE" OLDFILEUID="NONE" NEWFILEUID="NONE"?>`+"\n", opt.Version)
	} else {
		o.b.WriteString("OFXHEADER:100\nDATA:OFXSGML\nVERSION:102\nSECURITY:NONE\nENCODING:USASCII\nCHARSET:1252\nCOMPRESSION:NONE\nOLDFILEUID:NONE\nNEWFILEUID:NONE\n\n")
	}
	o.open("OFX")
	o.open("SIGNONMSGSRSV1")
	o.open("SONRS")
	o.open("STATUS")
	o.leaf("CODE", "0")
	o.leaf("SEVERITY", "INFO")
	o.close("STATUS")
	o.leaf("DTSERVER", ofxDate(now))
	o.leaf("LANGUAGE", "ENG")
	org, fid := opt.Org, opt.FID
	if org == "" && len(d.Accounts) > 0 {
		org = d.Accounts[0].Account.OrgName
	}
	if org == "" {
		org = "SimpleFIN"
	}
	if fid == "" {
		fid = "10898"
		if opt.QFX && opt.IntuBID != "" {
			fid = opt.IntuBID
		}
	}
	o.open("FI")
	o.leaf("ORG", truncRunes(org, 32))
	o.leaf("FID", fid)
	o.close("FI")
	if opt.QFX {
		bid := opt.IntuBID
		if bid == "" && len(d.Accounts) > 0 {
			bid = d.Accounts[0].IntuBID
		}
		if bid == "" {
			bid = "3000"
		}
		o.leaf("INTU.BID", bid)
		o.leaf("INTU.USERID", "simplefin")
	}
	o.close("SONRS")
	o.close("SIGNONMSGSRSV1")

	by := d.byAccount()
	var bank, cards []AccountInfo
	for _, a := range d.Accounts {
		if isCard(a.Type) {
			cards = append(cards, a)
		} else {
			bank = append(bank, a)
		}
	}
	stmt := func(a AccountInfo, card bool) {
		ts := by[a.Account.ID]
		rs, trnrs := "STMTRS", "STMTTRNRS"
		if card {
			rs, trnrs = "CCSTMTRS", "CCSTMTTRNRS"
		}
		o.open(trnrs)
		o.leaf("TRNUID", uid(a.Account.ID+now.String()))
		o.open("STATUS")
		o.leaf("CODE", "0")
		o.leaf("SEVERITY", "INFO")
		o.close("STATUS")
		o.open(rs)
		o.leaf("CURDEF", a.Account.Commodity("USD"))
		if card {
			o.open("CCACCTFROM")
			o.leaf("ACCTID", AcctID(a))
			o.close("CCACCTFROM")
		} else {
			o.open("BANKACCTFROM")
			bankID := a.BankID
			if bankID == "" {
				bankID = "000000000"
			}
			o.leaf("BANKID", bankID)
			o.leaf("ACCTID", AcctID(a))
			o.leaf("ACCTTYPE", ofxAcctType(a.Type))
			o.close("BANKACCTFROM")
		}
		start, end := d.Start, d.End
		if start.IsZero() && len(ts) > 0 {
			start = ts[0].Date(d.DateField)
		}
		if start.IsZero() {
			start = now
		}
		if end.IsZero() {
			end = now
		}
		o.open("BANKTRANLIST")
		o.leaf("DTSTART", ofxDate(start))
		o.leaf("DTEND", ofxDate(end))
		for _, t := range ts {
			o.open("STMTTRN")
			typ := "DEBIT"
			if t.Amount.Sign() > 0 {
				typ = "CREDIT"
			}
			o.leaf("TRNTYPE", typ)
			o.leaf("DTPOSTED", ofxDate(t.Date(d.DateField)))
			if !t.TransactedAt.IsZero() {
				o.leaf("DTUSER", ofxDate(t.TransactedAt))
			}
			o.leaf("TRNAMT", t.Amount.StringFixed(2))
			o.leaf("FITID", t.ID)
			o.leaf("NAME", truncRunes(orDefault(t.Field(orDefault(d.PayeeField, "payee")), "UNKNOWN"), 32))
			if memo := memoFor(t, d.PayeeField); memo != "" {
				o.leaf("MEMO", truncRunes(memo, 255))
			}
			o.close("STMTTRN")
		}
		o.close("BANKTRANLIST")
		o.open("LEDGERBAL")
		o.leaf("BALAMT", a.Account.Balance.StringFixed(2))
		bd := a.Account.BalanceDate
		if bd.IsZero() {
			bd = now
		}
		o.leaf("DTASOF", ofxDate(bd))
		o.close("LEDGERBAL")
		if a.Account.Available != nil {
			o.open("AVAILBAL")
			o.leaf("BALAMT", a.Account.Available.StringFixed(2))
			o.leaf("DTASOF", ofxDate(bd))
			o.close("AVAILBAL")
		}
		o.close(rs)
		o.close(trnrs)
	}
	if len(bank) > 0 {
		o.open("BANKMSGSRSV1")
		for _, a := range bank {
			stmt(a, false)
		}
		o.close("BANKMSGSRSV1")
	}
	if len(cards) > 0 {
		o.open("CREDITCARDMSGSRSV1")
		for _, a := range cards {
			stmt(a, true)
		}
		o.close("CREDITCARDMSGSRSV1")
	}
	o.close("OFX")
	out := o.b.String()
	if !o.xml {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	_, err := io.WriteString(w, out)
	return err
}

// Sum is a helper used by tests and summaries.
func Sum(ts []model.Transaction) decimal.Decimal {
	s := decimal.Zero
	for _, t := range ts {
		s = s.Add(t.Amount)
	}
	return s
}
