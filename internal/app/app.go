// Package app wires configuration, credentials, the cache and the API
// client together for the CLI commands.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/rmwarriner/simplefin-go/internal/backup"
	"github.com/rmwarriner/simplefin-go/internal/cache"
	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/credstore"
	"github.com/rmwarriner/simplefin-go/internal/journal"
	"github.com/rmwarriner/simplefin-go/internal/logx"
	"github.com/rmwarriner/simplefin-go/internal/model"
	"github.com/rmwarriner/simplefin-go/internal/pipeline"
	"github.com/rmwarriner/simplefin-go/internal/simplefin"
)

// App holds per-invocation state.
type App struct {
	Cfg         *config.Config
	ProfileName string
	Profile     *config.Profile
	Creds       *credstore.Store
	Cache       *cache.Cache
	Client      *simplefin.Client
	Out, Err    io.Writer
	Now         func() time.Time
}

// Open loads config and the cache for a profile.
func Open(profile string, create bool, out, errw io.Writer) (*App, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	p, name, err := cfg.Profile(profile, create)
	if err != nil {
		return nil, err
	}
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	c, err := cache.Open(filepath.Join(dir, "cache.db"))
	if err != nil {
		return nil, err
	}
	slog.Info("profile", "name", name, "config", cfg.Path())
	slog.Debug("cache", "path", filepath.Join(dir, "cache.db"))
	return &App{Cfg: cfg, ProfileName: name, Profile: p, Creds: credstore.New(dir), Cache: c,
		Client: simplefin.New(), Out: out, Err: errw, Now: time.Now}, nil
}

// Close releases resources.
func (a *App) Close() {
	if a.Cache != nil {
		_ = a.Cache.Close()
	}
}

// Save persists the config.
func (a *App) Save() error { return a.Cfg.Save() }

// AccessURL returns the profile's access URL.
func (a *App) AccessURL() (string, error) {
	u, _, err := a.Creds.Get(a.ProfileName)
	return u, err
}

// HasJournal reports whether PTA syncing is configured.
// Backups is the profile's backup store.
func (a *App) Backups() (*backup.Store, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	s := &backup.Store{Dir: filepath.Join(dir, "backups", a.ProfileName), Keep: a.Profile.BackupsToKeep(), Now: a.Now}
	if a.Profile.Journal != "" {
		s.Root = filepath.Dir(a.Profile.Journal)
	}
	return s, nil
}

func (a *App) HasJournal() bool { return a.Profile.Format != "" && a.Profile.Journal != "" }

// LoadJournal parses the profile's journal. It returns nil (no error) when
// no journal is configured, and an empty journal when the file does not
// exist yet.
func (a *App) LoadJournal() (*journal.Journal, error) {
	if !a.HasJournal() {
		return nil, nil
	}
	f, err := journal.ParseFormat(a.Profile.Format)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(a.Profile.Journal); os.IsNotExist(err) {
		slog.Info("journal does not exist yet; starting empty", "path", a.Profile.Journal)
		return journal.Empty(f, a.Profile.Journal), nil
	}
	return journal.Load(f, a.Profile.Journal)
}

// Mappings resolves account mappings using the journal (may be nil).
func (a *App) Mappings(j *journal.Journal) (map[string]*pipeline.Mapping, []model.Account, error) {
	accts, err := a.Cache.Accounts(a.ProfileName)
	if err != nil {
		return nil, nil, err
	}
	m, warns := pipeline.Mappings(j, a.Profile, accts)
	for _, w := range warns {
		fmt.Fprintln(a.Err, "warning:", w)
	}
	return m, accts, nil
}

// FetchOptions control Fetch.
type FetchOptions struct {
	Refresh bool      // download now, ignoring auto_refresh (a manual request)
	Force   bool      // exceed the daily request cap
	Start   time.Time // override the computed start date
	Journal *journal.Journal
}

// FetchResult summarizes a fetch.
type FetchResult struct {
	Requests     int
	Accounts     int
	Transactions int
	FromCache    bool
	Auto         bool   // the download was automatic (cache older than auto_refresh)
	Note         string // why cached data was used, when that may surprise
	CacheAge     time.Duration
	Start, End   time.Time
	Messages     []string
}

// ErrBudget means the daily request cap would be exceeded.
var ErrBudget = errors.New("daily SimpleFIN request cap reached; wait, raise `daily_request_cap`, or pass --force")

// Budget returns (used in the last 24h, cap).
func (a *App) Budget() (int, int, error) {
	n, err := a.Cache.RequestsSince(a.ProfileName, a.Now().Add(-24*time.Hour))
	return n, a.Profile.RequestCap(), err
}

// Fetch refreshes the cache from SimpleFIN when needed.
func (a *App) Fetch(ctx context.Context, opt FetchOptions) (*FetchResult, error) {
	now := a.Now()
	accts, err := a.Cache.Accounts(a.ProfileName)
	if err != nil {
		return nil, err
	}
	states, err := a.Cache.States(a.ProfileName)
	if err != nil {
		return nil, err
	}
	maps, _ := pipeline.Mappings(opt.Journal, a.Profile, accts)

	// Which accounts matter, and from when.
	// The window ends at tomorrow's midnight. Durations (not calendar days)
	// keep it within SimpleFIN's 90-day limit across DST changes.
	end := model.Day(now).AddDate(0, 0, 1)
	defaultStart := end.Add(-time.Duration(a.Profile.StartDays()) * 24 * time.Hour)
	need := map[string]time.Time{}
	var relevant []string
	if len(maps) > 0 {
		for id := range maps {
			relevant = append(relevant, id)
		}
	} else {
		for _, ac := range accts {
			relevant = append(relevant, ac.ID)
		}
	}
	sort.Strings(relevant)
	start := time.Time{}
	fresh := true
	for _, id := range relevant {
		st, seen := states[id]
		var s time.Time
		switch {
		case seen && !st.FetchedThrough.IsZero():
			s = st.FetchedThrough.AddDate(0, 0, -a.Profile.Overlap())
			// Initial history not yet covered (e.g. an account newly mapped with an older open date).
			if m := maps[id]; m != nil && !m.OpenDate.IsZero() && m.OpenDate.Before(st.FetchedFrom) {
				s = m.OpenDate
			}
		case maps[id] != nil && !maps[id].OpenDate.IsZero():
			s = maps[id].OpenDate
		default:
			s = defaultStart
		}
		need[id] = s
		logx.Trace("history needed", "account", id, "from", s.Format("2006-01-02"), "cached_from", st.FetchedFrom.Format("2006-01-02"), "cached_through", st.FetchedThrough.Format("2006-01-02"))
		if start.IsZero() || s.Before(start) {
			start = s
		}
		if !seen || st.FetchedFrom.IsZero() || st.FetchedFrom.After(s) {
			fresh = false
		}
	}
	if start.IsZero() {
		start = defaultStart
		fresh = false
	}
	if !opt.Start.IsZero() {
		start = model.Day(opt.Start)
		if start.Before(defaultStart) && start.After(defaultStart.Add(-48*time.Hour)) {
			start = defaultStart // avoid a near-empty extra request for "90d"
		}
		fresh = false
	}
	last, err := a.Cache.LastRequest(a.ProfileName)
	if err != nil {
		return nil, err
	}
	manual := opt.Refresh || !opt.Start.IsZero()
	kind := cache.KindManual
	if !manual {
		cached := &FetchResult{FromCache: true, Start: start}
		if !last.IsZero() {
			cached.CacheAge = now.Sub(last)
		}
		interval, on := a.Profile.AutoRefreshInterval()
		stale := last.IsZero() || now.Sub(last) >= interval
		if fresh && !stale {
			slog.Info("cache is fresh; not downloading", "age", cached.CacheAge.Round(time.Minute), "auto_refresh", interval)
			return cached, nil
		}
		if !on {
			slog.Info("cache is stale but auto_refresh is off; using it", "age", cached.CacheAge.Round(time.Minute))
			cached.Note = "automatic refresh is off (auto_refresh); run `simplefin-go fetch` to download new data"
			return cached, nil
		}
		kind = cache.KindAuto
		reason := "cache older than auto_refresh"
		switch {
		case last.IsZero():
			reason = "nothing downloaded yet"
		case !fresh:
			reason = "history for a mapped account is not cached yet"
		}
		slog.Info("downloading automatically", "reason", reason, "age", now.Sub(last).Round(time.Minute))
	} else {
		slog.Info("downloading (requested)")
	}

	access, err := a.AccessURL()
	if err != nil {
		return nil, err
	}
	res := &FetchResult{Start: start, End: end, Auto: kind == cache.KindAuto}
	rangeDays := a.Profile.RangeDays()
	chunkEnd := end
	var allMsgs []string
	for chunk := 0; chunkEnd.After(start); chunk++ {
		// SimpleFIN caps each request at 90 days (and silently truncates).
		chunkStart := chunkEnd.Add(-time.Duration(rangeDays) * 24 * time.Hour)
		if chunkStart.Before(start) {
			chunkStart = start
		}
		used, capN, err := a.Budget()
		if err != nil {
			return nil, err
		}
		if used >= capN && !opt.Force {
			if res.Requests == 0 {
				return nil, fmt.Errorf("%w (%d/%d used in the last 24h)", ErrBudget, used, capN)
			}
			fmt.Fprintf(a.Err, "warning: stopping early at %s: %v\n", chunkEnd.Format("2006-01-02"), ErrBudget)
			break
		}
		if err := a.Cache.RecordRequest(a.ProfileName, kind); err != nil {
			return nil, err
		}
		res.Requests++
		slog.Info("requesting window", "from", chunkStart.Format("2006-01-02"), "to", chunkEnd.Format("2006-01-02"), "request", res.Requests)
		resp, err := a.Client.Accounts(ctx, access, simplefin.Options{Start: chunkStart, End: chunkEnd, Pending: true})
		if err != nil {
			return res, err
		}
		allMsgs = append(allMsgs, resp.Errors...)
		if err := a.Cache.Store(a.ProfileName, resp.Accounts, resp.Transactions, cache.Window{From: chunkStart, Through: chunkEnd}); err != nil {
			return res, err
		}
		if chunk == 0 {
			res.Accounts = len(resp.Accounts)
		}
		res.Transactions += len(resp.Transactions)
		// Older history than the server keeps: stop instead of burning requests.
		if chunk > 0 && len(resp.Transactions) == 0 {
			slog.Debug("older window was empty; stopping", "before", chunkStart.Format("2006-01-02"))
			break
		}
		chunkEnd = chunkStart
	}
	res.Messages = dedupe(allMsgs)
	if err := a.Cache.SaveMessages(a.ProfileName, res.Messages); err != nil {
		return res, err
	}
	return res, nil
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
