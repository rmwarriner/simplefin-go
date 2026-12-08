// Package cache stores fetched SimpleFIN data in SQLite so that exports do
// not spend the ~24 requests/day API budget.
package cache

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/shopspring/decimal"
	_ "modernc.org/sqlite"

	"github.com/rmwarriner/simplefin-go/internal/logx"
	"github.com/rmwarriner/simplefin-go/internal/model"
)

// Cache is a SQLite-backed store.
type Cache struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS accounts (
  profile TEXT NOT NULL, id TEXT NOT NULL,
  name TEXT, currency TEXT, org_name TEXT, org_domain TEXT, org_id TEXT,
  balance TEXT, available TEXT, balance_date INTEGER, raw TEXT, updated_at INTEGER,
  PRIMARY KEY (profile, id));
CREATE TABLE IF NOT EXISTS transactions (
  profile TEXT NOT NULL, account_id TEXT NOT NULL, id TEXT NOT NULL,
  posted INTEGER, transacted_at INTEGER, amount TEXT, description TEXT, payee TEXT, memo TEXT,
  pending INTEGER, raw TEXT, fetched_at INTEGER,
  PRIMARY KEY (profile, account_id, id));
CREATE TABLE IF NOT EXISTS requests (profile TEXT NOT NULL, at INTEGER NOT NULL, kind TEXT);
CREATE TABLE IF NOT EXISTS sync_state (
  profile TEXT NOT NULL, account_id TEXT NOT NULL,
  fetched_through INTEGER, fetched_from INTEGER, last_synced INTEGER, last_balance_date INTEGER,
  PRIMARY KEY (profile, account_id));
CREATE TABLE IF NOT EXISTS messages (profile TEXT NOT NULL, at INTEGER NOT NULL, msg TEXT);
`

// Open opens (creating) the cache database.
func Open(path string) (*Cache, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initializing cache: %w", err)
	}
	return &Cache{db: db}, nil
}

// Close closes the database.
func (c *Cache) Close() error { return c.db.Close() }

func unix(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

func fromUnix(n sql.NullInt64) time.Time {
	if !n.Valid || n.Int64 == 0 {
		return time.Time{}
	}
	return time.Unix(n.Int64, 0)
}

// Request kinds: manual requests were asked for (fetch, --refresh, setup);
// automatic ones happen because the cache was stale.
const (
	KindManual = "manual"
	KindAuto   = "auto"
)

// RecordRequest logs an API request for the daily budget.
func (c *Cache) RecordRequest(profile, kind string) error {
	_, err := c.db.Exec(`INSERT INTO requests(profile, at, kind) VALUES (?, ?, ?)`, profile, time.Now().Unix(), kind)
	return err
}

// RequestsSince counts requests since t.
func (c *Cache) RequestsSince(profile string, t time.Time) (int, error) {
	var n int
	err := c.db.QueryRow(`SELECT COUNT(*) FROM requests WHERE profile = ? AND at >= ?`, profile, t.Unix()).Scan(&n)
	return n, err
}

// LastRequest returns the time of the most recent API request.
func (c *Cache) LastRequest(profile string) (time.Time, error) {
	var n sql.NullInt64
	err := c.db.QueryRow(`SELECT MAX(at) FROM requests WHERE profile = ?`, profile).Scan(&n)
	return fromUnix(n), err
}

// SaveMessages stores server-side error/warning messages from the last fetch.
func (c *Cache) SaveMessages(profile string, msgs []string) error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM messages WHERE profile = ?`, profile); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, m := range msgs {
		if _, err := tx.Exec(`INSERT INTO messages(profile, at, msg) VALUES (?, ?, ?)`, profile, now, m); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Messages returns the messages from the last fetch.
func (c *Cache) Messages(profile string) ([]string, error) {
	rows, err := c.db.Query(`SELECT msg FROM messages WHERE profile = ? ORDER BY rowid`, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Window describes the date range a fetch covered for an account.
type Window struct {
	From, Through time.Time
}

// Store saves a fetch result. Pending transactions for the fetched accounts
// that fall inside the fetched window but were not returned are removed,
// since pending transactions can disappear or change ID when they post.
func (c *Cache) Store(profile string, accts []model.Account, txns []model.Transaction, win Window) error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, a := range accts {
		var avail any
		if a.Available != nil {
			avail = a.Available.String()
		}
		_, err := tx.Exec(`INSERT INTO accounts(profile, id, name, currency, org_name, org_domain, org_id, balance, available, balance_date, raw, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(profile, id) DO UPDATE SET name=excluded.name, currency=excluded.currency, org_name=excluded.org_name,
			  org_domain=excluded.org_domain, org_id=excluded.org_id, balance=excluded.balance, available=excluded.available,
			  balance_date=excluded.balance_date, raw=excluded.raw, updated_at=excluded.updated_at`,
			profile, a.ID, a.Name, a.Currency, a.OrgName, a.OrgDomain, a.OrgID, a.Balance.String(), avail, unix(a.BalanceDate), a.Raw, now)
		if err != nil {
			return err
		}
		if win.Through.IsZero() {
			continue
		}
		// Drop stale pending rows inside the window; the fresh ones are re-inserted below.
		res, err := tx.Exec(`DELETE FROM transactions WHERE profile = ? AND account_id = ? AND pending = 1
			AND COALESCE(posted, transacted_at, 0) >= ? AND COALESCE(posted, transacted_at, 0) < ?`,
			profile, a.ID, win.From.Unix(), win.Through.Unix())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			logx.Trace("cleared cached pending transactions before refresh", "account", a.ID, "rows", n)
		}
		_, err = tx.Exec(`INSERT INTO sync_state(profile, account_id, fetched_from, fetched_through) VALUES (?,?,?,?)
			ON CONFLICT(profile, account_id) DO UPDATE SET
			  fetched_through = MAX(COALESCE(sync_state.fetched_through, 0), excluded.fetched_through),
			  fetched_from = CASE WHEN sync_state.fetched_from IS NULL OR excluded.fetched_from < sync_state.fetched_from
			                      THEN excluded.fetched_from ELSE sync_state.fetched_from END`,
			profile, a.ID, win.From.Unix(), win.Through.Unix())
		if err != nil {
			return err
		}
	}
	slog.Debug("caching", "accounts", len(accts), "transactions", len(txns))
	for _, t := range txns {
		_, err := tx.Exec(`INSERT INTO transactions(profile, account_id, id, posted, transacted_at, amount, description, payee, memo, pending, raw, fetched_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(profile, account_id, id) DO UPDATE SET posted=excluded.posted, transacted_at=excluded.transacted_at,
			  amount=excluded.amount, description=excluded.description, payee=excluded.payee, memo=excluded.memo,
			  pending=excluded.pending, raw=excluded.raw, fetched_at=excluded.fetched_at`,
			profile, t.AccountID, t.ID, unix(t.Posted), unix(t.TransactedAt), t.Amount.String(), t.Description, t.Payee, t.Memo, t.Pending, t.Raw, now)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Accounts lists cached accounts.
func (c *Cache) Accounts(profile string) ([]model.Account, error) {
	rows, err := c.db.Query(`SELECT id, name, currency, org_name, org_domain, org_id, balance, available, balance_date, raw
		FROM accounts WHERE profile = ? ORDER BY org_name, name`, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Account
	for rows.Next() {
		var a model.Account
		var name, cur, on, od, oid, bal, raw sql.NullString
		var avail sql.NullString
		var bd sql.NullInt64
		if err := rows.Scan(&a.ID, &name, &cur, &on, &od, &oid, &bal, &avail, &bd, &raw); err != nil {
			return nil, err
		}
		a.Name, a.Currency, a.OrgName, a.OrgDomain, a.OrgID, a.Raw = name.String, cur.String, on.String, od.String, oid.String, raw.String
		a.Balance, _ = decimal.NewFromString(bal.String)
		if avail.Valid && avail.String != "" {
			v, err := decimal.NewFromString(avail.String)
			if err == nil {
				a.Available = &v
			}
		}
		a.BalanceDate = fromUnix(bd)
		out = append(out, a)
	}
	return out, rows.Err()
}

// Query filters cached transactions.
type Query struct {
	AccountIDs []string
	Start, End time.Time // inclusive start, exclusive end; on posted (or transacted when not posted)
	Pending    bool      // include pending
}

// Transactions returns cached transactions ordered by date.
func (c *Cache) Transactions(profile string, q Query) ([]model.Transaction, error) {
	sqlq := `SELECT account_id, id, posted, transacted_at, amount, description, payee, memo, pending, raw
		FROM transactions WHERE profile = ?`
	args := []any{profile}
	if !q.Pending {
		sqlq += ` AND pending = 0`
	}
	if !q.Start.IsZero() {
		sqlq += ` AND COALESCE(posted, transacted_at) >= ?`
		args = append(args, q.Start.Unix())
	}
	if !q.End.IsZero() {
		sqlq += ` AND COALESCE(posted, transacted_at) < ?`
		args = append(args, q.End.Unix())
	}
	if len(q.AccountIDs) > 0 {
		sqlq += ` AND account_id IN (?` + repeat(",?", len(q.AccountIDs)-1) + `)`
		for _, id := range q.AccountIDs {
			args = append(args, id)
		}
	}
	sqlq += ` ORDER BY COALESCE(posted, transacted_at), account_id, id`
	rows, err := c.db.Query(sqlq, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Transaction
	for rows.Next() {
		var t model.Transaction
		var posted, trans sql.NullInt64
		var amt, desc, payee, memo, raw sql.NullString
		if err := rows.Scan(&t.AccountID, &t.ID, &posted, &trans, &amt, &desc, &payee, &memo, &t.Pending, &raw); err != nil {
			return nil, err
		}
		t.Posted, t.TransactedAt = fromUnix(posted), fromUnix(trans)
		t.Amount, _ = decimal.NewFromString(amt.String)
		t.Description, t.Payee, t.Memo, t.Raw = desc.String, payee.String, memo.String, raw.String
		out = append(out, t)
	}
	return out, rows.Err()
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

// State is per-account sync bookkeeping.
type State struct {
	AccountID       string
	FetchedFrom     time.Time
	FetchedThrough  time.Time
	LastSynced      time.Time
	LastBalanceDate time.Time
}

// States returns sync state keyed by account ID.
func (c *Cache) States(profile string) (map[string]State, error) {
	rows, err := c.db.Query(`SELECT account_id, fetched_from, fetched_through, last_synced, last_balance_date FROM sync_state WHERE profile = ?`, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]State{}
	for rows.Next() {
		var s State
		var a, b, cc, d sql.NullInt64
		if err := rows.Scan(&s.AccountID, &a, &b, &cc, &d); err != nil {
			return nil, err
		}
		s.FetchedFrom, s.FetchedThrough, s.LastSynced, s.LastBalanceDate = fromUnix(a), fromUnix(b), fromUnix(cc), fromUnix(d)
		out[s.AccountID] = s
	}
	return out, rows.Err()
}

// MarkSynced records a completed journal sync for an account.
func (c *Cache) MarkSynced(profile, accountID string, at time.Time, balanceDate time.Time) error {
	_, err := c.db.Exec(`INSERT INTO sync_state(profile, account_id, last_synced, last_balance_date) VALUES (?,?,?,?)
		ON CONFLICT(profile, account_id) DO UPDATE SET last_synced = excluded.last_synced,
		  last_balance_date = COALESCE(excluded.last_balance_date, sync_state.last_balance_date)`,
		profile, accountID, at.Unix(), unix(balanceDate))
	return err
}

// ErrEmpty means nothing has been fetched yet.
var ErrEmpty = errors.New("the cache is empty; run `simplefin-go fetch`")

// DeleteProfile removes all cached data for a profile.
func (c *Cache) DeleteProfile(profile string) error {
	for _, t := range []string{"accounts", "transactions", "requests", "sync_state", "messages"} {
		if _, err := c.db.Exec(`DELETE FROM `+t+` WHERE profile = ?`, profile); err != nil {
			return err
		}
	}
	return nil
}
