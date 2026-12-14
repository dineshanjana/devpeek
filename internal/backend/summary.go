package backend

import (
	"sort"
	"strings"
)

// RepeatThreshold is how many runs of the same query in one request count as
// an N+1 pattern.
const RepeatThreshold = 5

// Summary condenses the backend side of one browser request into the numbers
// shown by live views (watch --backend, the TUI) and request lists.
type Summary struct {
	Service string `json:"service,omitempty"`
	// Match is how the server span was found: exact or matched. Empty when
	// only log lines (or unrelated "during" work) were linked.
	Match        string   `json:"match,omitempty"`
	ServerStatus int      `json:"server_status,omitempty"`
	ServerMs     *float64 `json:"server_ms,omitempty"`
	// DBMs is the summed duration of the request's database spans (queries
	// that ran in parallel are counted in full). Absent when none were seen.
	DBMs     *float64 `json:"db_ms,omitempty"`
	Queries  int      `json:"queries,omitempty"`
	Handler  string   `json:"handler,omitempty"`
	Slowest  *Part    `json:"slowest,omitempty"`  // the slowest query, call or code section
	Repeated *Repeat  `json:"repeated,omitempty"` // the same query run RepeatThreshold+ times
	Error    string   `json:"error,omitempty"`
	// ErrorSource says where Error came from: "server" (the request's span),
	// "db", "client" or "internal" (a child span), or "log".
	ErrorSource string `json:"error_source,omitempty"`
	ErrorMatch  string `json:"error_match,omitempty"` // for log errors: how the line was linked
	// Parts lists every query, outgoing call and code section, oldest first.
	// Only filled when asked for.
	Parts []Part `json:"parts,omitempty"`
}

// Part is one child span of the request's server span.
type Part struct {
	Kind       string  `json:"kind"` // db, client, internal
	Label      string  `json:"label"`
	DurationMs float64 `json:"duration_ms"`
	Error      string  `json:"error,omitempty"`
}

// Repeat is a query that ran many times in one request.
type Repeat struct {
	Query   string  `json:"query"`
	Count   int     `json:"count"`
	TotalMs float64 `json:"total_ms"`
}

// HasServer reports whether the server's own span was found.
func (s *Summary) HasServer() bool { return s != nil && s.ServerMs != nil }

// Summarize condenses a Link. It returns nil when nothing useful was linked:
// no server span of the request itself and no error log lines.
func Summarize(l Link, withParts bool) *Summary {
	var primary *LinkedSpan
	for i := range l.Spans {
		if l.Spans[i].Match != MatchDuring {
			primary = &l.Spans[i]
			break
		}
	}
	sum := &Summary{}
	if primary != nil {
		sp := primary
		ms := sp.DurationMs
		sum.Service, sum.Match, sum.ServerStatus, sum.ServerMs, sum.Handler = sp.Service, sp.Match, sp.Status, &ms, sp.Handler
		children := append([]Span(nil), sp.Children...)
		sort.SliceStable(children, func(i, j int) bool { return children[i].Start.Before(children[j].Start) })
		var dbMs float64
		groups := map[string]*Repeat{}
		var order []string
		for i := range children {
			ch := &children[i]
			p := Part{Kind: ch.Kind, Label: partLabel(ch), DurationMs: ch.DurationMs, Error: ch.Error}
			if withParts {
				sum.Parts = append(sum.Parts, p)
			}
			if sum.Slowest == nil || p.DurationMs > sum.Slowest.DurationMs {
				cp := p
				sum.Slowest = &cp
			}
			if ch.Kind == KindDB {
				sum.Queries++
				dbMs += ch.DurationMs
				key := normalizeQuery(p.Label)
				g := groups[key]
				if g == nil {
					g = &Repeat{Query: p.Label}
					groups[key] = g
					order = append(order, key)
				}
				g.Count++
				g.TotalMs += ch.DurationMs
			}
			if sum.Error == "" && ch.Error != "" {
				sum.Error, sum.ErrorSource = ch.Error, ch.Kind
			}
		}
		if sum.Queries > 0 {
			sum.DBMs = &dbMs
		}
		for _, k := range order {
			if g := groups[k]; g.Count >= RepeatThreshold && (sum.Repeated == nil || g.Count > sum.Repeated.Count) {
				sum.Repeated = g
			}
		}
		// An error the handler recorded, or a panic, wins over a failed child
		// span; a 500's response body is only the fallback.
		switch {
		case sp.Error != "":
			sum.Error, sum.ErrorSource = sp.Error, "server"
		case sp.Stack != "":
			sum.Error, sum.ErrorSource = "panic: "+firstLine(sp.Stack), "server"
		case sum.Error == "" && sp.Status >= 500 && sp.ErrorBody != "":
			sum.Error, sum.ErrorSource = firstLine(sp.ErrorBody), "server"
		}
	}
	if sum.Error == "" {
		for _, lg := range l.Logs {
			if LevelAtLeast(lg.Level, LevelError) {
				sum.Error, sum.ErrorSource, sum.ErrorMatch = firstLine(lg.Message), "log", lg.Match
				if sum.Service == "" {
					sum.Service = lg.Service
				}
				break
			}
		}
	}
	if primary == nil && sum.Error == "" {
		return nil
	}
	return sum
}

func partLabel(sp *Span) string {
	switch {
	case sp.Kind == KindDB && sp.Query != "":
		return firstLine(collapseSpace(sp.Query))
	case sp.Kind == KindClient && sp.Method != "":
		if l := strings.TrimSpace(sp.Method + " " + sp.Host + sp.Path); l != "" {
			return l
		}
	}
	return firstLine(sp.Name)
}

func normalizeQuery(q string) string { return strings.ToLower(collapseSpace(q)) }

func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i]) + " …"
	}
	return s
}
