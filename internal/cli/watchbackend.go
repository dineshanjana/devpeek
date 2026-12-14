package cli

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/model"
)

// Layout of `devpeek watch --backend`:
//
//	TIME      ID     METHOD STATUS   TOTAL  SERVER  DB            URL
//	10:02:31  #42    GET    200      1.42s   1.40s  1.05s · 3q    localhost:8080/api/transactions
//	          └─ slowest  0.98s  SELECT id, amount FROM transactions WHERE org_id = $1
const (
	wbIndent  = "          " // under the ID column
	wbDBWidth = 12
)

func backendWatchHeader() string {
	return dim(fmt.Sprintf("%-8s  %-6s %-6s %-6s %7s %7s  %-*s  %s",
		"TIME", "ID", "METHOD", "STATUS", "TOTAL", "SERVER", wbDBWidth, "DB", "URL"))
}

// durColor colours a duration: green under 200ms, yellow under 1s, red above.
func durColor(ms float64, s string) string {
	switch {
	case ms >= 1000:
		return red(s)
	case ms >= 200:
		return yellow(s)
	}
	return green(s)
}

// fmtMs is fmtDuration, but shows sub-millisecond work as "<1ms".
func fmtMs(ms float64) string {
	if ms < 1 {
		return "<1ms"
	}
	return fmtDuration(ms)
}

// backendWatchLines renders one request (and its sub-lines) for
// `devpeek watch --backend`.
func backendWatchLines(r *api.RequestSummary, withParts bool, width int) []string {
	status := strconv.Itoa(r.Status)
	if r.State == model.StateFailed {
		status = "ERR"
	}
	target := strings.TrimPrefix(strings.TrimPrefix(r.URL, "http://"), "https://")
	b := r.Backend
	server, db := dim(pad("—", 7, true)), dim(pad("—", wbDBWidth, false))
	if b.HasServer() {
		server = durColor(*b.ServerMs, pad(fmtMs(*b.ServerMs), 7, true))
		if b.DBMs != nil {
			txt := fmtMs(*b.DBMs) + " · " + strconv.Itoa(b.Queries) + "q"
			db = durColor(*b.DBMs, pad(txt, wbDBWidth, false))
		}
	}
	total := pad(fmtDuration(r.DurationMs), 7, true)
	if r.DurationMs > 0 {
		total = durColor(r.DurationMs, total)
	}
	line := fmt.Sprintf("%s  %-6s %s %s %s %s  %s  %s",
		dim(r.Time.Local().Format("15:04:05")), "#"+strconv.FormatUint(r.ID, 10),
		bold(pad(r.Method, 6, false)), statusColor(r.Status, string(r.State))(pad(status, 6, false)),
		total, server, db, truncMiddle(target, max(20, width-62)))
	if r.Error != "" && r.Status == 0 {
		line += "  " + red(r.Error)
	}
	out := []string{line}
	if b == nil {
		return out
	}

	type sub struct {
		label, text string
		color       func(string) string
	}
	var subs []sub
	room := max(20, width-len(wbIndent)-14)
	if withParts {
		parts := b.Parts
		for i := 0; i < len(parts); {
			p := parts[i]
			// Runs of the same query (an N+1 loop) become one line.
			n, total := 1, p.DurationMs
			for p.Error == "" && i+n < len(parts) && parts[i+n].Kind == p.Kind && parts[i+n].Label == p.Label && parts[i+n].Error == "" {
				total += parts[i+n].DurationMs
				n++
			}
			i += n
			c := func(s string) string { return s }
			label := p.Label
			if n > 1 {
				label = "×" + strconv.Itoa(n) + " " + label
			}
			text := pad(fmtMs(total), 6, true) + "  " + truncMiddle(label, room)
			if p.Error != "" {
				c = red
				text += "  " + p.Error
			}
			subs = append(subs, sub{p.Kind, text, c})
		}
	}
	if b.Error != "" && (!withParts || b.ErrorSource == "server" || b.ErrorSource == "log") {
		switch {
		case b.ErrorSource == "log":
			text := truncMiddle(b.Error, room)
			switch b.ErrorMatch {
			case backend.MatchTime:
				text += dim("  (logged during this request)")
			case backend.MatchRequest:
				text += dim("  (access log)")
			}
			subs = append(subs, sub{"log ERROR", text, red})
		default:
			text := truncMiddle(b.Error, room)
			if b.ErrorSource != "server" {
				text = b.ErrorSource + ": " + text
			}
			if b.Handler != "" {
				text += "   " + dim(b.Handler)
			}
			subs = append(subs, sub{"error", text, red})
		}
	}
	if b.Repeated != nil {
		text := fmt.Sprintf("×%d %s   %s", b.Repeated.Count, truncMiddle(b.Repeated.Query, room-16), fmtMs(b.Repeated.TotalMs))
		subs = append(subs, sub{"N+1", text, yellow})
	} else if !withParts && b.Error == "" && worthShowingSlowest(b) {
		label := b.Slowest.Label
		if b.Slowest.Kind != backend.KindDB {
			label = b.Slowest.Kind + ": " + label
		}
		text := pad(fmtMs(b.Slowest.DurationMs), 6, true) + "  " + truncMiddle(label, room)
		subs = append(subs, sub{"slowest", text, durColorFunc(b.Slowest.DurationMs)})
	}
	for i, s := range subs {
		branch := "├─ "
		if i == len(subs)-1 {
			branch = "└─ "
		}
		out = append(out, wbIndent+dim(branch)+s.color(pad(s.label, 9, false))+" "+s.text)
	}
	return out
}

func durColorFunc(ms float64) func(string) string {
	return func(s string) string { return durColor(ms, s) }
}

// worthShowingSlowest: the slowest part is worth a line when it took a real
// share of the server's time.
func worthShowingSlowest(b *backend.Summary) bool {
	if b.Slowest == nil || !b.HasServer() || b.Slowest.DurationMs < 20 {
		return false
	}
	return b.Slowest.DurationMs >= 0.3**b.ServerMs
}

// watchStats collects the summary printed when `watch --backend` stops.
type watchStats struct {
	requests, failed, linked int
	slowServer, mostDB       *api.RequestSummary
	repeated                 map[string]*api.RequestSummary // by method + path
}

func (w *watchStats) add(r api.RequestSummary) {
	w.requests++
	if r.State == model.StateFailed || r.Status >= 400 {
		w.failed++
	}
	b := r.Backend
	if !b.HasServer() {
		return
	}
	w.linked++
	if w.slowServer == nil || *b.ServerMs > *w.slowServer.Backend.ServerMs {
		cp := r
		w.slowServer = &cp
	}
	if b.DBMs != nil && (w.mostDB == nil || *b.DBMs > *w.mostDB.Backend.DBMs) {
		cp := r
		w.mostDB = &cp
	}
	if b.Repeated != nil {
		if w.repeated == nil {
			w.repeated = map[string]*api.RequestSummary{}
		}
		k := r.Method + " " + pathOnly(r.Path)
		if old := w.repeated[k]; old == nil || b.Repeated.Count > old.Backend.Repeated.Count {
			cp := r
			w.repeated[k] = &cp
		}
	}
}

func (w *watchStats) lines() []string {
	if w.requests == 0 {
		return nil
	}
	head := fmt.Sprintf("%d requests · %d failed · backend linked: %d", w.requests, w.failed, w.linked)
	out := []string{"", bold(head)}
	name := func(r *api.RequestSummary) string { return pad(r.Method+" "+pathOnly(r.Path), 34, false) }
	if r := w.slowServer; r != nil {
		txt := fmtMs(*r.Backend.ServerMs)
		if r.Backend.DBMs != nil {
			txt += " (DB " + fmtMs(*r.Backend.DBMs) + ")"
		}
		out = append(out, "Slowest server:  "+name(r)+" "+txt)
	}
	if r := w.mostDB; r != nil {
		out = append(out, fmt.Sprintf("Most DB time:    %s %d queries · %s", name(r), r.Backend.Queries, fmtMs(*r.Backend.DBMs)))
	}
	keys := make([]string, 0, len(w.repeated))
	for k := range w.repeated {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r := w.repeated[k]
		out = append(out, yellow(fmt.Sprintf("N+1:             %s ×%d same query", name(r), r.Backend.Repeated.Count)))
	}
	if w.linked == 0 {
		out = append(out, dim("No request was linked to a server span: add devpeek.Handler(mux) to a Go backend, or run it with OpenTelemetry."))
	}
	return out
}

func pathOnly(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		return p[:i]
	}
	return p
}
