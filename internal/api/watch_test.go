package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/model"
)

func TestBackendSummaryInLists(t *testing.T) {
	s := newServer()
	s.Backend = backend.New(backend.Limits{})
	h := s.Handler()
	auth := map[string]string{"Authorization": "Bearer tok"}
	start := time.Now().Add(-time.Second)
	s.St.Add(model.Request{
		Method: "GET", URL: "http://localhost:8089/api/transactions", Host: "localhost:8089", Path: "/api/transactions",
		ResourceType: "fetch", State: model.StateFinished, Status: 500, StartedAt: start, DurationMs: 1420,
		ResponseHeaders: model.Headers{"x-devpeek-span": "sp1"},
	})
	s.St.Add(model.Request{Method: "GET", URL: "http://localhost:8089/app.js", Host: "localhost:8089", Path: "/app.js",
		ResourceType: "script", State: model.StateFinished, Status: 200, StartedAt: start, DurationMs: 5})
	s.Backend.AddSpans([]backend.Span{
		{ID: "sp1", TraceID: "tr1", Service: "api", Kind: backend.KindServer, Method: "GET", Host: "localhost:8089", Path: "/api/transactions",
			Status: 500, Start: start.Add(4 * time.Millisecond), DurationMs: 1400, Handler: "handlers.go:42 (main.list)", Error: "login failed password=hunter2"},
		{ID: "db1", TraceID: "tr1", ParentID: "sp1", Service: "api", Kind: backend.KindDB,
			Query: "SELECT * FROM users WHERE api_key = 'sk-live-123'", Start: start.Add(6 * time.Millisecond), DurationMs: 1050},
	})

	rec := do(h, "GET", "/v1/requests?backend=parts", "127.0.0.1:7331", auth, "")
	var res ListResponse[RequestSummary]
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || len(res.Items) != 2 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	b := res.Items[0].Backend
	if !b.HasServer() || *b.ServerMs != 1400 || *b.DBMs != 1050 || b.Queries != 1 || len(b.Parts) != 1 || b.Handler == "" || b.ErrorSource != "server" {
		t.Fatalf("backend summary: %+v", b)
	}
	if res.Items[1].Backend != nil {
		t.Fatal("scripts never reach the backend; no summary expected")
	}
	for _, leak := range []string{"hunter2", "sk-live-123"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("leaked %q: %s", leak, rec.Body)
		}
	}
	if len(res.Redacted) == 0 {
		t.Error("redactions should be listed")
	}
	if rec := do(h, "GET", "/v1/requests", "127.0.0.1:7331", auth, ""); strings.Contains(rec.Body.String(), `"backend"`) {
		t.Fatal("backend summaries only when asked for")
	}
}

// The live stream holds a request until its backend data arrives (up to
// "wait"), releases requests in order, and doesn't hold requests to hosts no
// instrumented backend serves.
func TestStreamWaitsForBackend(t *testing.T) {
	s := newServer()
	s.Backend = backend.New(backend.Limits{})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	// An earlier request tells Devpeek that localhost:8089 is instrumented.
	s.Backend.AddSpans([]backend.Span{{ID: "old", Service: "api", Kind: backend.KindServer, Method: "GET", Host: "localhost:8089",
		Path: "/api/warmup", Start: time.Now().Add(-time.Minute), DurationMs: 3}})

	req, _ := http.NewRequest("GET", srv.URL+"/v1/stream?backend=true&wait=3s", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := make(chan RequestSummary, 4)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if line, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var r RequestSummary
				if json.Unmarshal([]byte(line), &r) == nil && r.ID != 0 {
					events <- r
				}
			}
		}
	}()
	time.Sleep(100 * time.Millisecond) // let the stream subscribe

	t0 := time.Now()
	s.St.Add(model.Request{Method: "GET", URL: "http://localhost:8089/api/stats", Host: "localhost:8089", Path: "/api/stats",
		ResourceType: "fetch", State: model.StateFinished, Status: 200, StartedAt: t0.Add(-200 * time.Millisecond), DurationMs: 190,
		ResponseHeaders: model.Headers{"x-devpeek-span": "sp2"}})
	s.St.Add(model.Request{Method: "GET", URL: "https://cdn.example.com/x.json", Host: "cdn.example.com", Path: "/x.json",
		ResourceType: "fetch", State: model.StateFinished, Status: 200, StartedAt: t0.Add(-100 * time.Millisecond), DurationMs: 50})
	time.Sleep(300 * time.Millisecond)
	select {
	case r := <-events:
		t.Fatalf("#%d was sent before its backend data arrived", r.ID)
	default:
	}
	s.Backend.AddSpans([]backend.Span{{ID: "sp2", Service: "api", Kind: backend.KindServer, Method: "GET", Host: "localhost:8089",
		Path: "/api/stats", Status: 200, Start: t0.Add(-195 * time.Millisecond), DurationMs: 180}})

	first, second := <-events, <-events
	if elapsed := time.Since(t0); elapsed > 2*time.Second {
		t.Fatalf("released after %v; it should go as soon as the server span arrives", elapsed)
	}
	if first.Path != "/api/stats" || !first.Backend.HasServer() || *first.Backend.ServerMs != 180 {
		t.Fatalf("first: %+v %+v", first, first.Backend)
	}
	if second.Host != "cdn.example.com" || second.Backend != nil {
		t.Fatalf("second: %+v", second)
	}
}
