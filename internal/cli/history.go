package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/client"
	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/history"
)

func historyCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "history",
		Short: "Traffic saved across restarts: list, search and name sessions",
		Long: `With history turned on, every daemon run is saved as a session in
~/.devpeek/history (redacted, API calls and failures only by default):

  # ~/.devpeek/config.yaml
  history:
    enabled: true
    max_days: 14     # delete older sessions
    max_mb: 500      # then the oldest until under this

Sessions work offline. The generators can use one too:
devpeek spec --session last, devpeek types --session "checkout bug".`,
		Example: `  devpeek history                          # sessions
  devpeek history search "invalid date"    # every session
  devpeek history search /api/orders --status 5xx --since 7d
  devpeek history show last
  devpeek history name "checkout bug"      # name the current session`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return listSessions(jsonOut)
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "output JSON")
	cmd.AddCommand(historySearchCmd(), historyShowCmd(), historyNameCmd(), historyRmCmd())
	return cmd
}

func listSessions(asJSON bool) error {
	dir := config.HistoryDir()
	all, err := history.List(dir)
	if err != nil {
		return err
	}
	if asJSON {
		if all == nil {
			all = []history.Session{}
		}
		return printJSON(map[string]any{"dir": dir, "sessions": all})
	}
	if len(all) == 0 {
		cfg, _ := config.Load()
		if !cfg.History.Enabled {
			fmt.Println(dim("History is off. Turn it on in " + config.Path() + ":"))
			fmt.Println("  history:\n    enabled: true")
			fmt.Println(dim("then restart Devpeek (devpeek stop; devpeek start)."))
			return nil
		}
		fmt.Println(dim("No sessions yet: " + dir))
		return nil
	}
	fmt.Println(dim(fmt.Sprintf("%-18s %-20s %8s %7s %7s  %s", "SESSION", "NAME", "REQUESTS", "ERRORS", "SIZE", "HOSTS")))
	for _, s := range all {
		name := s.Name
		if s.Active {
			name = strings.TrimSpace(name + " " + green("(recording)"))
		}
		errs := strconv.Itoa(s.Errors)
		if s.Errors > 0 {
			errs = red(errs)
		}
		fmt.Printf("%-18s %-20s %8d %7s %7s  %s\n", s.ID, clipStr(name, 30), s.Requests, errs, humanBytes(s.Size), dim(strings.Join(s.Hosts, ", ")))
	}
	return nil
}

func historySearchCmd() *cobra.Command {
	var session, method, status, since string
	var limit int
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "search [text]",
		Short: "Find requests in saved sessions by URL or body text",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o := history.SearchOptions{Session: session, Method: method, Status: status, Limit: limit}
			if len(args) == 1 {
				o.Text = args[0]
			}
			if o.Text == "" && method == "" && status == "" {
				return errors.New("give text to search for, or --method / --status")
			}
			if since != "" {
				d, err := parseAge(since)
				if err != nil {
					return err
				}
				o.Since = time.Now().Add(-d)
			}
			hits, err := history.Search(config.HistoryDir(), o)
			if err != nil {
				return err
			}
			if jsonOut {
				if hits == nil {
					hits = []history.Hit{}
				}
				return printJSON(map[string]any{"hits": hits, "redacted": true, "untrusted_content": true})
			}
			if len(hits) == 0 {
				fmt.Println(dim("No matches."))
				return nil
			}
			last := ""
			for _, h := range hits {
				if h.Session.ID != last {
					label := h.Session.ID
					if h.Session.Name != "" {
						label += " " + h.Session.Name
					}
					fmt.Println(bold(label))
					last = h.Session.ID
				}
				q := h.Request
				st := statusLabel(q.Status, string(q.State))
				if q.IsError() {
					st = red(st)
				}
				where := ""
				if h.Where != "" && h.Where != "url" {
					where = dim("  (in " + h.Where + ")")
				}
				fmt.Printf("  #%-5d %s  %-6s %-5s %s%s\n", q.ID, dim(q.StartedAt.Local().Format("01-02 15:04:05")), q.Method, st, clipStr(q.URL, 100), where)
			}
			fmt.Println(dim("\ndevpeek history show <session> --id <id> for the full request"))
			return nil
		},
	}
	cmd.Flags().StringVar(&session, "session", "", "only this session (ID, prefix or name)")
	cmd.Flags().StringVarP(&method, "method", "m", "", "only this method")
	cmd.Flags().StringVarP(&status, "status", "s", "", "500, 5xx, 4xx, failed, error")
	cmd.Flags().StringVar(&since, "since", "", "only sessions active in this period (2h, 7d)")
	cmd.Flags().IntVarP(&limit, "limit", "n", 50, "at most N matches")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "output JSON")
	return cmd
}

func historyShowCmd() *cobra.Command {
	var id uint64
	var errorsOnly, jsonOut bool
	var limit int
	cmd := &cobra.Command{
		Use:   "show [session]",
		Short: "List a session's requests, or one request with --id",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := ""
			if len(args) == 1 {
				key = args[0]
			}
			dir := config.HistoryDir()
			s, err := history.Resolve(dir, key)
			if err != nil {
				return err
			}
			reqs, err := history.Requests(dir, s.ID)
			if err != nil {
				return err
			}
			if id != 0 {
				for _, q := range reqs {
					if q.ID == id {
						if jsonOut {
							return printJSON(map[string]any{"session": s, "request": q, "redacted": true, "untrusted_content": true})
						}
						printDetail(os.Stdout, &api.DetailResponse{Item: q, Redacted: []string{}}, true)
						return nil
					}
				}
				return fmt.Errorf("request #%d isn't in session %s", id, s.ID)
			}
			var out = reqs[:0:0]
			for _, q := range reqs {
				if !errorsOnly || (q.IsError() && !q.IsCanceled()) {
					out = append(out, q)
				}
			}
			if limit > 0 && len(out) > limit {
				out = out[len(out)-limit:]
			}
			if jsonOut {
				return printJSON(map[string]any{"session": s, "requests": out, "redacted": true, "untrusted_content": true})
			}
			label := s.ID
			if s.Name != "" {
				label += " · " + s.Name
			}
			fmt.Println(bold(label) + dim(fmt.Sprintf("  %d requests, %d errors", s.Requests, s.Errors)))
			for _, q := range out {
				st := statusLabel(q.Status, string(q.State))
				if q.IsError() {
					st = red(st)
				}
				fmt.Printf("  #%-5d %s  %-6s %-5s %s\n", q.ID, dim(q.StartedAt.Local().Format("15:04:05")), q.Method, st, clipStr(q.URL, 110))
			}
			return nil
		},
	}
	cmd.Flags().Uint64Var(&id, "id", 0, "show one request in full")
	cmd.Flags().BoolVar(&errorsOnly, "errors", false, "only failed requests")
	cmd.Flags().IntVarP(&limit, "limit", "n", 200, "newest N")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "output JSON")
	return cmd
}

func historyNameCmd() *cobra.Command {
	var session string
	cmd := &cobra.Command{
		Use:   "name <name>",
		Short: "Name a session (default: the one being recorded); \"\" removes the name",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := config.HistoryDir()
			key := session
			if key == "" {
				if c, err := client.New(); err == nil {
					var st api.StatusResponse
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					if c.Get(ctx, "/v1/status", nil, &st) == nil && st.History != "" {
						key = st.History
					}
				}
			}
			s, err := history.Resolve(dir, key)
			if err != nil {
				return err
			}
			if err := history.Rename(dir, s.ID, args[0]); err != nil {
				return err
			}
			if args[0] == "" {
				fmt.Printf("%s removed the name of %s\n", green("✓"), s.ID)
			} else {
				fmt.Printf("%s %s is now %q\n", green("✓"), s.ID, args[0])
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&session, "session", "", "session ID or name (default: the one being recorded, else the newest)")
	return cmd
}

func historyRmCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "rm <session...>",
		Short: "Delete saved sessions",
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := config.HistoryDir()
			var targets []history.Session
			if all {
				list, err := history.List(dir)
				if err != nil {
					return err
				}
				for _, s := range list {
					if !s.Active {
						targets = append(targets, s)
					}
				}
			} else {
				if len(args) == 0 {
					return errors.New("name the sessions to delete, or --all")
				}
				for _, a := range args {
					s, err := history.Resolve(dir, a)
					if err != nil {
						return err
					}
					targets = append(targets, s)
				}
			}
			for _, s := range targets {
				if err := history.Remove(dir, s); err != nil {
					return err
				}
				fmt.Printf("%s deleted %s\n", green("✓"), s.ID)
			}
			if len(targets) == 0 {
				fmt.Println(dim("Nothing to delete."))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "every session except the one being recorded")
	return cmd
}

// parseAge accepts Go durations plus days: 90m, 2h, 7d.
func parseAge(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid age %q (use 2h or 7d)", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid age %q (use 2h or 7d)", s)
	}
	return d, nil
}

func statusLabel(code int, state string) string {
	if code > 0 {
		return strconv.Itoa(code)
	}
	if state == "failed" {
		return "ERR"
	}
	return "…"
}

func clipStr(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
