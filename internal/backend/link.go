package backend

import (
	"sort"
	"strings"
	"time"
)

// How a span or log was linked to a browser request.
const (
	// MatchExact: the server reported its span ID in a response header
	// (Go middleware) or the request carried the span's trace ID.
	MatchExact = "exact"
	// MatchRoute: same method, host and path, at the same moment.
	MatchRoute = "matched"
	// MatchDuring: another backend call that ran while the browser request
	// was in flight, e.g. a Next.js server calling your API. Likely, not
	// certain, related.
	MatchDuring = "during"
	// Logs only:
	MatchSpan    = "span"    // the log carries the span or trace ID
	MatchRequest = "request" // an access log line with the same method and path
	MatchTime    = "time"    // logged by the same service while the request ran
)

// SpanHeader is the response header the Go middleware sets so the browser
// capture can link a request to its span exactly, without adding request
// headers (which would trigger CORS preflights).
const SpanHeader = "X-Devpeek-Span"

// BrowserRequest is what linking needs to know about a captured request.
type BrowserRequest struct {
	Method  string
	Host    string // host:port as the browser addressed it
	Path    string
	Start   time.Time
	End     time.Time
	SpanID  string // from the SpanHeader response header
	TraceID string // from a traceparent request header
}

// LinkedSpan is a backend span tied to a browser request, with the
// database queries and outgoing calls made while handling it.
type LinkedSpan struct {
	Span
	Match    string `json:"match"`
	Children []Span `json:"children,omitempty"`
}

// LinkedLog is a log line tied to a browser request.
type LinkedLog struct {
	Log
	Match string `json:"match"`
}

// Link is everything known about the backend side of one browser request.
type Link struct {
	Spans []LinkedSpan `json:"spans,omitempty"`
	Logs  []LinkedLog  `json:"logs,omitempty"`
}

// Empty reports whether nothing was linked.
func (l *Link) Empty() bool { return len(l.Spans) == 0 && len(l.Logs) == 0 }

// ServedBy returns the handler location of the request's own server span.
func (l *Link) ServedBy() string {
	for _, s := range l.Spans {
		if s.Match != MatchDuring && s.Handler != "" {
			return s.Handler
		}
	}
	return ""
}

const (
	maxChildren = 100
	maxDuring   = 10
	maxLinkLogs = 40
	clockSlack  = time.Second // same machine, but browser and server timestamps differ a little
)

// Link finds the backend work behind a browser request. claimed reports
// spans that belong to a different browser request (they are left out of
// "during"); it may be nil.
func (st *Store) Link(r BrowserRequest, claimed func(Span) bool) Link {
	var res Link
	if r.End.Before(r.Start) {
		r.End = r.Start
	}
	used := map[string]bool{}
	add := func(sp Span, match string) {
		if used[sp.ID+"\x00"+itoa(sp.Seq)] {
			return
		}
		used[sp.ID+"\x00"+itoa(sp.Seq)] = true
		res.Spans = append(res.Spans, LinkedSpan{Span: sp, Match: match})
	}

	// 1. Exact: span ID echoed in a response header, or a shared trace ID.
	if r.SpanID != "" {
		if sp, ok := st.Span(r.SpanID); ok {
			add(sp, MatchExact)
		}
	}
	if len(res.Spans) == 0 && r.TraceID != "" {
		trace := st.Spans(SpanFilter{TraceID: r.TraceID, Kind: KindServer})
		for _, sp := range roots(trace) {
			add(sp, MatchExact)
		}
	}

	from, to := r.Start.Add(-2*clockSlack), r.End.Add(2*clockSlack)
	cands := st.Spans(SpanFilter{Kind: KindServer, From: from, To: to})

	// 2. Same method, host and path at the same time: the nearest one.
	if len(res.Spans) == 0 {
		best, bestD := -1, time.Duration(1<<62)
		for i := range cands {
			sp := &cands[i]
			if !sameRequest(sp, r) {
				continue
			}
			if sp.Start.Before(r.Start.Add(-clockSlack)) || sp.Start.After(r.End.Add(clockSlack)) {
				continue
			}
			if d := absDur(sp.Start.Sub(r.Start)); d < bestD {
				best, bestD = i, d
			}
		}
		if best >= 0 {
			add(cands[best], MatchRoute)
		}
	}

	// 3. Other server work that ran inside the request's time window.
	primaryTraces := map[string]bool{}
	for _, s := range res.Spans {
		if s.TraceID != "" {
			primaryTraces[s.TraceID] = true
		}
	}
	during := 0
	for _, sp := range cands {
		if during >= maxDuring {
			break
		}
		if used[sp.ID+"\x00"+itoa(sp.Seq)] || (sp.TraceID != "" && primaryTraces[sp.TraceID]) {
			continue
		}
		if sp.Start.Before(r.Start.Add(-50*time.Millisecond)) || sp.End().After(r.End.Add(50*time.Millisecond)) {
			continue
		}
		if sameRequest(&sp, r) || (claimed != nil && claimed(sp)) {
			continue
		}
		add(sp, MatchDuring)
		during++
	}

	// Children: queries and outgoing calls of each linked span.
	for i := range res.Spans {
		res.Spans[i].Children = st.children(res.Spans[i].Span)
	}

	res.Logs = st.linkLogs(r, res.Spans)
	return res
}

func (st *Store) children(parent Span) []Span {
	var out []Span
	f := SpanFilter{From: parent.Start.Add(-10 * time.Millisecond), To: parent.End().Add(10 * time.Millisecond)}
	if parent.TraceID != "" {
		f = SpanFilter{TraceID: parent.TraceID}
	}
	for _, sp := range st.Spans(f) {
		if sp.Kind == KindServer || sp.ID == parent.ID {
			continue
		}
		if sp.ParentID != parent.ID && (parent.TraceID == "" || sp.TraceID != parent.TraceID) {
			continue
		}
		out = append(out, sp)
		if len(out) >= maxChildren {
			break
		}
	}
	return out
}

func (st *Store) linkLogs(r BrowserRequest, spans []LinkedSpan) []LinkedLog {
	var out []LinkedLog
	seen := map[uint64]bool{}
	add := func(ls []Log, match string) {
		for _, l := range ls {
			if len(out) >= maxLinkLogs || seen[l.Seq] {
				continue
			}
			seen[l.Seq] = true
			out = append(out, LinkedLog{Log: l, Match: match})
		}
	}
	for _, sp := range spans {
		byID, _ := st.Logs(LogFilter{SpanID: sp.ID})
		add(byID, MatchSpan)
		if sp.TraceID != "" {
			byTrace, _ := st.Logs(LogFilter{TraceID: sp.TraceID})
			add(byTrace, MatchSpan)
		}
	}
	if len(spans) > 0 && len(out) == 0 {
		// Spans without log correlation: the same service's lines during the span.
		for _, sp := range spans {
			if sp.Match == MatchDuring || st.Correlated(sp.Service) {
				continue
			}
			ls, _ := st.Logs(LogFilter{Service: sp.Service, Since: sp.Start.Add(-50 * time.Millisecond), Until: sp.End().Add(200 * time.Millisecond)})
			add(untraced(ls), MatchTime)
		}
	}
	// Access-log lines for this method and path (e.g. from `devpeek run`).
	window, _ := st.Logs(LogFilter{Since: r.Start.Add(-clockSlack), Until: r.End.Add(2 * clockSlack)})
	var req, warn []Log
	// A line tagged with a span belongs to that span, and untagged lines from
	// services that tag their logs can't be pinned on this request by time.
	correlated := map[string]bool{}
	for _, l := range window {
		if _, ok := correlated[l.Service]; !ok {
			correlated[l.Service] = st.Correlated(l.Service)
		}
	}
	for _, l := range window {
		if l.Path != "" && l.Path == r.Path && (l.Method == "" || strings.EqualFold(l.Method, r.Method)) {
			req = append(req, l)
		} else if len(spans) == 0 && LevelAtLeast(l.Level, LevelWarn) && l.SpanID == "" && l.TraceID == "" &&
			!correlated[l.Service] && !l.Time.Before(r.Start) && !l.Time.After(r.End.Add(500*time.Millisecond)) {
			warn = append(warn, l)
		}
	}
	add(req, MatchRequest)
	add(warn, MatchTime)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out
}

func untraced(ls []Log) []Log {
	var out []Log
	for _, l := range ls {
		if l.TraceID == "" && l.SpanID == "" {
			out = append(out, l)
		}
	}
	return out
}

// roots returns spans whose parent isn't in the set.
func roots(spans []Span) []Span {
	ids := map[string]bool{}
	for _, s := range spans {
		ids[s.ID] = true
	}
	var out []Span
	for _, s := range spans {
		if s.ParentID == "" || !ids[s.ParentID] {
			out = append(out, s)
		}
	}
	return out
}

func sameRequest(sp *Span, r BrowserRequest) bool {
	if !strings.EqualFold(sp.Method, r.Method) || sp.Path != r.Path {
		return false
	}
	return sp.Host == "" || r.Host == "" || strings.EqualFold(sp.Host, r.Host)
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func itoa(n uint64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
