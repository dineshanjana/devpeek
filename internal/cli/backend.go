package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
)

// ---- inspect: backend section ----

func printBackend(w io.Writer, b *api.BackendDetail, full bool) {
	if b == nil {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, bold("Backend"))
	if len(b.Spans) == 0 && len(b.Logs) == 0 {
		for _, n := range b.Notes {
			fmt.Fprintln(w, dim("  "+n))
		}
		return
	}
	kv := func(k, v string) { fmt.Fprintf(w, "  %-10s %s\n", k, v) }
	for _, sp := range b.Spans {
		head := spanHeadline(sp.Span)
		switch sp.Match {
		case backend.MatchDuring:
			kv("during", head+dim("  (ran while this request was in flight)"))
		default:
			kv(sp.Service, head+dim("  ["+matchLabel(sp.Match)+"]"))
			if sp.Handler != "" {
				kv("served by", cyan(sp.Handler))
			}
		}
		if sp.Error != "" {
			kv("error", red(firstLine(sp.Error)))
		}
		if sp.ErrorBody != "" && sp.Match != backend.MatchDuring {
			kv("response", truncMiddle(strings.TrimSpace(sp.ErrorBody), 160))
		}
		if sp.Stack != "" {
			kv("stack", dim(firstUserFrame(sp.Stack)))
		}
		printChildren(w, sp.Children, full)
	}
	if len(b.Logs) > 0 {
		fmt.Fprintln(w, "  logs")
		for _, l := range b.Logs {
			printLogLine(w, l.Log, "    ", l.Match == backend.MatchTime)
		}
	}
	for _, n := range b.Notes {
		fmt.Fprintln(w, dim("  "+n))
	}
}

func matchLabel(m string) string {
	switch m {
	case backend.MatchExact:
		return "exact match"
	case backend.MatchRoute:
		return "matched by method, path and time"
	}
	return m
}

func spanHeadline(sp backend.Span) string {
	target := sp.Name
	if sp.Kind == backend.KindServer {
		target = strings.TrimSpace(sp.Method + " " + sp.Host + sp.Path)
		if sp.Route != "" && !strings.HasSuffix(sp.Route, sp.Path) {
			target += dim("  route " + sp.Route)
		}
	}
	status := ""
	if sp.Status > 0 {
		status = " → " + statusColor(sp.Status, "")(strconv.Itoa(sp.Status))
	}
	return fmt.Sprintf("%s%s  %s", target, status, fmtDuration(sp.DurationMs))
}

func printChildren(w io.Writer, ch []backend.Span, full bool) {
	if len(ch) == 0 {
		return
	}
	// Group identical queries so N+1 patterns are obvious.
	type agg struct {
		label string
		kind  string
		n     int
		total float64
		errs  int
	}
	var order []string
	groups := map[string]*agg{}
	for _, c := range ch {
		label := c.Name
		if c.Query != "" {
			label = c.Query
		}
		label = strings.Join(strings.Fields(label), " ")
		k := c.Kind + "\x00" + label
		g := groups[k]
		if g == nil {
			g = &agg{label: label, kind: c.Kind}
			groups[k] = g
			order = append(order, k)
		}
		g.n++
		g.total += c.DurationMs
		if c.Error != "" {
			g.errs++
		}
	}
	for _, k := range order {
		g := groups[k]
		count := ""
		if g.n > 1 {
			count = yellow(fmt.Sprintf("×%d ", g.n))
		}
		errs := ""
		if g.errs > 0 {
			errs = red(fmt.Sprintf("  %d failed", g.errs))
		}
		label := g.label
		if !full {
			label = truncMiddle(label, max(30, termWidth()-40))
		}
		fmt.Fprintf(w, "  %-10s %s%s  %s%s\n", g.kind, count, fmtDuration(g.total), label, errs)
	}
}

func firstUserFrame(stack string) string {
	lines := strings.Split(stack, "\n")
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.Contains(t, ".go:") && !strings.Contains(t, "/src/runtime/") && !strings.Contains(t, "/src/net/http/") &&
			!strings.Contains(t, "devpeek/middleware") && !strings.Contains(t, "runtime/debug") {
			return goFrame(lines, i)
		}
	}
	return firstLine(stack)
}

// goFrame turns a Go stack frame ("pkg.fn(0x1, 0x2)" then "\t/abs/file.go:12 +0x4a")
// into "pkg.fn at file.go:12", with the path relative to the current folder.
func goFrame(lines []string, i int) string {
	loc := strings.TrimSpace(lines[i])
	if k := strings.LastIndex(loc, " +0x"); k > 0 {
		loc = loc[:k]
	}
	loc = relPath(loc)
	if i == 0 {
		return loc
	}
	fn := strings.TrimSpace(lines[i-1])
	if k := strings.LastIndex(fn, "("); k > 0 {
		fn = fn[:k]
	}
	return fn + " at " + loc
}

func relPath(loc string) string {
	wd, err := os.Getwd()
	if err != nil {
		return loc
	}
	l, w := strings.ToLower(filepath.ToSlash(loc)), strings.ToLower(filepath.ToSlash(wd))+"/"
	if strings.HasPrefix(l, w) {
		return loc[len(w):]
	}
	return loc
}

func printLogLine(w io.Writer, l backend.Log, indent string, byTime bool) {
	lvl := strings.ToUpper(l.Level)
	switch l.Level {
	case backend.LevelError:
		lvl = red("ERROR")
	case backend.LevelWarn:
		lvl = yellow("WARN ")
	case backend.LevelDebug:
		lvl = dim("DEBUG")
	default:
		lvl = dim("INFO ")
	}
	msg := firstLine(l.Message)
	var extra []string
	keys := make([]string, 0, len(l.Attrs))
	for k := range l.Attrs {
		if k != "stack" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(extra) >= 6 {
			extra = append(extra, "…")
			break
		}
		extra = append(extra, k+"="+l.Attrs[k])
	}
	line := fmt.Sprintf("%s%s %s %s  %s", indent, dim(l.Time.Local().Format("15:04:05.000")), lvl, dim(l.Service), msg)
	if len(extra) > 0 {
		line += dim("  " + strings.Join(extra, " "))
	}
	if byTime {
		line += dim("  (same time)")
	}
	fmt.Fprintln(w, line)
	if st := l.Attrs["stack"]; st != "" {
		fmt.Fprintln(w, indent+"  "+dim(firstUserFrame(st)))
	}
}

// ---- devpeek logs ----

func logsCmd() *cobra.Command {
	var service, level, since, q, trace string
	var limit int
	var follow, asJSON, reveal bool
	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Backend log lines (from devpeek run, the Go middleware or OpenTelemetry)",
		Example: `  devpeek logs
  devpeek logs --level error --since 10m
  devpeek logs --service api -q "invalid date"
  devpeek logs --follow`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			v := url.Values{}
			set := func(k, val string) {
				if val != "" {
					v.Set(k, val)
				}
			}
			set("service", service)
			set("level", level)
			set("since", since)
			set("q", q)
			set("trace", trace)
			if reveal {
				v.Set("reveal", "true")
			}
			v.Set("limit", strconv.Itoa(limit))
			var res api.ListResponse[backend.Log]
			if err := c.Get(context.Background(), "/v1/backend/logs", v, &res); err != nil {
				return err
			}
			if asJSON && !follow {
				return printJSON(res)
			}
			if len(res.Items) == 0 && !follow {
				var svc struct {
					Items []backend.Service `json:"items"`
				}
				_ = c.Get(context.Background(), "/v1/backend/services", nil, &svc)
				if len(svc.Items) == 0 {
					fmt.Println("No backend connected yet. Run your server with: devpeek run -- <command>")
					fmt.Println(dim("  (or use the Go middleware, or point OpenTelemetry at Devpeek; see devpeek status)"))
				} else {
					fmt.Println("No matching log lines.")
				}
				return nil
			}
			for _, l := range res.Items {
				if asJSON {
					b, _ := json.Marshal(l)
					fmt.Println(string(b))
					continue
				}
				printLogLine(os.Stdout, l, "", false)
			}
			if res.Truncated && !follow {
				fmt.Println(dim(fmt.Sprintf("showing newest %d of %d · use -n to see more", res.Returned, res.TotalMatched)))
			}
			if !follow {
				return nil
			}
			ctx, cancel := ctxWithSignals()
			defer cancel()
			v.Set("logs", "true")
			v.Set("requests", "false")
			v.Del("limit")
			resp, err := c.Raw(ctx, "/v1/stream", v)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			return readSSE(ctx, resp.Body, func(event string, data []byte) {
				if event != "log" {
					return
				}
				if asJSON {
					fmt.Println(string(data))
					return
				}
				var l backend.Log
				if json.Unmarshal(data, &l) == nil {
					printLogLine(os.Stdout, l, "", false)
				}
			})
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "only this service")
	cmd.Flags().StringVar(&level, "level", "", "minimum level: debug, info, warn, error")
	cmd.Flags().StringVar(&since, "since", "", "only newer than this (5m, 1h)")
	cmd.Flags().StringVarP(&q, "grep", "q", "", "text to search for")
	cmd.Flags().StringVar(&trace, "trace", "", "only this trace ID")
	cmd.Flags().IntVarP(&limit, "limit", "n", 50, "newest N lines")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep streaming new lines")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	cmd.Flags().BoolVar(&reveal, "reveal", false, "show secrets instead of redacting them (local only)")
	return cmd
}

// ---- devpeek trace ----

func traceCmd() *cobra.Command {
	var asJSON, reveal bool
	cmd := &cobra.Command{
		Use:     "trace <id>",
		Short:   "Full-stack timeline of one request: browser, server, database and logs",
		Example: "  devpeek trace 42",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			id := strings.TrimPrefix(args[0], "#")
			v := url.Values{}
			if reveal {
				v.Set("reveal", "true")
			}
			var tr api.TraceResponse
			if err := c.Get(context.Background(), "/v1/requests/"+id+"/trace", v, &tr); err != nil {
				return err
			}
			if asJSON {
				return printJSON(tr)
			}
			printTrace(os.Stdout, &tr)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	cmd.Flags().BoolVar(&reveal, "reveal", false, "show secrets instead of redacting them (local only)")
	return cmd
}

func printTrace(w io.Writer, tr *api.TraceResponse) {
	r := tr.Request
	fmt.Fprintf(w, "%s  %s %s\n", bold(fmt.Sprintf("#%d", r.ID)), bold(r.Method), r.URL)
	if tr.SentBy != "" {
		fmt.Fprintf(w, "  %-10s %s\n", "sent by", cyan(tr.SentBy))
	}
	if tr.Backend != nil && tr.Backend.ServedBy != "" {
		fmt.Fprintf(w, "  %-10s %s\n", "served by", cyan(tr.Backend.ServedBy))
	}
	fmt.Fprintln(w)

	// Time window for the bars.
	minOff, maxEnd := 0.0, r.DurationMs
	for _, it := range tr.Timeline {
		minOff = min(minOff, it.OffsetMs)
		maxEnd = max(maxEnd, it.OffsetMs+it.DurationMs)
	}
	span := maxEnd - minOff
	if span <= 0 {
		span = 1
	}
	barW := 30
	labelW := max(30, termWidth()-barW-30)
	for _, it := range tr.Timeline {
		start := int((it.OffsetMs - minOff) / span * float64(barW))
		width := int(it.DurationMs / span * float64(barW))
		start = max(0, min(start, barW-1))
		bar := []rune(strings.Repeat(" ", barW))
		if it.Kind == "log" {
			bar[start] = '•'
		} else {
			width = max(1, min(width, barW-start))
			for i := start; i < start+width; i++ {
				bar[i] = '█'
			}
		}
		colour := dim
		switch {
		case it.Error != "" || it.Status >= 500 || it.Level == backend.LevelError:
			colour = red
		case it.Status >= 400 || it.Level == backend.LevelWarn:
			colour = yellow
		case it.Kind == "browser" || it.Kind == backend.KindServer:
			colour = cyan
		}
		kind := it.Kind
		if it.Kind == "log" && it.Level != "" {
			kind = it.Level
		}
		label := strings.Repeat("  ", it.Depth) + it.Label
		if it.Status > 0 {
			label += " → " + strconv.Itoa(it.Status)
		}
		if it.Match == backend.MatchDuring {
			label += " (during)"
		}
		dur := ""
		if it.Kind != "log" {
			dur = fmtDuration(it.DurationMs)
		}
		fmt.Fprintf(w, "%8s %s %-8s %7s  %s\n", fmt.Sprintf("+%.0fms", it.OffsetMs), colour(string(bar)), kind, dur, truncMiddle(label, labelW))
		if it.Error != "" && it.Kind != "log" {
			fmt.Fprintf(w, "%8s %s %s\n", "", strings.Repeat(" ", barW), red("  "+firstLine(it.Error)))
		}
		if it.Where != "" && it.Kind != "browser" && it.Depth == 1 {
			fmt.Fprintf(w, "%8s %s %s\n", "", strings.Repeat(" ", barW), dim("  "+it.Where))
		}
	}
	if tr.Backend == nil {
		fmt.Fprintln(w)
		fmt.Fprintln(w, dim("No backend connected. Run your server with `devpeek run -- <command>` or the Go middleware to see the server side."))
	} else {
		for _, n := range tr.Backend.Notes {
			fmt.Fprintln(w, dim(n))
		}
	}
	if len(tr.Redacted) > 0 {
		fmt.Fprintln(w, dim("redacted: "+strings.Join(tr.Redacted, ", ")))
	}
}

// ---- status ----

func printBackendStatus(b *api.BackendStatus) {
	if b == nil {
		return
	}
	if len(b.Services) == 0 {
		fmt.Printf("  backend   %s\n", dim("none connected · devpeek run -- <command>, the Go middleware, or OpenTelemetry"))
	}
	for i, sv := range b.Services {
		label := ""
		if i == 0 {
			label = "backend"
		}
		errs := ""
		if sv.Errors > 0 {
			errs = " · " + red(fmt.Sprintf("%d errors", sv.Errors))
		}
		fmt.Printf("  %-9s %s %s\n", label, bold(sv.Name), dim(fmt.Sprintf("%s · %d spans · %d logs · last %s ago", strings.Join(sv.Sources, "+"), sv.Spans, sv.Logs, fmtAgo(sv.LastSeen)))+errs)
	}
	if b.OTLP != "" {
		fmt.Printf("  otlp      %s\n", dim(b.OTLP+"  (OpenTelemetry exporters can send traces and logs here)"))
	}
}

func fmtAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Second:
		return "<1s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}
