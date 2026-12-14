package backend

import (
	"testing"
	"time"
)

func TestSummarize(t *testing.T) {
	t0 := time.Now()
	db := func(q string, at, ms float64) Span {
		return Span{Kind: KindDB, Query: q, Start: t0.Add(time.Duration(at * float64(time.Millisecond))), DurationMs: ms}
	}
	server := LinkedSpan{
		Span:  Span{ID: "s1", Service: "api", Kind: KindServer, Status: 200, DurationMs: 1400, Handler: "handlers.go:42 (main.list)"},
		Match: MatchExact,
		Children: []Span{
			db("SELECT name FROM orgs WHERE id = $1", 980, 50),
			db("SELECT id, amount\n  FROM transactions WHERE org_id = $1", 5, 980),
			{Kind: KindInternal, Name: "build response", Start: t0.Add(1060 * time.Millisecond), DurationMs: 320},
		},
	}
	s := Summarize(Link{Spans: []LinkedSpan{server}}, true)
	if !s.HasServer() || *s.ServerMs != 1400 || s.Queries != 2 || *s.DBMs != 1030 || s.Match != MatchExact || s.Handler == "" {
		t.Fatalf("summary: %+v", s)
	}
	if s.Slowest == nil || s.Slowest.DurationMs != 980 || s.Slowest.Label != "SELECT id, amount FROM transactions WHERE org_id = $1" {
		t.Fatalf("slowest: %+v", s.Slowest)
	}
	if len(s.Parts) != 3 || s.Parts[0].DurationMs != 980 || s.Parts[2].Kind != KindInternal {
		t.Fatalf("parts should be in start order: %+v", s.Parts)
	}
	if s.Repeated != nil || s.Error != "" {
		t.Fatalf("nothing repeated or failed: %+v", s)
	}
	if Summarize(Link{Spans: []LinkedSpan{server}}, false).Parts != nil {
		t.Fatal("parts only when asked")
	}

	// N+1: the same query (whitespace and case aside) 25 times.
	n1 := LinkedSpan{Span: Span{Kind: KindServer, Status: 200, DurationMs: 290}, Match: MatchRoute}
	for i := 0; i < 25; i++ {
		q := "SELECT * FROM categories WHERE id = $1"
		if i%2 == 1 {
			q = "select *  from categories\nwhere id = $1"
		}
		n1.Children = append(n1.Children, db(q, float64(i*10), 8))
	}
	n1.Children = append(n1.Children, db("SELECT count(*) FROM categories", 300, 2))
	s = Summarize(Link{Spans: []LinkedSpan{n1}}, false)
	if s.Repeated == nil || s.Repeated.Count != 25 || s.Repeated.TotalMs != 200 || s.Queries != 26 {
		t.Fatalf("repeated: %+v", s.Repeated)
	}

	// A 500's response body is the fallback; a failed query says more.
	failing := LinkedSpan{Span: Span{Kind: KindServer, Status: 500, DurationMs: 120, ErrorBody: `{"error":"invalid date format"}` + "\n..."}, Match: MatchExact}
	if s = Summarize(Link{Spans: []LinkedSpan{failing}}, false); s.Error != `{"error":"invalid date format"} …` || s.ErrorSource != "server" {
		t.Fatalf("error body: %+v", s)
	}
	failing.Children = []Span{{Kind: KindDB, Query: "UPDATE users SET dob = $1", Error: "invalid input syntax for type date", DurationMs: 8}}
	if s = Summarize(Link{Spans: []LinkedSpan{failing}}, false); s.Error != "invalid input syntax for type date" || s.ErrorSource != KindDB {
		t.Fatalf("child error: %+v", s)
	}
	// An error the handler recorded, or a panic, wins over everything.
	failing.Error = "invalid date format"
	if s = Summarize(Link{Spans: []LinkedSpan{failing}}, false); s.Error != "invalid date format" || s.ErrorSource != "server" {
		t.Fatalf("recorded error: %+v", s)
	}
	failing.Error = ""
	failing.Stack = "runtime error: index out of range\ngoroutine 7 [running]:"
	if s = Summarize(Link{Spans: []LinkedSpan{failing}}, false); s.Error != "panic: runtime error: index out of range …" {
		t.Fatalf("panic: %+v", s)
	}

	// Only log lines (devpeek run): no timing, but the error is kept.
	logs := Link{Logs: []LinkedLog{
		{Log: Log{Service: "api", Level: LevelInfo, Message: "GET /api/profile"}, Match: MatchRequest},
		{Log: Log{Service: "api", Level: LevelError, Message: "invalid date format\nstack…"}, Match: MatchTime},
	}}
	if s = Summarize(logs, false); s.HasServer() || s.Error != "invalid date format …" || s.ErrorSource != "log" || s.ErrorMatch != MatchTime || s.Service != "api" {
		t.Fatalf("log error: %+v", s)
	}

	// Work that merely ran at the same time isn't this request's timing.
	during := Link{Spans: []LinkedSpan{{Span: Span{Kind: KindServer, DurationMs: 50}, Match: MatchDuring}}}
	if s = Summarize(during, false); s != nil {
		t.Fatalf("during only: %+v", s)
	}
	if Summarize(Link{}, false) != nil {
		t.Fatal("empty link")
	}
	var none *Summary
	if none.HasServer() {
		t.Fatal("nil summary has no server")
	}
}
