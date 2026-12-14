package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/client"
	"github.com/dineshanjana/devpeek/internal/model"
)

// filterFlags are shared by list-style commands.
type filterFlags struct {
	method, status, host, typ, tab, url, since string
	urlRegex, until                            string
	limit                                      int
	includeCanceled                            bool
	asJSON                                     bool
}

func (f *filterFlags) bind(cmd *cobra.Command, defLimit int) {
	fl := cmd.Flags()
	fl.StringVarP(&f.method, "method", "m", "", "HTTP method(s), comma separated (GET,POST)")
	fl.StringVarP(&f.status, "status", "s", "", "status: 404, 5xx, 400-499 or failed")
	fl.StringVar(&f.host, "host", "", "host contains (e.g. localhost:8080)")
	fl.StringVarP(&f.typ, "type", "t", "", "type(s): fetch, xhr, document, script, websocket... or action, rsc (Next.js)")
	fl.StringVar(&f.tab, "tab", "", "tab ID (prefix is enough)")
	fl.StringVarP(&f.url, "url", "u", "", "URL contains")
	fl.StringVar(&f.since, "since", "", "only requests newer than this (5m, 1h, RFC 3339)")
	fl.StringVar(&f.until, "until", "", "only requests older than this (2m, RFC 3339); with --since gives a time range")
	fl.StringVarP(&f.urlRegex, "regex", "r", "", `URL matches this regular expression, e.g. '/api/(users|orgs)/\d+'`)
	fl.IntVarP(&f.limit, "limit", "n", defLimit, "maximum number of rows (newest kept)")
	fl.BoolVar(&f.includeCanceled, "include-canceled", false, "include canceled requests in errors")
	fl.BoolVar(&f.asJSON, "json", false, "output JSON")
}

func (f *filterFlags) values() url.Values {
	q := url.Values{}
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	set("method", f.method)
	set("status", f.status)
	set("host", f.host)
	set("type", f.typ)
	set("tab", f.tab)
	set("url", f.url)
	set("since", f.since)
	set("until", f.until)
	set("url_regex", f.urlRegex)
	q.Set("limit", strconv.Itoa(f.limit))
	if f.includeCanceled {
		q.Set("include_canceled", "true")
	}
	return q
}

// ---- tabs ----

func tabsCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "tabs",
		Short: "List browser tabs Devpeek is attached to",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			var res api.ListResponse[model.Tab]
			if err := c.Get(context.Background(), "/v1/tabs", nil, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(res)
			}
			if len(res.Items) == 0 {
				fmt.Println("No tabs yet.")
				return nil
			}
			rows := [][]cell{}
			for _, t := range res.Items {
				state := cc(t.State, green)
				if t.State != "open" {
					state = cc(t.State, dim)
				}
				title := t.Title
				if title == "" {
					title = "-"
				}
				rows = append(rows, []cell{tc(shortID(t.ID)), state, cr(strconv.Itoa(t.Requests)), tc(truncMiddle(title, 32)), tc(t.URL)})
			}
			printTable(os.Stdout, []string{"TAB", "STATE", "REQS", "TITLE", "URL"}, rows)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

// ---- requests / errors / search ----

func requestsCmd(name string, onlyErrors bool) *cobra.Command {
	var f filterFlags
	short := "List captured requests"
	if onlyErrors {
		short = "List failed requests (4xx, 5xx, network and CORS errors)"
	}
	cmd := &cobra.Command{
		Use:   name,
		Short: short,
		Example: map[bool]string{
			false: "  devpeek requests --type fetch --host localhost:8080\n  devpeek requests -m POST -s 5xx --since 10m",
			true:  "  devpeek errors\n  devpeek errors --since 5m --json",
		}[onlyErrors],
		RunE: func(cmd *cobra.Command, args []string) error {
			q := f.values()
			path := "/v1/requests"
			if onlyErrors {
				path = "/v1/errors"
			}
			return listRequests(path, q, f.asJSON, onlyErrors)
		},
	}
	f.bind(cmd, 30)
	return cmd
}

func searchCmd() *cobra.Command {
	var f filterFlags
	cmd := &cobra.Command{
		Use:     "search <text>",
		Short:   "Search URLs and captured bodies",
		Example: "  devpeek search profile\n  devpeek search \"invalid date\"",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			q := f.values()
			q.Set("q", args[0])
			return listRequests("/v1/requests", q, f.asJSON, false)
		},
	}
	f.bind(cmd, 30)
	return cmd
}

func listRequests(path string, q url.Values, asJSON, errorsView bool) error {
	c, err := mustClient()
	if err != nil {
		return err
	}
	var res api.ListResponse[api.RequestSummary]
	if err := c.Get(context.Background(), path, q, &res); err != nil {
		return err
	}
	if asJSON {
		return printJSON(res)
	}
	if len(res.Items) == 0 {
		if errorsView {
			fmt.Println(green("✓") + " No failed requests.")
		} else {
			fmt.Println("No matching requests.")
		}
		return nil
	}
	rows := make([][]cell, 0, len(res.Items))
	for _, r := range res.Items {
		status := strconv.Itoa(r.Status)
		switch {
		case r.State == model.StateFailed:
			status = "ERR"
			if r.Error != "" && strings.Contains(r.Error, "CORS") {
				status = "CORS"
			} else if strings.Contains(r.Error, "ERR_ABORTED") || strings.Contains(r.Error, "tab closed") {
				status = "CANCEL"
			}
		case r.Status == 0:
			status = "…"
		}
		target := strings.TrimPrefix(strings.TrimPrefix(r.URL, "http://"), "https://")
		if r.Action != "" {
			target += "  → " + r.Action + "()"
		}
		if errorsView && r.Error != "" && r.Status == 0 {
			target += "  " + r.Error
		}
		typ := r.Type
		if r.Kind != "" {
			typ = r.Kind
		}
		rows = append(rows, []cell{
			cr("#" + strconv.FormatUint(r.ID, 10)),
			cc(r.Time.Local().Format("15:04:05"), dim),
			cc(r.Method, bold),
			cc(status, statusColor(r.Status, string(r.State))),
			cr(fmtDuration(r.DurationMs)),
			cc(typ, dim),
			tc(target),
		})
	}
	printTable(os.Stdout, []string{"ID", "TIME", "METHOD", "STATUS", "DUR", "TYPE", "URL"}, rows)
	if res.Truncated {
		fmt.Println(dim(fmt.Sprintf("showing newest %d of %d · use --limit to see more", res.Returned, res.TotalMatched)))
	}
	if res.Capture.DroppedOldest > 0 {
		fmt.Println(dim(fmt.Sprintf("%d older requests were dropped (memory limit)", res.Capture.DroppedOldest)))
	}
	return nil
}

// ---- inspect ----

func inspectCmd() *cobra.Command {
	var full, reveal, asJSON, noSource bool
	cmd := &cobra.Command{
		Use:     "inspect <id>",
		Short:   "Show full details of one request, including the code that sent it",
		Example: "  devpeek inspect 42\n  devpeek inspect 42 --body\n  devpeek inspect 42 --json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			id := strings.TrimPrefix(args[0], "#")
			q := url.Values{}
			if reveal {
				q.Set("reveal", "true")
				fmt.Fprintln(os.Stderr, yellow("! showing raw values: secrets are NOT redacted"))
			}
			if noSource {
				q.Set("source", "false")
			}
			var d api.DetailResponse
			if err := c.Get(context.Background(), "/v1/requests/"+id, q, &d); err != nil {
				return err
			}
			if asJSON {
				return printJSON(d)
			}
			printDetail(os.Stdout, &d, full)
			return nil
		},
	}
	cmd.Flags().BoolVar(&full, "body", false, "show full bodies (default: first 2,000 characters)")
	cmd.Flags().BoolVar(&reveal, "reveal", false, "show secrets unredacted (local terminal only)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	cmd.Flags().BoolVar(&noSource, "no-source", false, "skip source-map resolution")
	return cmd
}

func printDetail(w io.Writer, d *api.DetailResponse, full bool) {
	r := d.Item
	section := func(title string) { fmt.Fprintln(w); fmt.Fprintln(w, bold(title)) }
	fmt.Fprintf(w, "%s  %s %s\n", bold(fmt.Sprintf("#%d", r.ID)), bold(r.Method), r.URL)
	status := fmt.Sprintf("%d %s", r.Status, r.StatusText)
	if r.State == model.StateFailed {
		status = "failed: " + api.ErrorText(r)
	} else if r.Status == 0 {
		status = string(r.State)
	}
	kv := func(k, v string) { fmt.Fprintf(w, "  %-10s %s\n", k, v) }
	kv("status", statusColor(r.Status, string(r.State))(status))
	meta := []string{r.ResourceType, "tab " + shortID(r.TabID), fmtDuration(r.DurationMs)}
	switch r.Kind() {
	case model.KindServerAction:
		meta[0] = "Next.js server action"
	case model.KindRSC:
		meta[0] = "Next.js RSC navigation"
		if r.Framework.Prefetch {
			meta[0] = "Next.js RSC prefetch"
		}
	}
	if r.EncodedSize > 0 {
		meta = append(meta, fmtSize(r.EncodedSize))
	}
	if r.Protocol != "" {
		meta = append(meta, r.Protocol)
	}
	if r.FromCache {
		meta = append(meta, "from cache")
	}
	kv("type", strings.Join(meta, " · "))
	kv("started", r.StartedAt.Local().Format("15:04:05.000"))
	if r.RemoteAddress != "" {
		kv("remote", r.RemoteAddress)
	}
	if d.SentBy != "" {
		kv("sent by", cyan(d.SentBy))
	}
	if d.CalledFrom != "" {
		kv("called by", d.CalledFrom)
	}
	if d.Backend != nil && d.Backend.ServedBy != "" {
		kv("served by", cyan(d.Backend.ServedBy))
	}
	if fw := r.Framework; fw != nil && fw.Kind == model.KindServerAction {
		switch {
		case d.ServerAction != "":
			kv("action", cyan(d.ServerAction))
			for i, u := range fw.Action.UsedIn {
				label := ""
				if i == 0 {
					label = "used in"
				}
				kv(label, u)
			}
			if len(fw.Action.Pages) > 0 {
				kv("pages", strings.Join(fw.Action.Pages, ", "))
			}
		default:
			kv("action", "id "+fw.ActionID+dim("  (function unknown: no Next.js build manifest found under the folder devpeek started in)"))
		}
	}
	if d.SentBy == "" && r.Kind() == model.KindRSC {
		kv("sent by", dim("Next.js router (framework fetch, not app code)"))
	}
	if in := r.Initiator; in != nil && len(in.Stack) > 0 {
		fmt.Fprintln(w, "  call stack")
		hidden := 0
		shown := 0
		for _, f := range in.Stack {
			if f.Library {
				hidden++
				continue
			}
			if shown >= 8 {
				hidden++
				continue
			}
			file, line := f.Location()
			s := fmt.Sprintf("%s:%d", file, line)
			if f.Function != "" {
				s += "  " + dim(f.Function)
			}
			if f.Async != "" {
				s += "  " + dim("["+f.Async+"]")
			}
			fmt.Fprintln(w, "    "+s)
			shown++
		}
		if hidden > 0 {
			fmt.Fprintln(w, dim(fmt.Sprintf("    … %d library/framework frames hidden (--json shows all)", hidden)))
		}
	} else if in != nil && in.Type == "parser" && in.URL != "" {
		kv("initiator", fmt.Sprintf("HTML %s:%d", in.URL, in.Line))
	}
	if r.Failure != nil {
		section("Failure")
		fmt.Fprintln(w, "  "+red(r.Failure.ErrorText))
		if r.Failure.CORSError != "" {
			fmt.Fprintf(w, "  CORS: %s %s\n", r.Failure.CORSError, r.Failure.CORSParameter)
		}
		if r.Failure.BlockedReason != "" {
			fmt.Fprintln(w, "  blocked: "+r.Failure.BlockedReason)
		}
	}
	if len(r.Redirects) > 0 {
		section("Redirects")
		for _, h := range r.Redirects {
			fmt.Fprintf(w, "  %d %s %s → %s\n", h.Status, h.Method, h.URL, h.Location)
		}
	}
	if len(r.Query) > 0 {
		section("Query")
		keys := make([]string, 0, len(r.Query))
		for k := range r.Query {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			for _, v := range r.Query[k] {
				fmt.Fprintf(w, "  %s = %s\n", k, v)
			}
		}
	}
	if ws := d.WebSocket; ws != nil {
		section("WebSocket")
		fmt.Fprintf(w, "  ↑ %d sent (%s) · ↓ %d received (%s)", ws.Stats.Sent, fmtSize(ws.Stats.BytesSent), ws.Stats.Received, fmtSize(ws.Stats.BytesReceived))
		if ws.Stats.Errors > 0 {
			fmt.Fprintf(w, " · %s", red(fmt.Sprintf("%d errors", ws.Stats.Errors)))
		}
		fmt.Fprintln(w)
		for _, f := range ws.RecentFrames {
			fmt.Fprint(w, "  ")
			printFrame(f, false)
		}
		if n := ws.Stats.Sent + ws.Stats.Received + ws.Stats.Errors; n > len(ws.RecentFrames) {
			fmt.Fprintln(w, dim(fmt.Sprintf("  newest %d of %d messages · devpeek ws %d shows more", len(ws.RecentFrames), n, r.ID)))
		}
	}
	printHeaders(w, "Request headers", r.RequestHeaders)
	if len(d.RequestForm) > 0 && !full {
		section("Request form")
		for _, p := range d.RequestForm {
			if p.Filename != "" {
				fmt.Fprintf(w, "  %s = %s\n", p.Name, dim("(file "+p.Filename+")"))
				continue
			}
			fmt.Fprintf(w, "  %s = %s\n", p.Name, p.Value)
		}
	} else {
		printBody(w, "Request body", r.RequestBody, "", full)
	}
	printHeaders(w, "Response headers", r.ResponseHeaders)
	printBody(w, "Response body", r.ResponseBody, r.MIMEType, full)
	if t := r.Timing; t != nil {
		section("Timing")
		ph := func(name string, v float64) string {
			if v < 0 {
				return name + " -"
			}
			return fmt.Sprintf("%s %.1fms", name, v)
		}
		fmt.Fprintln(w, "  "+strings.Join([]string{ph("dns", t.DNSMs), ph("connect", t.ConnectMs), ph("ssl", t.SSLMs),
			ph("send", t.SendMs), ph("wait", t.WaitMs), ph("receive", t.ReceiveMs)}, " · "))
	}
	printBackend(w, d.Backend, full)
	if len(d.Redacted) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, dim("redacted: "+strings.Join(d.Redacted, ", ")+"  (use --reveal to see raw values locally)"))
	}
}

func printHeaders(w io.Writer, title string, h model.Headers) {
	if len(h) == 0 {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, bold(title))
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return strings.ToLower(keys[i]) < strings.ToLower(keys[j]) })
	for _, k := range keys {
		for _, v := range strings.Split(h[k], "\n") {
			fmt.Fprintf(w, "  %s %s\n", dim(k+":"), v)
		}
	}
}

func printBody(w io.Writer, title string, b model.Body, mime string, full bool) {
	if b.State == model.BodyNone {
		return
	}
	fmt.Fprintln(w)
	label := title
	if b.Size > 0 {
		label += dim(fmt.Sprintf(" (%s)", fmtSize(b.Size)))
	}
	fmt.Fprintln(w, bold(label))
	switch b.State {
	case model.BodyCaptured:
		if b.Base64 {
			fmt.Fprintln(w, dim(fmt.Sprintf("  binary %s, %s", mime, fmtSize(b.Size))))
			return
		}
		text := prettyBody(b.Text)
		if !full && len(text) > 2000 {
			text = text[:2000] + "\n" + dim("… (truncated; use --body for everything)")
		} else if b.Truncated {
			text += "\n" + dim("… (body larger than capture.max_body_kb; truncated)")
		}
		fmt.Fprintln(w, indent(text, "  "))
	case model.BodyEmpty:
		fmt.Fprintln(w, dim("  (empty)"))
	default:
		msg := string(b.State)
		if b.Reason != "" {
			msg += ": " + b.Reason
		}
		fmt.Fprintln(w, dim("  ("+msg+")"))
	}
}

// ---- endpoints ----

func endpointsCmd() *cobra.Command {
	var host, since string
	var allTypes, asJSON bool
	cmd := &cobra.Command{
		Use:     "endpoints",
		Short:   "List API endpoints discovered from fetch/XHR traffic",
		Example: "  devpeek endpoints\n  devpeek endpoints --host localhost:8080",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if host != "" {
				q.Set("host", host)
			}
			if since != "" {
				q.Set("since", since)
			}
			if allTypes {
				q.Set("all_types", "true")
			}
			var res api.EndpointsResponse
			if err := c.Get(context.Background(), "/v1/endpoints", q, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(res)
			}
			if len(res.Items) == 0 {
				fmt.Println("No API calls captured yet (fetch/XHR). Use --all-types to include pages and assets.")
				return nil
			}
			hosts := map[string]bool{}
			for _, e := range res.Items {
				hosts[e.Host] = true
			}
			rows := [][]cell{}
			for _, e := range res.Items {
				errs := strconv.Itoa(e.Errors)
				errColor := dim
				if e.Errors > 0 {
					errColor = red
				}
				ep := e.Pattern
				if len(hosts) > 1 {
					ep = e.Host + e.Pattern
				}
				note := ""
				if e.Errors == e.Calls && e.Errors > 0 {
					note = "  ← all failing"
				}
				rows = append(rows, []cell{
					cc(e.Method, bold), cr(strconv.Itoa(e.Calls)), cc(errs, errColor),
					cr(fmtDuration(e.AvgMs)), cr(fmtDuration(e.P95Ms)),
					cc(lastStatus(e.LastStatus), statusColor(e.LastStatus, map[bool]string{true: "failed"}[e.LastStatus == 0])), cc(ep+note, nil),
				})
			}
			printTable(os.Stdout, []string{"METHOD", "CALLS", "ERRORS", "AVG", "P95", "LAST", "ENDPOINT"}, rows)
			return nil
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "host contains")
	cmd.Flags().StringVar(&since, "since", "", "only requests newer than this (5m, 1h)")
	cmd.Flags().BoolVar(&allTypes, "all-types", false, "include documents, scripts and other resources")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

// ---- console ----

func consoleCmd() *cobra.Command {
	var since, tab string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "console",
		Short: "Show console errors, warnings and uncaught exceptions",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			q := url.Values{"limit": {strconv.Itoa(limit)}}
			if since != "" {
				q.Set("since", since)
			}
			if tab != "" {
				q.Set("tab", tab)
			}
			var res api.ListResponse[model.ConsoleEntry]
			if err := c.Get(context.Background(), "/v1/console", q, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(res)
			}
			if len(res.Items) == 0 {
				fmt.Println(green("✓") + " No console errors or warnings.")
				return nil
			}
			for _, e := range res.Items {
				lvl := red("error  ")
				if e.Level == "warning" {
					lvl = yellow("warning")
				}
				fmt.Printf("%s %s %s %s\n", dim(e.Time.Local().Format("15:04:05")), lvl, dim(fmt.Sprintf("%-9s", e.Source)), firstLine(e.Text))
				for i, f := range e.Stack {
					if i >= 3 {
						break
					}
					if f.Library {
						continue
					}
					file, line := f.Location()
					fmt.Println(dim(fmt.Sprintf("                          at %s:%d %s", file, line, f.Function)))
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "only entries newer than this (5m, 1h)")
	cmd.Flags().StringVar(&tab, "tab", "", "tab ID")
	cmd.Flags().IntVarP(&limit, "limit", "n", 30, "maximum number of entries")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func lastStatus(s int) string {
	if s == 0 {
		return "ERR"
	}
	return strconv.Itoa(s)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// ---- watch ----

func watchCmd() *cobra.Command {
	var f filterFlags
	var console, withBackend, queries bool
	var slow, wait time.Duration
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Stream requests live as they complete (--backend adds server and database time)",
		Long: `Stream requests live as they complete.

With --backend each request also shows the time spent in your server and in
its database queries, with the slowest query, repeated queries (N+1) and
backend errors underneath. Server and database time need a backend that
reports it: the Go middleware (devpeek.Handler, devpeek.OpenDB) or
OpenTelemetry. With only ` + "`devpeek run`" + `, backend errors from the logs are shown.`,
		Example: "  devpeek watch\n  devpeek watch --type fetch,xhr --console\n  devpeek watch --backend\n  devpeek watch --backend --slow 500ms\n  devpeek watch --backend --queries -u api/",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			if queries {
				withBackend = true
			}
			q := f.values()
			q.Del("limit")
			if console {
				q.Set("console", "true")
			}
			if withBackend {
				q.Set("backend", "true")
				if queries {
					q.Set("backend", "parts")
				}
				q.Set("wait", wait.String())
				if f.typ == "" {
					q.Set("type", "document,fetch,xhr") // scripts, images and styles never reach your backend
				}
			}
			ctx, cancel := ctxWithSignals()
			defer cancel()
			resp, err := c.Raw(ctx, "/v1/stream", q)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			var stats watchStats
			if !f.asJSON {
				if withBackend {
					fmt.Println(dim(backendWatchIntro(ctx, c)))
					fmt.Println(backendWatchHeader())
				} else {
					fmt.Println(dim("watching… (Ctrl+C to stop)"))
				}
			}
			slowMs := float64(slow) / float64(time.Millisecond)
			err = readSSE(ctx, resp.Body, func(event string, data []byte) {
				if f.asJSON {
					if slow > 0 && event == "request" {
						var r api.RequestSummary
						if json.Unmarshal(data, &r) == nil && r.DurationMs < slowMs {
							return
						}
					}
					fmt.Printf("{\"event\":%q,\"data\":%s}\n", event, data)
					return
				}
				switch event {
				case "request":
					var r api.RequestSummary
					if json.Unmarshal(data, &r) != nil {
						return
					}
					if slow > 0 && r.DurationMs < slowMs {
						return
					}
					if withBackend {
						stats.add(r)
						for _, l := range backendWatchLines(&r, queries, termWidth()) {
							fmt.Println(l)
						}
						return
					}
					status := strconv.Itoa(r.Status)
					if r.State == model.StateFailed {
						status = "ERR"
					}
					target := strings.TrimPrefix(strings.TrimPrefix(r.URL, "http://"), "https://")
					extra := ""
					if r.Error != "" && r.Status == 0 {
						extra = "  " + red(r.Error)
					}
					line := fmt.Sprintf("%s %6s  %-6s %s %7s  %s%s",
						dim(r.Time.Local().Format("15:04:05")), "#"+strconv.FormatUint(r.ID, 10),
						bold(r.Method), statusColor(r.Status, string(r.State))(pad(status, 4, false)),
						fmtDuration(r.DurationMs), truncMiddle(target, termWidth()-40), extra)
					fmt.Println(line)
				case "console":
					var e model.ConsoleEntry
					if json.Unmarshal(data, &e) != nil {
						return
					}
					fmt.Printf("%s %s %s\n", dim(e.Time.Local().Format("15:04:05")), yellow("console "+e.Level), firstLine(e.Text))
				case "lagged":
					fmt.Println(yellow("! some events were dropped (terminal too slow)"))
				}
			})
			if withBackend && !f.asJSON {
				for _, l := range stats.lines() {
					fmt.Println(l)
				}
			}
			if err != nil && ctx.Err() == nil {
				return errors.New("lost the connection to Devpeek (it was stopped or exited)")
			}
			return err
		},
	}
	f.bind(cmd, 0)
	fl := cmd.Flags()
	fl.BoolVar(&console, "console", false, "also show console errors")
	fl.BoolVarP(&withBackend, "backend", "b", false, "show server and database time, the slowest query and backend errors for each request")
	fl.BoolVar(&queries, "queries", false, "list every query and code section under each request (implies --backend)")
	fl.DurationVar(&slow, "slow", 0, "only show requests that took at least this long (e.g. 500ms)")
	fl.DurationVar(&wait, "wait", time.Second, "with --backend: how long to wait for a request's backend data before printing it")
	return cmd
}

// backendWatchIntro names the connected backends, or says how to connect one.
func backendWatchIntro(ctx context.Context, c *client.Client) string {
	var res struct {
		Items []backend.Service `json:"items"`
	}
	if err := c.Get(ctx, "/v1/backend/services", nil, &res); err != nil || len(res.Items) == 0 {
		return "Watching (Ctrl+C to stop) · no backend connected yet: SERVER and DB fill in once your backend uses\n" +
			"devpeek.Handler / devpeek.OpenDB or OpenTelemetry; `devpeek run` adds backend errors from its logs"
	}
	var names []string
	for _, s := range res.Items {
		names = append(names, s.Name+" ("+strings.Join(s.Sources, ", ")+")")
	}
	return "Watching · backend: " + strings.Join(names, ", ") + " · Ctrl+C to stop"
}

func readSSE(ctx context.Context, r io.Reader, fn func(event string, data []byte)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	event, data := "", []byte(nil)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if event != "" {
				fn(event, data)
			}
			event, data = "", nil
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = append(data, strings.TrimPrefix(line, "data: ")...)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return fmt.Errorf("connection to the daemon closed")
}

// ---- export ----

func exportCmd() *cobra.Command {
	var f filterFlags
	var format, out string
	var reveal bool
	cmd := &cobra.Command{
		Use:     "export",
		Short:   "Export captured requests as JSON, JSONL or HAR (redacted by default)",
		Example: "  devpeek export --format har --out session.har     open in Chrome DevTools, Charles, Fiddler…\n  devpeek export --format json --out session.json\n  devpeek export --format jsonl --since 10m",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			q := f.values()
			q.Del("limit")
			q.Set("format", format)
			if reveal {
				q.Set("reveal", "true")
				fmt.Fprintln(os.Stderr, yellow("! exporting raw values: secrets are NOT redacted. Do not share this file."))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			resp, err := c.Raw(ctx, "/v1/export", q)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			var w io.Writer = os.Stdout
			if out != "" {
				fh, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
				if err != nil {
					return err
				}
				defer fh.Close()
				w = fh
			}
			n, err := io.Copy(w, resp.Body)
			if err != nil {
				return err
			}
			if out != "" {
				fmt.Fprintf(os.Stderr, "%s wrote %s (%s)\n", green("✓"), out, fmtSize(n))
			}
			return nil
		},
	}
	f.bind(cmd, 0)
	cmd.Flags().StringVar(&format, "format", "json", "json, jsonl or har")
	cmd.Flags().StringVarP(&out, "out", "o", "", "write to a file instead of stdout")
	cmd.Flags().BoolVar(&reveal, "reveal", false, "export secrets unredacted (local use only)")
	return cmd
}
