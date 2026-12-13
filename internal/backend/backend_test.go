package backend

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestLinkExactByHeader(t *testing.T) {
	st := New(Limits{})
	st.AddSpans([]Span{
		{ID: "s1", TraceID: "t1", Service: "api", Kind: KindServer, Method: "PATCH", Host: "localhost:8089", Path: "/api/profile", Status: 500, Start: t0.Add(ms(5)), DurationMs: 120, Handler: "main.go:58 (main.updateProfile)", Source: "middleware"},
		{ID: "q1", TraceID: "t1", ParentID: "s1", Service: "api", Kind: KindDB, Name: "UPDATE users", Query: "UPDATE users SET dob=$1", Start: t0.Add(ms(10)), DurationMs: 4},
		{ID: "other", TraceID: "t2", Service: "api", Kind: KindServer, Method: "PATCH", Host: "localhost:8089", Path: "/api/profile", Status: 200, Start: t0.Add(ms(6)), DurationMs: 3},
	})
	st.AddLogs([]Log{
		{Time: t0.Add(ms(50)), Service: "api", Level: LevelError, Message: "invalid date", SpanID: "s1", TraceID: "t1"},
		{Time: t0.Add(ms(50)), Service: "api", Level: LevelInfo, Message: "unrelated", TraceID: "t2"},
	})
	l := st.Link(BrowserRequest{Method: "PATCH", Host: "localhost:8089", Path: "/api/profile", Start: t0, End: t0.Add(ms(130)), SpanID: "s1"}, nil)
	if len(l.Spans) == 0 || l.Spans[0].ID != "s1" || l.Spans[0].Match != MatchExact {
		t.Fatalf("exact link: %+v", l.Spans)
	}
	if len(l.Spans[0].Children) != 1 || l.Spans[0].Children[0].Kind != KindDB {
		t.Fatalf("children: %+v", l.Spans[0].Children)
	}
	for _, s := range l.Spans {
		if s.ID == "other" {
			t.Fatal("a span for the same route must not be added when an exact link exists")
		}
	}
	if len(l.Logs) != 1 || l.Logs[0].Message != "invalid date" || l.Logs[0].Match != MatchSpan {
		t.Fatalf("logs: %+v", l.Logs)
	}
	if l.ServedBy() != "main.go:58 (main.updateProfile)" {
		t.Fatalf("served by %q", l.ServedBy())
	}
}

func TestLinkByRouteAndDuring(t *testing.T) {
	st := New(Limits{})
	st.AddSpans([]Span{
		// The BFF (Next.js) handled the browser's request…
		{ID: "a", Service: "web", Kind: KindServer, Method: "POST", Host: "localhost:3000", Path: "/onboarding", Status: 200, Start: t0.Add(ms(2)), DurationMs: 300},
		// …and called the Go API meanwhile.
		{ID: "b", Service: "api", Kind: KindServer, Method: "POST", Host: "localhost:8100", Path: "/v1/accounts", Status: 400, Start: t0.Add(ms(40)), DurationMs: 20},
		// A request from another tab at the same time: claimed elsewhere.
		{ID: "c", Service: "api", Kind: KindServer, Method: "GET", Host: "localhost:8100", Path: "/v1/me", Status: 200, Start: t0.Add(ms(50)), DurationMs: 5},
		// Too late to be related.
		{ID: "d", Service: "api", Kind: KindServer, Method: "GET", Host: "localhost:8100", Path: "/v1/x", Start: t0.Add(ms(900)), DurationMs: 5},
	})
	claimed := func(s Span) bool { return s.ID == "c" }
	l := st.Link(BrowserRequest{Method: "POST", Host: "localhost:3000", Path: "/onboarding", Start: t0, End: t0.Add(ms(310))}, claimed)
	got := map[string]string{}
	for _, s := range l.Spans {
		got[s.ID] = s.Match
	}
	if got["a"] != MatchRoute || got["b"] != MatchDuring || got["c"] != "" || got["d"] != "" {
		t.Fatalf("links: %v", got)
	}
}

func TestLinkLogsWithoutSpans(t *testing.T) {
	st := New(Limits{})
	st.AddLogs([]Log{
		{Time: t0.Add(ms(20)), Service: "api", Level: LevelInfo, Message: "PATCH /api/profile 500", Method: "PATCH", Path: "/api/profile", Status: 500, Source: "run"},
		{Time: t0.Add(ms(15)), Service: "api", Level: LevelError, Message: "ERROR invalid date", Source: "run"},
		{Time: t0.Add(ms(10)), Service: "api", Level: LevelInfo, Message: "chatty info line", Source: "run"},
		{Time: t0.Add(5 * time.Second), Service: "api", Level: LevelError, Message: "much later", Source: "run"},
	})
	l := st.Link(BrowserRequest{Method: "PATCH", Path: "/api/profile", Start: t0, End: t0.Add(ms(130))}, nil)
	var msgs []string
	for _, lg := range l.Logs {
		msgs = append(msgs, lg.Match+":"+lg.Message)
	}
	want := "time:ERROR invalid date,request:PATCH /api/profile 500"
	if strings.Join(msgs, ",") != want {
		t.Fatalf("logs %v, want %s", msgs, want)
	}
}

func TestStoreLimitsAndFollow(t *testing.T) {
	st := New(Limits{MaxSpans: 3, MaxLogs: 2})
	for i := 0; i < 5; i++ {
		st.AddSpans([]Span{{ID: string(rune('a' + i)), Kind: KindServer, Start: t0}})
	}
	if n := len(st.Spans(SpanFilter{})); n != 3 {
		t.Fatalf("spans kept: %d", n)
	}
	if _, ok := st.Span("a"); ok {
		t.Fatal("evicted span still found by ID")
	}
	if _, ok := st.Span("e"); !ok {
		t.Fatal("newest span not found by ID")
	}
	ch, stop := st.Follow(10)
	defer stop()
	st.AddLogs([]Log{{Message: "one", Level: LevelWarn}, {Message: "two"}, {Message: "three", Level: LevelError}})
	if got := len(ch); got != 3 {
		t.Fatalf("followed %d logs", got)
	}
	logs, total := st.Logs(LogFilter{})
	if len(logs) != 2 || total != 2 || logs[1].Message != "three" {
		t.Fatalf("kept logs %+v", logs)
	}
	errs, _ := st.Logs(LogFilter{MinLevel: LevelWarn})
	if len(errs) != 1 {
		t.Fatalf("level filter: %+v", errs)
	}
	svcs := st.Services()
	if len(svcs) != 1 || svcs[0].Name != "backend" || svcs[0].Errors != 1 {
		t.Fatalf("services %+v", svcs)
	}
	st.Reset()
	if !st.Empty() {
		t.Fatal("reset")
	}
}

func TestParseLine(t *testing.T) {
	now := t0
	cases := []struct {
		line                     string
		level, msg, method, path string
		status                   int
		trace                    string
		wantTime                 bool
		attr, attrVal            string
	}{
		{line: `{"time":"2026-12-11T10:00:01.5Z","level":"ERROR","msg":"update failed","method":"PATCH","path":"/api/profile?x=1","status":500,"trace_id":"abc","user":{"id":12}}`,
			level: LevelError, msg: "update failed", method: "PATCH", path: "/api/profile", status: 500, trace: "abc", wantTime: true, attr: "user.id", attrVal: "12"},
		{line: `{"level":"warn","ts":1765447201.25,"caller":"api/main.go:40","msg":"slow query","duration":"1.2s"}`,
			level: LevelWarn, msg: "slow query", wantTime: true, attr: "caller", attrVal: "api/main.go:40"},
		{line: `{"level":50,"time":1765447201250,"msg":"boom","req":{"method":"GET","url":"/api/users?page=2"},"res":{"statusCode":500}}`,
			level: LevelError, msg: "boom", method: "GET", path: "/api/users", status: 500, wantTime: true},
		{line: `time=2026-12-11T10:00:01.000+05:30 level=INFO msg="request done" method=GET path=/api/users status=200 dur=3ms`,
			level: LevelInfo, msg: "request done", method: "GET", path: "/api/users", status: 200, wantTime: true, attr: "dur", attrVal: "3ms"},
		{line: `2026/12/11 10:00:01 ERROR UpdateProfile: invalid date format "10-12-1995"`,
			level: LevelError, msg: `UpdateProfile: invalid date format "10-12-1995"`, wantTime: true},
		{line: `[GIN] 2026/12/11 - 10:00:01 | 404 |     1.2ms |       ::1 | GET      "/api/nope"`,
			level: LevelWarn, method: "GET", path: "/api/nope", status: 404},
		{line: "\x1b[31mERROR\x1b[0m: database is locked", level: LevelError, msg: "database is locked"},
		{line: `127.0.0.1 - - [11/Dec/2026:10:00:01 +0000] "POST /api/save HTTP/1.1" 201 12`, level: LevelInfo, method: "POST", path: "/api/save", status: 201},
		{line: "listening on :8080", level: LevelInfo, msg: "listening on :8080"},
		{line: "panic: runtime error: index out of range [3] with length 2", level: LevelError},
	}
	for _, c := range cases {
		l := ParseLine(c.line, now)
		if l.Level != c.level || (c.msg != "" && l.Message != c.msg) || l.Method != c.method || l.Path != c.path || l.Status != c.status || l.TraceID != c.trace {
			t.Errorf("ParseLine(%q)\n got level=%q msg=%q method=%q path=%q status=%d trace=%q", c.line, l.Level, l.Message, l.Method, l.Path, l.Status, l.TraceID)
		}
		if c.wantTime && l.Time.Equal(now) {
			t.Errorf("ParseLine(%q): time not parsed", c.line)
		}
		if c.attr != "" && l.Attrs[c.attr] != c.attrVal {
			t.Errorf("ParseLine(%q): attr %s=%q, attrs %v", c.line, c.attr, l.Attrs[c.attr], l.Attrs)
		}
	}
}

func TestContinuation(t *testing.T) {
	for _, s := range []string{"goroutine 18 [running]:", "main.main.func1({0x7ff7, 0xc000}, 0xc000)", "\tC:/x/main.go:20 +0x25", "    at handler (/app/server.js:10:5)", "net/http.HandlerFunc.ServeHTTP(...)", "panic({0x7ff6a2c0e0a0?, 0x7ff6a2d4b5c0?})", "main.(*server).handle(0xc0000a)"} {
		if !IsContinuation(s) {
			t.Errorf("%q should continue the previous entry", s)
		}
	}
	for _, s := range []string{"listening on :8080", "error: open file (x)", "GET /api/users 200", "panic: boom", ""} {
		if IsContinuation(s) {
			t.Errorf("%q is a new entry", s)
		}
	}
}

func TestDuplicateLogsFromRunAndMiddleware(t *testing.T) {
	st := New(Limits{})
	t0 := time.Now()
	// Printed first (devpeek run), structured copy second: the printed one goes.
	st.AddLogs([]Log{{Service: "api", Source: "run", Level: LevelError, Time: t0, Message: `invalid date format dob=10-12-1995`}})
	st.AddLogs([]Log{{Service: "api", Source: "middleware", Level: LevelError, Time: t0.Add(50 * time.Millisecond), Message: "invalid date format", SpanID: "s1"}})
	// Structured first, printed second: the printed one is dropped.
	st.AddLogs([]Log{{Service: "api", Source: "middleware", Level: LevelInfo, Time: t0.Add(time.Second), Message: "profile saved", SpanID: "s2"}})
	st.AddLogs([]Log{{Service: "api", Source: "run", Level: LevelInfo, Time: t0.Add(time.Second), Message: "profile saved user=12"}})
	// Run under another name than the middleware's service, arriving
	// together: still the same line, dropped.
	st.AddLogs([]Log{{Service: "api-run", Source: "run", Level: LevelInfo, Time: t0.Add(1100 * time.Millisecond), Message: "profile saved user=12"}})
	// Another service seconds later: kept.
	st.AddLogs([]Log{{Service: "web", Source: "run", Level: LevelInfo, Time: t0.Add(2500 * time.Millisecond), Message: "profile saved"}})
	logs, total := st.Logs(LogFilter{})
	if total != 3 {
		t.Fatalf("want 3 logs, got %d: %+v", total, logs)
	}
	for _, l := range logs {
		if l.Service == "api" && l.SpanID == "" {
			t.Errorf("printed duplicate kept: %+v", l)
		}
	}
	for _, s := range st.Services() {
		if s.Name == "api" && (s.Logs != 2 || s.Errors != 1) {
			t.Errorf("api counts = %d logs, %d errors; want 2, 1", s.Logs, s.Errors)
		}
	}
}

func TestUntaggedLinesNotGuessedForCorrelatedService(t *testing.T) {
	st := New(Limits{})
	t0 := time.Now()
	st.AddSpans([]Span{{ID: "s1", TraceID: "t1", Service: "api", Kind: KindServer, Method: "GET", Host: "localhost:8089", Path: "/api/users", Status: 200, Start: t0.Add(2 * time.Millisecond), DurationMs: 10}})
	st.AddLogs([]Log{
		{Service: "api", Source: "middleware", Level: LevelInfo, Time: t0.Add(-time.Minute), Message: "listening", SpanID: "boot"},
		{Service: "api", Source: "middleware", Level: LevelInfo, Time: t0.Add(5 * time.Millisecond), Message: "http: panic serving 127.0.0.1:1: boom"},
	})
	link := st.Link(BrowserRequest{Method: "GET", Host: "localhost:8089", Path: "/api/users", Start: t0, End: t0.Add(15 * time.Millisecond), SpanID: "s1"}, nil)
	if len(link.Logs) != 0 {
		t.Fatalf("untagged line from a correlated service was linked by time: %+v", link.Logs)
	}
	logs, _ := st.Logs(LogFilter{MinLevel: LevelError})
	if len(logs) != 1 {
		t.Fatalf("panic line not raised to error: %+v", logs)
	}
}

func TestTaggedErrorNotGuessedOntoOtherRequest(t *testing.T) {
	st := New(Limits{})
	t0 := time.Now()
	st.AddLogs([]Log{
		{Service: "api", Level: LevelError, Time: t0.Add(5 * time.Millisecond), Message: "invalid date", SpanID: "other-span"},
		{Service: "worker", Level: LevelError, Time: t0.Add(6 * time.Millisecond), Message: "queue full"},
	})
	// No span for this request: only the untagged error from a service that
	// doesn't tag its logs is a plausible match.
	link := st.Link(BrowserRequest{Method: "GET", Host: "localhost:8089", Path: "/api/users", Start: t0, End: t0.Add(15 * time.Millisecond)}, nil)
	if len(link.Logs) != 1 || link.Logs[0].Message != "queue full" || link.Logs[0].Match != MatchTime {
		t.Fatalf("logs: %+v", link.Logs)
	}
}
