// Package simplefin is a client for the SimpleFIN Bridge protocol.
//
// Protocol summary: a setup token is the base64 of a claim URL; POSTing to
// the claim URL (once) returns an access URL with embedded Basic-auth
// credentials. GET {access}/accounts returns accounts with transactions.
package simplefin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rmwarriner/simplefin-go/internal/logx"
	"github.com/rmwarriner/simplefin-go/internal/model"
)

// Client talks to a SimpleFIN server.
type Client struct {
	HTTP      *http.Client
	UserAgent string
}

// New returns a client with sane timeouts.
func New() *Client {
	return &Client{HTTP: &http.Client{Timeout: 90 * time.Second}, UserAgent: "simplefin-go"}
}

// DecodeSetupToken returns the claim URL encoded in a setup token.
func DecodeSetupToken(token string) (string, error) {
	token = strings.TrimSpace(token)
	var raw []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		raw, err = enc.DecodeString(token)
		if err == nil {
			break
		}
	}
	if err != nil {
		return "", fmt.Errorf("setup token is not valid base64: %w", err)
	}
	u, err := url.Parse(strings.TrimSpace(string(raw)))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("setup token does not contain a claim URL")
	}
	return u.String(), nil
}

// Claim exchanges a setup token for an access URL. Setup tokens can only be
// claimed once.
func (c *Client) Claim(ctx context.Context, setupToken string) (string, error) {
	claimURL, err := DecodeSetupToken(setupToken)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, claimURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Length", "0")
	req.Header.Set("User-Agent", c.UserAgent)
	slog.Info("claiming setup token", "host", req.URL.Host) // never log the token or claim path
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("claiming setup token: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusForbidden {
		return "", errors.New("setup token was rejected (it may already have been claimed, or be compromised)")
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("claiming setup token: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	access := strings.TrimSpace(string(body))
	if _, err := ParseAccessURL(access); err != nil {
		return "", fmt.Errorf("claim returned an unexpected response: %w", err)
	}
	return access, nil
}

// AccessURL is a parsed access URL.
type AccessURL struct {
	Base     *url.URL // without credentials
	Username string
	Password string
}

// ParseAccessURL splits the credentials out of an access URL.
func ParseAccessURL(s string) (*AccessURL, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		return nil, errors.New("access URL must be an http(s) URL")
	}
	a := &AccessURL{}
	if u.User != nil {
		a.Username = u.User.Username()
		a.Password, _ = u.User.Password()
	}
	u.User = nil
	u.Path = strings.TrimSuffix(u.Path, "/")
	a.Base = u
	return a, nil
}

// Redacted is the access URL with its password masked, safe to print.
func Redacted(s string) string {
	a, err := ParseAccessURL(s)
	if err != nil {
		return "(invalid access URL)"
	}
	if a.Username == "" {
		return a.Base.String()
	}
	return a.Base.Scheme + "://" + a.Username + ":****@" + a.Base.Host + a.Base.Path
}

// Options select what /accounts returns.
type Options struct {
	Start        time.Time // zero = server default
	End          time.Time // zero = now
	Pending      bool
	AccountIDs   []string
	BalancesOnly bool
}

// Response is a decoded /accounts response.
type Response struct {
	Errors       []string
	Accounts     []model.Account
	Transactions []model.Transaction
	Raw          []byte
}

type wireResponse struct {
	Errors  []string `json:"errors"`
	ErrList []struct {
		Code string `json:"code"`
		Msg  string `json:"msg"`
	} `json:"errlist"`
	Connections []struct {
		ConnID string `json:"conn_id"`
		Name   string `json:"name"`
		OrgID  string `json:"org_id"`
		OrgURL string `json:"org_url"`
	} `json:"connections"`
	Accounts []json.RawMessage `json:"accounts"`
}

type wireAccount struct {
	Org *struct {
		Domain string `json:"domain"`
		Name   string `json:"name"`
		ID     string `json:"id"`
	} `json:"org"`
	ConnID           string            `json:"conn_id"`
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Currency         string            `json:"currency"`
	Balance          flexAmount        `json:"balance"`
	AvailableBalance flexAmount        `json:"available-balance"`
	BalanceDate      int64             `json:"balance-date"`
	Transactions     []json.RawMessage `json:"transactions"`
}

type wireTxn struct {
	ID           string     `json:"id"`
	Posted       int64      `json:"posted"`
	Amount       flexAmount `json:"amount"`
	Description  string     `json:"description"`
	Payee        string     `json:"payee"`
	Memo         string     `json:"memo"`
	TransactedAt int64      `json:"transacted_at"`
	Pending      bool       `json:"pending"`
}

// Accounts fetches /accounts.
func (c *Client) Accounts(ctx context.Context, accessURL string, opt Options) (*Response, error) {
	a, err := ParseAccessURL(accessURL)
	if err != nil {
		return nil, err
	}
	u := *a.Base
	u.Path += "/accounts"
	q := url.Values{}
	if !opt.Start.IsZero() {
		q.Set("start-date", strconv.FormatInt(opt.Start.Unix(), 10))
	}
	if !opt.End.IsZero() {
		q.Set("end-date", strconv.FormatInt(opt.End.Unix(), 10))
	}
	if opt.Pending {
		q.Set("pending", "1")
	}
	if opt.BalancesOnly {
		q.Set("balances-only", "1")
	}
	for _, id := range opt.AccountIDs {
		q.Add("account", id)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if a.Username != "" || a.Password != "" {
		req.SetBasicAuth(a.Username, a.Password)
	}
	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Accept", "application/json")
	slog.Debug("HTTP request", "method", "GET", "url", u.String()) // u carries no credentials
	began := time.Now()
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// Never leak credentials through the error's URL.
		var ue *url.Error
		if errors.As(err, &ue) {
			return nil, fmt.Errorf("fetching accounts: %w", ue.Err)
		}
		return nil, fmt.Errorf("fetching accounts: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return nil, err
	}
	slog.Debug("HTTP response", "status", resp.StatusCode, "bytes", len(body), "took", time.Since(began))
	logx.Trace("response body", "body", string(body))
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return nil, errors.New("access was denied (HTTP 403): the access URL may have been revoked; run `simplefin-go setup` with a new setup token")
	case resp.StatusCode == http.StatusPaymentRequired:
		return nil, errors.New("SimpleFIN subscription payment is required (HTTP 402)")
	case resp.StatusCode/100 != 2:
		return nil, fmt.Errorf("fetching accounts: HTTP %d: %s", resp.StatusCode, truncate(strings.TrimSpace(string(body)), 300))
	}
	out, err := Decode(body)
	if err != nil {
		return nil, err
	}
	slog.Debug("decoded response", "accounts", len(out.Accounts), "transactions", len(out.Transactions), "messages", len(out.Errors))
	for _, m := range out.Errors {
		slog.Info("SimpleFIN message", "msg", m)
	}
	return out, nil
}

// Decode parses a raw /accounts response body.
func Decode(body []byte) (*Response, error) {
	var w wireResponse
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("decoding SimpleFIN response: %w", err)
	}
	out := &Response{Errors: append([]string(nil), w.Errors...), Raw: body}
	for _, e := range w.ErrList {
		msg := e.Msg
		if e.Code != "" {
			msg = e.Code + ": " + msg
		}
		out.Errors = append(out.Errors, msg)
	}
	conns := map[string]struct{ name, id, url string }{}
	for _, c := range w.Connections {
		conns[c.ConnID] = struct{ name, id, url string }{c.Name, c.OrgID, c.OrgURL}
	}
	for _, rawAcct := range w.Accounts {
		var wa wireAccount
		d := json.NewDecoder(strings.NewReader(string(rawAcct)))
		d.UseNumber()
		if err := d.Decode(&wa); err != nil {
			return nil, fmt.Errorf("decoding account: %w", err)
		}
		acct := model.Account{
			ID:       wa.ID,
			Name:     wa.Name,
			Currency: wa.Currency,
			Raw:      stripTransactions(rawAcct),
		}
		if wa.Org != nil {
			acct.OrgName, acct.OrgDomain, acct.OrgID = wa.Org.Name, wa.Org.Domain, wa.Org.ID
		} else if c, ok := conns[wa.ConnID]; ok {
			acct.OrgName, acct.OrgID, acct.OrgDomain = c.name, c.id, c.url
		}
		if bal, err := parseAmount(wa.Balance); err == nil {
			acct.Balance = bal
		}
		if wa.AvailableBalance != "" {
			if av, err := parseAmount(wa.AvailableBalance); err == nil {
				acct.Available = &av
			}
		}
		if wa.BalanceDate > 0 {
			acct.BalanceDate = time.Unix(wa.BalanceDate, 0)
		}
		out.Accounts = append(out.Accounts, acct)
		for _, rawTxn := range wa.Transactions {
			var wt wireTxn
			d := json.NewDecoder(strings.NewReader(string(rawTxn)))
			d.UseNumber()
			if err := d.Decode(&wt); err != nil {
				return nil, fmt.Errorf("decoding transaction in %s: %w", wa.ID, err)
			}
			amt, err := parseAmount(wt.Amount)
			if err != nil {
				return nil, fmt.Errorf("transaction %s: bad amount %q", wt.ID, wt.Amount)
			}
			t := model.Transaction{
				ID:          wt.ID,
				AccountID:   wa.ID,
				Amount:      amt,
				Description: strings.TrimSpace(wt.Description),
				Payee:       strings.TrimSpace(wt.Payee),
				Memo:        strings.TrimSpace(wt.Memo),
				Pending:     wt.Pending || wt.Posted == 0,
				Raw:         string(rawTxn),
			}
			if wt.Posted > 0 {
				t.Posted = time.Unix(wt.Posted, 0)
			}
			if wt.TransactedAt > 0 {
				t.TransactedAt = time.Unix(wt.TransactedAt, 0)
			}
			out.Transactions = append(out.Transactions, t)
		}
	}
	return out, nil
}

// flexAmount accepts amounts as JSON strings or numbers. Servers send
// strings like "-05.50" that are not valid JSON numbers.
type flexAmount string

func (f *flexAmount) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		*f = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		s = str
	}
	*f = flexAmount(strings.TrimSpace(s))
	return nil
}

func parseAmount(n flexAmount) (decimal.Decimal, error) {
	s := strings.ReplaceAll(strings.TrimSpace(string(n)), ",", "")
	if s == "" {
		return decimal.Zero, nil
	}
	return decimal.NewFromString(s)
}

func stripTransactions(raw json.RawMessage) string {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return string(raw)
	}
	delete(m, "transactions")
	delete(m, "holdings")
	b, err := json.Marshal(m)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
