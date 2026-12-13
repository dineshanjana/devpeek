// Package backend holds what Devpeek learns from the servers behind the
// browser: server spans (one per handled request, plus database queries and
// outgoing calls) and log lines. Data arrives from the Go middleware,
// `devpeek run` and the OpenTelemetry receiver, and is linked to browser
// requests at query time.
package backend

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Span kinds.
const (
	KindServer   = "server"   // the backend handling one HTTP request
	KindClient   = "client"   // an outgoing HTTP call made by the backend
	KindDB       = "db"       // a database query
	KindInternal = "internal" // anything else
)

// Span is one unit of backend work.
type Span struct {
	Seq        uint64            `json:"seq"`
	ID         string            `json:"id"`
	TraceID    string            `json:"trace_id,omitempty"`
	ParentID   string            `json:"parent_id,omitempty"`
	Service    string            `json:"service"`
	Kind       string            `json:"kind"`
	Name       string            `json:"name"`
	Method     string            `json:"method,omitempty"`
	Host       string            `json:"host,omitempty"` // Host header the server saw, e.g. localhost:8080
	Path       string            `json:"path,omitempty"`
	Route      string            `json:"route,omitempty"` // matched pattern, e.g. PATCH /api/profile/{id}
	Status     int               `json:"status,omitempty"`
	Start      time.Time         `json:"start"`
	DurationMs float64           `json:"duration_ms"`
	Handler    string            `json:"handler,omitempty"` // "handlers/profile.go:112 (main.updateProfile)"
	Error      string            `json:"error,omitempty"`
	ErrorBody  string            `json:"error_body,omitempty"` // start of a 4xx/5xx response body
	Stack      string            `json:"stack,omitempty"`      // panic stack
	Query      string            `json:"query,omitempty"`      // database statement
	Attrs      map[string]string `json:"attributes,omitempty"`
	Source     string            `json:"source"` // middleware, otlp
}

// End is when the span finished.
func (s *Span) End() time.Time {
	return s.Start.Add(time.Duration(s.DurationMs * float64(time.Millisecond)))
}

// Failed reports a server error, panic or recorded error.
func (s *Span) Failed() bool {
	return s.Status >= 500 || s.Error != "" || s.Stack != ""
}

// Log levels, lowest first.
const (
	LevelDebug = "debug"
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"
)

var levelRank = map[string]int{LevelDebug: 0, LevelInfo: 1, LevelWarn: 2, LevelError: 3}

// LevelAtLeast reports whether level is at least min ("" counts as info).
func LevelAtLeast(level, min string) bool {
	if min == "" {
		return true
	}
	if level == "" {
		level = LevelInfo
	}
	return levelRank[level] >= levelRank[min]
}

// NormalizeLevel maps the many spellings (WARNING, err, fatal, 50…) to the
// four levels.
func NormalizeLevel(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "trace", "debug", "dbug", "debg", "10", "20", "-4":
		return LevelDebug
	case "warn", "warning", "wrn", "40", "4":
		return LevelWarn
	case "error", "err", "eror", "fatal", "panic", "crit", "critical", "alert", "emerg", "dpanic", "50", "60", "8":
		return LevelError
	case "":
		return ""
	}
	return LevelInfo
}

// Log is one backend log line.
type Log struct {
	Seq     uint64            `json:"seq"`
	Time    time.Time         `json:"time"`
	Service string            `json:"service"`
	Level   string            `json:"level,omitempty"`
	Message string            `json:"message"`
	Attrs   map[string]string `json:"attributes,omitempty"`
	TraceID string            `json:"trace_id,omitempty"`
	SpanID  string            `json:"span_id,omitempty"`
	// Method, Path and Status are filled when the line describes an HTTP
	// request (access logs), so it can be linked without a trace ID.
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	Status int    `json:"status,omitempty"`
	Stream string `json:"stream,omitempty"` // stdout or stderr, for `devpeek run`
	Source string `json:"source"`           // run, middleware, otlp
}

// Limits bound memory use.
type Limits struct {
	MaxSpans int
	MaxLogs  int
}

// Service summarises one backend that sent data.
type Service struct {
	Name     string    `json:"name"`
	Sources  []string  `json:"sources"`
	Spans    int       `json:"spans"`
	Logs     int       `json:"logs"`
	Errors   int       `json:"errors"`
	LastSeen time.Time `json:"last_seen"`
}

// Store keeps the newest spans and logs in memory.
type Store struct {
	lim Limits

	mu      sync.RWMutex
	spans   []Span // oldest first
	logs    []Log
	seq     uint64
	byID    map[string]int // span ID -> Seq (to find it after trimming)
	svc     map[string]*Service
	subs    map[chan Log]struct{}
	dropped uint64

	correlated map[string]bool // services whose logs carry span/trace IDs
}

// New creates a store. Zero limits use defaults.
func New(l Limits) *Store {
	if l.MaxSpans <= 0 {
		l.MaxSpans = 10000
	}
	if l.MaxLogs <= 0 {
		l.MaxLogs = 20000
	}
	return &Store{lim: l, byID: map[string]int{}, svc: map[string]*Service{}, subs: map[chan Log]struct{}{}, correlated: map[string]bool{}}
}

func (st *Store) service(name, source string, t time.Time) *Service {
	s := st.svc[name]
	if s == nil {
		s = &Service{Name: name}
		st.svc[name] = s
	}
	found := false
	for _, x := range s.Sources {
		if x == source {
			found = true
		}
	}
	if !found && source != "" {
		s.Sources = append(s.Sources, source)
		sort.Strings(s.Sources)
	}
	if t.After(s.LastSeen) {
		s.LastSeen = t
	}
	return s
}

// AddSpans stores spans. Missing services are named "backend".
func (st *Store) AddSpans(spans []Span) {
	if len(spans) == 0 {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, sp := range spans {
		if sp.Service == "" {
			sp.Service = "backend"
		}
		if sp.Kind == "" {
			sp.Kind = KindInternal
		}
		st.seq++
		sp.Seq = st.seq
		st.spans = append(st.spans, sp)
		if sp.ID != "" {
			st.byID[sp.ID] = int(sp.Seq)
		}
		s := st.service(sp.Service, sp.Source, sp.End())
		s.Spans++
		if sp.Kind == KindServer && sp.Failed() {
			s.Errors++
		}
	}
	if over := len(st.spans) - st.lim.MaxSpans; over > 0 {
		for _, old := range st.spans[:over] {
			if st.byID[old.ID] == int(old.Seq) {
				delete(st.byID, old.ID)
			}
		}
		st.spans = append([]Span(nil), st.spans[over:]...)
	}
}

// isPanicLine spots crash reports that loggers print at a normal level,
// such as net/http's "http: panic serving 127.0.0.1:1234: ...".
func isPanicLine(msg string) bool {
	return strings.HasPrefix(msg, "http: panic serving ") || strings.HasPrefix(msg, "panic: ")
}

// dupWindow is how far apart the same line may arrive from two sources.
const dupWindow = 3 * time.Second

// dupCrossWindow is the tighter window for copies under different service names.
const dupCrossWindow = time.Second

// duplicateLocked handles a server that both prints its logs (captured by
// `devpeek run`) and sends them through the middleware's slog handler: the
// structured copy wins because it carries span and trace IDs. It reports
// whether l should be dropped, and removes an earlier printed copy of a
// structured line. The caller holds st.mu.
func (st *Store) duplicateLocked(l Log) bool {
	if len(l.Message) < 6 {
		return false
	}
	printed := l.Source == "run"
	for i := len(st.logs) - 1; i >= 0 && len(st.logs)-i <= 500; i-- {
		o := st.logs[i]
		d := l.Time.Sub(o.Time)
		if d > dupWindow || d < -dupWindow {
			if d > dupWindow {
				break
			}
			continue
		}
		if (o.Source == "run") == printed || len(o.Message) < 6 {
			continue
		}
		// The run name and the middleware's service name often differ
		// ("api" vs "shop-api"), so other services count too, but
		// only for lines that arrive almost together.
		if o.Service != l.Service && (d > dupCrossWindow || d < -dupCrossWindow) {
			continue
		}
		if o.Level != "" && l.Level != "" && o.Level != l.Level {
			continue
		}
		if printed {
			if strings.Contains(l.Message, o.Message) {
				return true
			}
			continue
		}
		if strings.Contains(o.Message, l.Message) {
			st.logs = append(st.logs[:i], st.logs[i+1:]...)
			if s := st.svc[o.Service]; s != nil {
				s.Logs--
				if o.Level == LevelError {
					s.Errors--
				}
			}
			return false
		}
	}
	return false
}

// AddLogs stores log lines and notifies followers.
func (st *Store) AddLogs(logs []Log) {
	if len(logs) == 0 {
		return
	}
	st.mu.Lock()
	added := make([]Log, 0, len(logs))
	for _, l := range logs {
		if l.Service == "" {
			l.Service = "backend"
		}
		if l.Time.IsZero() {
			l.Time = time.Now()
		}
		if l.Level != LevelError && isPanicLine(l.Message) {
			l.Level = LevelError
		}
		if st.duplicateLocked(l) {
			continue
		}
		if l.SpanID != "" || l.TraceID != "" {
			st.correlated[l.Service] = true
		}
		st.seq++
		l.Seq = st.seq
		st.logs = append(st.logs, l)
		added = append(added, l)
		s := st.service(l.Service, l.Source, l.Time)
		s.Logs++
		if l.Level == LevelError {
			s.Errors++
		}
	}
	if over := len(st.logs) - st.lim.MaxLogs; over > 0 {
		st.logs = append([]Log(nil), st.logs[over:]...)
	}
	subs := make([]chan Log, 0, len(st.subs))
	for ch := range st.subs {
		subs = append(subs, ch)
	}
	st.mu.Unlock()
	for _, ch := range subs {
		for _, l := range added {
			select {
			case ch <- l:
			default:
				st.mu.Lock()
				st.dropped++
				st.mu.Unlock()
			}
		}
	}
}

// Follow returns a channel of new logs; call the returned func to stop.
func (st *Store) Follow(buf int) (<-chan Log, func()) {
	ch := make(chan Log, buf)
	st.mu.Lock()
	st.subs[ch] = struct{}{}
	st.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			st.mu.Lock()
			delete(st.subs, ch)
			st.mu.Unlock()
		})
	}
}

// Reset clears spans and logs (services are forgotten too).
func (st *Store) Reset() {
	st.mu.Lock()
	st.spans, st.logs = nil, nil
	st.byID = map[string]int{}
	st.svc = map[string]*Service{}
	st.correlated = map[string]bool{}
	st.mu.Unlock()
}

// Empty reports whether no backend has sent anything yet.
func (st *Store) Empty() bool {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return len(st.spans) == 0 && len(st.logs) == 0
}

// Services lists backends that sent data, most recent first.
func (st *Store) Services() []Service {
	st.mu.RLock()
	defer st.mu.RUnlock()
	out := make([]Service, 0, len(st.svc))
	for _, s := range st.svc {
		cp := *s
		cp.Sources = append([]string(nil), s.Sources...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
	return out
}

// SpanFilter selects spans.
type SpanFilter struct {
	Service string
	Kind    string
	TraceID string
	From    time.Time // span overlaps [From, To]
	To      time.Time
}

// Spans returns matching spans, oldest first.
func (st *Store) Spans(f SpanFilter) []Span {
	st.mu.RLock()
	defer st.mu.RUnlock()
	var out []Span
	for i := range st.spans {
		s := &st.spans[i]
		if f.Service != "" && s.Service != f.Service {
			continue
		}
		if f.Kind != "" && s.Kind != f.Kind {
			continue
		}
		if f.TraceID != "" && s.TraceID != f.TraceID {
			continue
		}
		if !f.From.IsZero() && s.End().Before(f.From) {
			continue
		}
		if !f.To.IsZero() && s.Start.After(f.To) {
			continue
		}
		out = append(out, *s)
	}
	return out
}

// Span finds a span by ID.
func (st *Store) Span(id string) (Span, bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	seq, ok := st.byID[id]
	if !ok {
		return Span{}, false
	}
	i := sort.Search(len(st.spans), func(i int) bool { return st.spans[i].Seq >= uint64(seq) })
	if i < len(st.spans) && st.spans[i].Seq == uint64(seq) {
		return st.spans[i], true
	}
	return Span{}, false
}

// LogFilter selects logs.
type LogFilter struct {
	Service  string
	MinLevel string
	Since    time.Time
	Until    time.Time
	Text     string // case-insensitive substring of message or attributes
	TraceID  string
	SpanID   string
	AfterSeq uint64
	Limit    int // newest N (0 = all)
}

// Match reports whether a log passes the filter (Limit/AfterSeq ignored).
func (f *LogFilter) Match(l *Log) bool {
	if f.Service != "" && !strings.EqualFold(l.Service, f.Service) {
		return false
	}
	if !LevelAtLeast(l.Level, f.MinLevel) {
		return false
	}
	if !f.Since.IsZero() && l.Time.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && l.Time.After(f.Until) {
		return false
	}
	if f.TraceID != "" && l.TraceID != f.TraceID {
		return false
	}
	if f.SpanID != "" && l.SpanID != f.SpanID {
		return false
	}
	if f.Text != "" {
		q := strings.ToLower(f.Text)
		if !strings.Contains(strings.ToLower(l.Message), q) {
			hit := false
			for k, v := range l.Attrs {
				if strings.Contains(strings.ToLower(k+"="+v), q) {
					hit = true
					break
				}
			}
			if !hit {
				return false
			}
		}
	}
	return true
}

// Logs returns matching logs oldest first, plus the number that matched
// before Limit was applied.
func (st *Store) Logs(f LogFilter) ([]Log, int) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	var out []Log
	for i := range st.logs {
		l := &st.logs[i]
		if l.Seq <= f.AfterSeq || !f.Match(l) {
			continue
		}
		out = append(out, *l)
	}
	total := len(out)
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[len(out)-f.Limit:]
	}
	// Sources batch differently (devpeek run, middleware, OTLP), so arrival
	// order isn't time order.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, total
}

// Correlated reports whether service sends logs tagged with span or trace
// IDs. For such services an untagged line can't be assigned to a request
// by time alone: it belongs to whatever else was running.
func (st *Store) Correlated(service string) bool {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.correlated[service]
}
