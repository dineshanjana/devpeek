package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/model"
)

func ms(v float64) *float64 { return &v }

func TestBackendWatchLines(t *testing.T) {
	old := colorOn
	colorOn = false
	defer func() { colorOn = old }()
	at := time.Date(2026, 12, 14, 10, 2, 31, 0, time.Local)
	req := func(id uint64, method, url string, status int, total float64, b *backend.Summary) api.RequestSummary {
		return api.RequestSummary{ID: id, Time: at, Method: method, URL: url, Path: url[strings.Index(url[8:], "/")+8:], Status: status,
			State: model.StateFinished, DurationMs: total, Backend: b}
	}

	slow := req(42, "GET", "http://localhost:8080/api/transactions", 200, 1420, &backend.Summary{
		ServerMs: ms(1400), DBMs: ms(1050), Queries: 3, Match: backend.MatchExact,
		Slowest: &backend.Part{Kind: backend.KindDB, Label: "SELECT id, amount FROM transactions WHERE org_id = $1", DurationMs: 980},
	})
	got := strings.Join(backendWatchLines(&slow, false, 140), "\n")
	want := "10:02:31  #42    GET    200      1.42s   1.40s  1.05s · 3q    localhost:8080/api/transactions\n" +
		"          └─ slowest    980ms  SELECT id, amount FROM transactions WHERE org_id = $1"
	if got != want {
		t.Fatalf("slow request:\n%s\nwant:\n%s", got, want)
	}

	failed := req(43, "PATCH", "http://localhost:8080/api/profile", 500, 141, &backend.Summary{
		ServerMs: ms(120), DBMs: ms(8), Queries: 1, Error: "invalid date format, expected YYYY-MM-DD", ErrorSource: "server", Handler: "handlers.go:112 (main.update)",
	})
	lines := backendWatchLines(&failed, false, 140)
	if len(lines) != 2 || !strings.Contains(lines[0], "120ms") || !strings.Contains(lines[0], "8ms · 1q") ||
		lines[1] != "          └─ error     invalid date format, expected YYYY-MM-DD   handlers.go:112 (main.update)" {
		t.Fatalf("failed request:\n%s", strings.Join(lines, "\n"))
	}

	n1 := req(45, "GET", "http://localhost:8080/api/categories", 200, 310, &backend.Summary{
		ServerMs: ms(290), DBMs: ms(210), Queries: 25,
		Repeated: &backend.Repeat{Query: "SELECT * FROM categories WHERE id = $1", Count: 25, TotalMs: 210},
	})
	if lines = backendWatchLines(&n1, false, 140); len(lines) != 2 || lines[1] != "          └─ N+1       ×25 SELECT * FROM categories WHERE id = $1   210ms" {
		t.Fatalf("N+1:\n%s", strings.Join(lines, "\n"))
	}

	none := req(46, "POST", "http://localhost:8080/api/upload", 200, 95, nil)
	if lines = backendWatchLines(&none, false, 140); len(lines) != 1 || strings.Count(lines[0], "—") != 2 {
		t.Fatalf("no backend data:\n%s", strings.Join(lines, "\n"))
	}

	logOnly := req(47, "PATCH", "http://localhost:8080/api/profile", 500, 141, &backend.Summary{Error: "invalid date", ErrorSource: "log", ErrorMatch: backend.MatchTime})
	if lines = backendWatchLines(&logOnly, false, 140); len(lines) != 2 || lines[1] != "          └─ log ERROR invalid date  (logged during this request)" {
		t.Fatalf("log error:\n%s", strings.Join(lines, "\n"))
	}

	// --queries lists every part; a small slowest part isn't singled out.
	parts := req(48, "GET", "http://localhost:8080/api/transactions", 200, 1420, &backend.Summary{
		ServerMs: ms(1400), DBMs: ms(1000), Queries: 2,
		Parts: []backend.Part{
			{Kind: backend.KindDB, Label: "SELECT a", DurationMs: 980},
			{Kind: backend.KindInternal, Label: "build response", DurationMs: 320, Error: "boom"},
		},
	})
	lines = backendWatchLines(&parts, true, 140)
	if len(lines) != 3 || lines[1] != "          ├─ db         980ms  SELECT a" || lines[2] != "          └─ internal   320ms  build response  boom" {
		t.Fatalf("parts:\n%s", strings.Join(lines, "\n"))
	}
	loop := req(50, "GET", "http://localhost:8080/api/categories", 200, 70, &backend.Summary{ServerMs: ms(60), DBMs: ms(58), Queries: 13,
		Parts: append(append([]backend.Part(nil), make([]backend.Part, 12)...), backend.Part{Kind: backend.KindDB, Label: "SELECT count(*) FROM c", DurationMs: 2})})
	for i := 0; i < 12; i++ {
		loop.Backend.Parts[i] = backend.Part{Kind: backend.KindDB, Label: "SELECT * FROM c WHERE id = $1", DurationMs: 4.5}
	}
	lines = backendWatchLines(&loop, true, 140)
	if len(lines) != 3 || lines[1] != "          ├─ db          54ms  ×12 SELECT * FROM c WHERE id = $1" || !strings.Contains(lines[2], "SELECT count(*)") {
		t.Fatalf("repeated parts should collapse:\n%s", strings.Join(lines, "\n"))
	}
	quick := req(49, "GET", "http://localhost:8080/api/me", 200, 40, &backend.Summary{ServerMs: ms(31), DBMs: ms(22), Queries: 2,
		Slowest: &backend.Part{Kind: backend.KindDB, Label: "SELECT 1", DurationMs: 15}})
	if lines = backendWatchLines(&quick, false, 140); len(lines) != 1 {
		t.Fatalf("fast requests stay one line:\n%s", strings.Join(lines, "\n"))
	}

	var st watchStats
	for _, r := range []api.RequestSummary{slow, failed, n1, none, logOnly, parts, quick} {
		st.add(r)
	}
	sum := strings.Join(st.lines(), "\n")
	for _, w := range []string{
		"7 requests · 2 failed · backend linked: 5",
		"Slowest server:  GET /api/transactions",
		"1.40s (DB 1.05s)",
		"Most DB time:    GET /api/transactions",
		"3 queries · 1.05s",
		"N+1:             GET /api/categories",
		"×25 same query",
	} {
		if !strings.Contains(sum, w) {
			t.Errorf("summary misses %q:\n%s", w, sum)
		}
	}
}
