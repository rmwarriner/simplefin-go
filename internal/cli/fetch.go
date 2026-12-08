package cli

import (
	"fmt"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/rmwarriner/simplefin-go/internal/app"
	"github.com/rmwarriner/simplefin-go/internal/config"
	"github.com/rmwarriner/simplefin-go/internal/simplefin"
)

func parseDateFlag(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{"2006-01-02", "2006/01/02", "01/02/2006"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	// Relative: 30d, 12w, 6m
	var n int
	var unit string
	if _, err := fmt.Sscanf(s, "%d%s", &n, &unit); err == nil {
		now := time.Now()
		switch unit {
		case "d":
			return now.AddDate(0, 0, -n), nil
		case "w":
			return now.AddDate(0, 0, -7*n), nil
		case "m":
			return now.AddDate(0, -n, 0), nil
		case "y":
			return now.AddDate(-n, 0, 0), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid date %q (use YYYY-MM-DD or a relative value like 30d, 8w, 3m)", s)
}

func printFetch(a *app.App, r *app.FetchResult) {
	if r.FromCache {
		age := "never downloaded"
		if r.CacheAge > 0 {
			age = "downloaded " + roundAge(r.CacheAge) + " ago"
		}
		if r.Note != "" {
			fmt.Fprintf(a.Err, "Using cached data (%s): %s.\n", age, r.Note)
		} else {
			fmt.Fprintf(a.Err, "Using cached data (%s; pass --refresh to download now).\n", age)
		}
		return
	}
	used, capN, _ := a.Budget()
	how := ""
	if r.Auto {
		if d, on := a.Profile.AutoRefreshInterval(); on {
			how = " automatically (cache was older than " + config.FormatDuration(d) + ")"
		}
	}
	fmt.Fprintf(a.Err, "Fetched %d accounts, %d transactions from %s in %d request(s)%s [%d/%d requests used in the last 24h].\n",
		r.Accounts, r.Transactions, r.Start.Format("2006-01-02"), r.Requests, how, used, capN)
	for _, m := range r.Messages {
		fmt.Fprintln(a.Err, "SimpleFIN:", m)
	}
}

// roundAge renders a duration as e.g. "3h12m" or "45m".
func roundAge(d time.Duration) string {
	if d < time.Minute {
		return "just now"
	}
	d = d.Round(time.Minute)
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h >= 48:
		return fmt.Sprintf("%dd", h/24)
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dm", m)
}

func newFetchCmd(g *globals) *cobra.Command {
	var refresh, force bool
	var since string
	cmd := &cobra.Command{
		Use:   "fetch",
		Short: "Download new data from SimpleFIN into the local cache",
		Long: `Download accounts and transactions into the local cache. Other commands
download automatically when the cache is older than auto_refresh (default
4h, so at most about 6 automatic downloads a day). Use this command to
download now.

SimpleFIN allows about 24 requests per day. Every request is counted, and
nothing exceeds daily_request_cap unless --force is given.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			start, err := parseDateFlag(since)
			if err != nil {
				return err
			}
			j, err := a.LoadJournal()
			if err != nil {
				return fmt.Errorf("reading journal: %w", err)
			}
			r, err := a.Fetch(cmd.Context(), app.FetchOptions{Refresh: refresh || !start.IsZero(), Force: force, Start: start, Journal: j})
			if err != nil {
				return err
			}
			printFetch(a, r)
			return nil
		},
	}
	cmd.Flags().BoolVar(&refresh, "refresh", true, "download even if the cache is fresh")
	cmd.Flags().BoolVar(&force, "force", false, "exceed the daily request cap")
	cmd.Flags().StringVar(&since, "since", "", "fetch history from this date (YYYY-MM-DD or 30d/8w/3m)")
	return cmd
}

func newBalancesCmd(g *globals) *cobra.Command {
	var refresh bool
	cmd := &cobra.Command{
		Use:   "balances",
		Short: "Show account balances",
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			j, err := a.LoadJournal()
			if err != nil {
				return fmt.Errorf("reading journal: %w", err)
			}
			r, err := a.Fetch(cmd.Context(), app.FetchOptions{Refresh: refresh, Journal: j})
			if err != nil {
				return err
			}
			if !r.FromCache || r.Note != "" {
				printFetch(a, r)
			}
			maps, accts, err := a.Mappings(j)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(a.Out, 0, 2, 2, ' ', tabwriter.AlignRight*0)
			fmt.Fprintln(tw, "ACCOUNT\tBALANCE\tAVAILABLE\tAS OF\tMAPPED TO")
			for _, ac := range accts {
				avail := ""
				if ac.Available != nil {
					avail = ac.Available.StringFixed(2)
				}
				mapped := "-"
				if m := maps[ac.ID]; m != nil {
					mapped = m.Account
				}
				asOf := ""
				if !ac.BalanceDate.IsZero() {
					asOf = ac.BalanceDate.Local().Format("2006-01-02 15:04")
				}
				fmt.Fprintf(tw, "%s\t%s %s\t%s\t%s\t%s\n", ac.DisplayName(), ac.Balance.StringFixed(2), ac.Commodity("USD"), avail, asOf, mapped)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&refresh, "refresh", false, "download even if the cache is fresh")
	return cmd
}

func newStatusCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show connection, cache and sync status",
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := g.open(cmd, false)
			if err != nil {
				return err
			}
			defer a.Close()
			out := a.Out
			fmt.Fprintf(out, "Profile:      %s\n", a.ProfileName)
			fmt.Fprintf(out, "Config:       %s\n", a.Cfg.Path())
			if u, src, err := a.Creds.Get(a.ProfileName); err == nil {
				fmt.Fprintf(out, "Connection:   %s (stored in %s)\n", simplefin.Redacted(u), src)
			} else {
				fmt.Fprintf(out, "Connection:   none — run `simplefin-go setup`\n")
			}
			if a.HasJournal() {
				fmt.Fprintf(out, "Journal:      %s (%s)\n", a.Profile.Journal, a.Profile.Format)
				fmt.Fprintf(out, "Append to:    %s\n", a.Profile.TargetFile())
			} else {
				fmt.Fprintf(out, "Journal:      not configured (exports only)\n")
			}
			used, capN, _ := a.Budget()
			last, _ := a.Cache.LastRequest(a.ProfileName)
			lastS := "never"
			if !last.IsZero() {
				lastS = last.Local().Format("2006-01-02 15:04") + " (" + roundAge(time.Since(last)) + " ago)"
			}
			fmt.Fprintf(out, "Last fetch:   %s\n", lastS)
			fmt.Fprintf(out, "Requests:     %d/%d in the last 24h\n", used, capN)
			if d, on := a.Profile.AutoRefreshInterval(); on {
				fmt.Fprintf(out, "Auto-refresh: when the cache is older than %s\n", config.FormatDuration(d))
			} else {
				fmt.Fprintf(out, "Auto-refresh: off (run `simplefin-go fetch` to download)\n")
			}
			msgs, _ := a.Cache.Messages(a.ProfileName)
			for _, m := range msgs {
				fmt.Fprintf(out, "SimpleFIN:    %s\n", m)
			}
			j, err := a.LoadJournal()
			if err != nil {
				fmt.Fprintf(out, "Journal error: %v\n", err)
			}
			maps, accts, err := a.Mappings(j)
			if err != nil {
				return err
			}
			states, _ := a.Cache.States(a.ProfileName)
			fmt.Fprintln(out)
			tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ACCOUNT\tMAPPED TO\tCACHED THROUGH\tLAST SYNC\tBALANCE AGE")
			sort.Slice(accts, func(i, j int) bool { return accts[i].DisplayName() < accts[j].DisplayName() })
			for _, ac := range accts {
				st := states[ac.ID]
				mapped := "-"
				if m := maps[ac.ID]; m != nil {
					mapped = m.Account
				}
				age := ""
				if !ac.BalanceDate.IsZero() {
					d := time.Since(ac.BalanceDate)
					switch {
					case d < time.Hour:
						age = "current"
					case d > 72*time.Hour:
						age = d.Round(time.Hour).String() + " (stale)"
					default:
						age = d.Round(time.Hour).String()
					}
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ac.DisplayName(), mapped, fmtDay(st.FetchedThrough), fmtDay(st.LastSynced), age)
			}
			return tw.Flush()
		},
	}
}

func fmtDay(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02")
}
