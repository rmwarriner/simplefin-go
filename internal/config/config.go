// Package config manages the CLI-owned TOML configuration. Users are not
// expected to edit it: every setting is reachable through `setup`,
// `config set`, `account` and `rule` commands.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Formats supported for PTA syncing.
var PTAFormats = []string{"beancount", "hledger", "ledger"}

// Config is the whole file.
type Config struct {
	CurrentProfile string              `toml:"current_profile"`
	Profiles       map[string]*Profile `toml:"profiles"`

	path string
}

// Profile is one SimpleFIN connection plus its PTA settings.
type Profile struct {
	Format           string `toml:"format,omitempty"`             // beancount | hledger | ledger | "" (no PTA)
	Journal          string `toml:"journal,omitempty"`            // main journal file (includes are followed)
	Target           string `toml:"target,omitempty"`             // file new transactions are appended to (default: journal)
	ClearingAccount  string `toml:"clearing_account,omitempty"`   // transfers between own accounts
	DefaultContra    string `toml:"default_contra,omitempty"`     // fallback contra account
	DefaultCommodity string `toml:"default_commodity,omitempty"`  // when SimpleFIN currency is not an ISO code
	FuzzyDays        int    `toml:"fuzzy_days,omitempty"`         // date window for fuzzy duplicate matching
	PendingMatchDays int    `toml:"pending_match_days,omitempty"` // how long after its date a pending hand entry can match
	TransferDays     int    `toml:"transfer_days,omitempty"`      // date window for pairing transfers
	OverlapDays      int    `toml:"overlap_days,omitempty"`       // re-fetch overlap after the last sync
	DefaultStartDays int    `toml:"default_start_days,omitempty"` // history to pull when no open date is known
	MaxRangeDays     int    `toml:"max_range_days,omitempty"`     // max days per API request
	AutoRefresh      string `toml:"auto_refresh,omitempty"`       // refresh automatically when the cache is older than this ("4h", "off")
	HistoryGuess     *bool  `toml:"history_guess,omitempty"`      // categorize from journal history
	DailyRequestCap  int    `toml:"daily_request_cap,omitempty"`
	Backups          *int   `toml:"backups,omitempty"` // journal backups to keep (0 = none)

	QFX QFXSettings `toml:"qfx,omitempty"`

	Rules    []Rule                      `toml:"rules,omitempty"`
	Accounts map[string]*AccountSettings `toml:"accounts,omitempty"` // keyed by SimpleFIN account ID
}

// QFXSettings identify the institution to Quicken.
type QFXSettings struct {
	IntuBID string `toml:"intu_bid,omitempty"`
	Org     string `toml:"org,omitempty"`
	FID     string `toml:"fid,omitempty"`
}

// AccountSettings are per-account settings for non-PTA exports, and the
// account mapping used when no journal is configured.
type AccountSettings struct {
	Alias      string `toml:"alias,omitempty"`    // PTA account name when no journal is configured
	Type       string `toml:"type,omitempty"`     // checking | savings | creditcard | moneymarket | creditline | cash | asset | liability
	BankID     string `toml:"bank_id,omitempty"`  // OFX routing number
	AcctID     string `toml:"acct_id,omitempty"`  // OFX ACCTID override
	IntuBID    string `toml:"intu_bid,omitempty"` // QFX override
	Pending    *bool  `toml:"pending,omitempty"`  // used when no journal metadata exists
	DateField  string `toml:"date_field,omitempty"`
	Contra     string `toml:"contra,omitempty"`
	Balance    *bool  `toml:"balance,omitempty"`
	PayeeField string `toml:"payee_field,omitempty"`
	PayeeClean string `toml:"payee_clean,omitempty"`
}

// Rule maps a regex to a contra account.
type Rule struct {
	Pattern string `toml:"pattern"`
	Field   string `toml:"field,omitempty"` // any | payee | description | memo
	Account string `toml:"account"`         // contra account to book to
	Only    string `toml:"only,omitempty"`  // restrict to a SimpleFIN account ID or PTA account
	Sign    string `toml:"sign,omitempty"`  // "" | in | out
	Payee   string `toml:"payee,omitempty"` // optional payee rewrite
}

// Validate checks a rule.
func (r Rule) Validate() error {
	if r.Pattern == "" || r.Account == "" {
		return errors.New("rule needs a pattern and an account")
	}
	if _, err := regexp.Compile("(?i)" + r.Pattern); err != nil {
		return fmt.Errorf("invalid pattern: %w", err)
	}
	switch r.Field {
	case "", "any", "payee", "description", "memo":
	default:
		return fmt.Errorf("field must be any, payee, description or memo")
	}
	switch r.Sign {
	case "", "in", "out":
	default:
		return fmt.Errorf("sign must be in or out")
	}
	return nil
}

// Dir is the configuration directory.
func Dir() (string, error) {
	if d := os.Getenv("SIMPLEFIN_GO_HOME"); d != "" {
		return d, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "simplefin-go"), nil
}

// Load reads the config file, returning an empty config if it is missing.
func Load() (*Config, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	return LoadFile(filepath.Join(dir, "config.toml"))
}

// LoadFile reads a specific config file.
func LoadFile(path string) (*Config, error) {
	c := &Config{path: path, Profiles: map[string]*Profile{}}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return c, nil
		}
		return nil, err
	}
	if _, err := toml.Decode(string(b), c); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if c.Profiles == nil {
		c.Profiles = map[string]*Profile{}
	}
	c.path = path
	return c, nil
}

// Path is the config file location.
func (c *Config) Path() string { return c.path }

// Save writes the config atomically with 0600 permissions.
func (c *Config) Save() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	var sb strings.Builder
	sb.WriteString("# Managed by simplefin-go. Use `simplefin-go config`, `account` and `rule` commands instead of editing.\n\n")
	if err := toml.NewEncoder(&sb).Encode(c); err != nil {
		return err
	}
	slog.Debug("saving config", "path", c.path)
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(sb.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// Profile returns the named profile (or the current one when name is ""),
// creating it if create is true.
func (c *Config) Profile(name string, create bool) (*Profile, string, error) {
	if name == "" {
		name = c.CurrentProfile
	}
	if name == "" {
		name = "default"
	}
	p, ok := c.Profiles[name]
	if !ok {
		if !create {
			return nil, name, fmt.Errorf("profile %q does not exist; run `simplefin-go setup --profile %s`", name, name)
		}
		p = &Profile{}
		c.Profiles[name] = p
		if c.CurrentProfile == "" {
			c.CurrentProfile = name
		}
	}
	return p, name, nil
}

// Account returns (creating) the settings for a SimpleFIN account.
func (p *Profile) Account(id string) *AccountSettings {
	if p.Accounts == nil {
		p.Accounts = map[string]*AccountSettings{}
	}
	a, ok := p.Accounts[id]
	if !ok {
		a = &AccountSettings{}
		p.Accounts[id] = a
	}
	return a
}

// Effective getters with defaults.

func (p *Profile) TargetFile() string {
	if p.Target != "" {
		return p.Target
	}
	return p.Journal
}
func (p *Profile) Clearing() string {
	return or(p.ClearingAccount, "Assets:Clearing:Transfers")
}
func (p *Profile) Contra() string    { return or(p.DefaultContra, "Expenses:Uncategorized") }
func (p *Profile) Commodity() string { return or(p.DefaultCommodity, "USD") }
func (p *Profile) Fuzzy() int        { return orInt(p.FuzzyDays, 4) }

// PendingMatch is how many days after its date a pending (! or unflagged)
// hand-entered entry can still match a download: checks clear late.
func (p *Profile) PendingMatch() int   { return orInt(p.PendingMatchDays, 30) }
func (p *Profile) TransferWindow() int { return orInt(p.TransferDays, 4) }
func (p *Profile) Overlap() int        { return orInt(p.OverlapDays, 7) }
func (p *Profile) StartDays() int      { return orInt(p.DefaultStartDays, 90) }

// DefaultBackups is how many journal backups are kept by default.
const DefaultBackups = 10

// BackupsToKeep is how many backup runs to keep; 0 means no backups.
func (p *Profile) BackupsToKeep() int {
	if p.Backups == nil {
		return DefaultBackups
	}
	return *p.Backups
}

// RangeDays is the request window: SimpleFIN caps requests at 90 days and
// recommends at most 45.
func (p *Profile) RangeDays() int   { return orInt(p.MaxRangeDays, 45) }
func (p *Profile) RequestCap() int  { return orInt(p.DailyRequestCap, 24) }
func (p *Profile) UseHistory() bool { return p.HistoryGuess == nil || *p.HistoryGuess }

func or(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
func orInt(v, d int) int {
	if v <= 0 {
		return d
	}
	return v
}

// DefaultAutoRefresh is how old the cache may get before commands refresh it.
const DefaultAutoRefresh = 4 * time.Hour

// ParseAutoRefresh parses an auto_refresh value. ok is false for "off".
func ParseAutoRefresh(v string) (d time.Duration, ok bool, err error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return DefaultAutoRefresh, true, nil
	case "off", "never", "false", "0", "no":
		return 0, false, nil
	}
	d, err = time.ParseDuration(strings.TrimSpace(v))
	if err != nil {
		// Bare numbers mean hours.
		if h, err2 := strconv.ParseFloat(strings.TrimSpace(v), 64); err2 == nil {
			d, err = time.Duration(h*float64(time.Hour)), nil
		}
	}
	if err != nil || d <= 0 {
		return 0, false, fmt.Errorf("auto_refresh must be a duration like 4h, 90m or 1h30m, or off")
	}
	return d, true, nil
}

// AutoRefreshInterval is the effective auto-refresh age; ok is false when
// automatic refresh is off.
func (p *Profile) AutoRefreshInterval() (time.Duration, bool) {
	d, ok, err := ParseAutoRefresh(p.AutoRefresh)
	if err != nil {
		return DefaultAutoRefresh, true
	}
	return d, ok
}

// Settable profile keys for `config set`.
type keyInfo struct {
	help string
	get  func(p *Profile) string
	set  func(p *Profile, v string) error
}

func intKey(help string, ptr func(p *Profile) *int, eff func(p *Profile) int) keyInfo {
	return keyInfo{help,
		func(p *Profile) string { return strconv.Itoa(eff(p)) },
		func(p *Profile, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return fmt.Errorf("expected a non-negative integer")
			}
			*ptr(p) = n
			return nil
		}}
}

func strKey(help string, ptr func(p *Profile) *string, eff func(p *Profile) string, check func(string) error) keyInfo {
	return keyInfo{help,
		func(p *Profile) string { return eff(p) },
		func(p *Profile, v string) error {
			if check != nil {
				if err := check(v); err != nil {
					return err
				}
			}
			*ptr(p) = v
			return nil
		}}
}

func checkFormat(v string) error {
	if v == "" {
		return nil
	}
	for _, f := range PTAFormats {
		if v == f {
			return nil
		}
	}
	return fmt.Errorf("format must be one of %s", strings.Join(PTAFormats, ", "))
}

func absPath(v string) error { return nil }

var keys = map[string]keyInfo{
	"format":             strKey("PTA format: beancount, hledger or ledger", func(p *Profile) *string { return &p.Format }, func(p *Profile) string { return p.Format }, checkFormat),
	"journal":            strKey("main journal file (includes are followed)", func(p *Profile) *string { return &p.Journal }, func(p *Profile) string { return p.Journal }, absPath),
	"target":             strKey("file new transactions are appended to (default: journal)", func(p *Profile) *string { return &p.Target }, (*Profile).TargetFile, absPath),
	"clearing_account":   strKey("account used for transfers between your own accounts", func(p *Profile) *string { return &p.ClearingAccount }, (*Profile).Clearing, nil),
	"default_contra":     strKey("fallback contra account when nothing matches", func(p *Profile) *string { return &p.DefaultContra }, (*Profile).Contra, nil),
	"default_commodity":  strKey("commodity used when SimpleFIN's currency is not an ISO code", func(p *Profile) *string { return &p.DefaultCommodity }, (*Profile).Commodity, nil),
	"fuzzy_days":         intKey("date window (days) for fuzzy duplicate matching", func(p *Profile) *int { return &p.FuzzyDays }, (*Profile).Fuzzy),
	"pending_match_days": intKey("days after its date a pending hand entry (e.g. a check) can match a download", func(p *Profile) *int { return &p.PendingMatchDays }, (*Profile).PendingMatch),
	"transfer_days":      intKey("date window (days) for pairing transfers", func(p *Profile) *int { return &p.TransferDays }, (*Profile).TransferWindow),
	"overlap_days":       intKey("days re-fetched before the last sync", func(p *Profile) *int { return &p.OverlapDays }, (*Profile).Overlap),
	"default_start_days": intKey("history (days) to fetch when no open date is known", func(p *Profile) *int { return &p.DefaultStartDays }, (*Profile).StartDays),
	"max_range_days":     intKey("maximum days per API request", func(p *Profile) *int { return &p.MaxRangeDays }, (*Profile).RangeDays),
	"auto_refresh": {"refresh automatically when the cache is older than this (e.g. 4h, 90m, off)",
		func(p *Profile) string {
			d, ok := p.AutoRefreshInterval()
			if !ok {
				return "off"
			}
			return FormatDuration(d)
		},
		func(p *Profile, v string) error {
			if _, _, err := ParseAutoRefresh(v); err != nil {
				return err
			}
			p.AutoRefresh = strings.TrimSpace(v)
			return nil
		}},
	"backups": {"journal backups to keep, one per write, in the backups folder (0 = none)",
		func(p *Profile) string { return strconv.Itoa(p.BackupsToKeep()) },
		func(p *Profile, v string) error {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || n < 0 {
				return fmt.Errorf("backups must be a non-negative number")
			}
			p.Backups = &n
			return nil
		}},
	"daily_request_cap": intKey("refuse to exceed this many API requests per 24h", func(p *Profile) *int { return &p.DailyRequestCap }, (*Profile).RequestCap),
	"history_guess": {"guess contra accounts from journal history (true/false)",
		func(p *Profile) string { return strconv.FormatBool(p.UseHistory()) },
		func(p *Profile, v string) error {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return err
			}
			p.HistoryGuess = &b
			return nil
		}},
	"qfx.intu_bid": strKey("Quicken INTU.BID for QFX export", func(p *Profile) *string { return &p.QFX.IntuBID }, func(p *Profile) string { return p.QFX.IntuBID }, nil),
	"qfx.org":      strKey("OFX/QFX <ORG> value", func(p *Profile) *string { return &p.QFX.Org }, func(p *Profile) string { return p.QFX.Org }, nil),
	"qfx.fid":      strKey("OFX/QFX <FID> value", func(p *Profile) *string { return &p.QFX.FID }, func(p *Profile) string { return p.QFX.FID }, nil),
}

// FormatDuration renders 4h0m0s as 4h and 1h30m0s as 1h30m.
func FormatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// Keys lists settable profile keys with help text.
func Keys() [][2]string {
	var out [][2]string
	for k, v := range keys {
		out = append(out, [2]string{k, v.help})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// Get reads a profile key (with defaults applied).
func (p *Profile) Get(key string) (string, error) {
	k, ok := keys[key]
	if !ok {
		return "", fmt.Errorf("unknown key %q (see `simplefin-go config list`)", key)
	}
	return k.get(p), nil
}

// Set writes a profile key.
func (p *Profile) Set(key, value string) error {
	k, ok := keys[key]
	if !ok {
		return fmt.Errorf("unknown key %q (see `simplefin-go config list`)", key)
	}
	if key == "journal" || key == "target" {
		if value != "" {
			abs, err := filepath.Abs(ExpandHome(value))
			if err != nil {
				return err
			}
			value = abs
		}
	}
	return k.set(p, value)
}

// ExpandHome expands a leading ~/.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// AccountKeys are settable per-account keys for `account set` when no
// journal is configured, plus export-only settings.
var AccountKeys = []string{"alias", "type", "bank_id", "acct_id", "intu_bid", "pending", "date_field", "contra", "balance", "payee_field", "payee_clean"}

// SetAccountKey sets a per-account key in the config.
func (a *AccountSettings) Set(key, v string) error {
	boolp := func() (*bool, error) {
		if v == "" {
			return nil, nil
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, err
		}
		return &b, nil
	}
	var err error
	switch key {
	case "alias":
		a.Alias = v
	case "type":
		switch v {
		case "", "checking", "savings", "creditcard", "moneymarket", "creditline", "cash", "asset", "liability", "investment":
			a.Type = v
		default:
			return fmt.Errorf("type must be checking, savings, creditcard, moneymarket, creditline, cash, asset, liability or investment")
		}
	case "bank_id":
		a.BankID = v
	case "acct_id":
		a.AcctID = v
	case "intu_bid":
		a.IntuBID = v
	case "pending":
		a.Pending, err = boolp()
	case "balance":
		a.Balance, err = boolp()
	case "date_field":
		if v != "" && v != "posted" && v != "transacted" {
			return fmt.Errorf("date_field must be posted or transacted")
		}
		a.DateField = v
	case "contra":
		a.Contra = v
	case "payee_field":
		if v != "" && v != "payee" && v != "description" && v != "memo" {
			return fmt.Errorf("payee_field must be payee, description or memo")
		}
		a.PayeeField = v
	case "payee_clean":
		if _, e := regexp.Compile(v); e != nil {
			return e
		}
		a.PayeeClean = v
	default:
		return fmt.Errorf("unknown account key %q (valid: %s)", key, strings.Join(AccountKeys, ", "))
	}
	return err
}
