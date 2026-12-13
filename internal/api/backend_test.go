package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/model"
)

func TestIngestLinkAndRedact(t *testing.T) {
	s := newServer()
	s.Backend = backend.New(backend.Limits{})
	h := s.Handler()
	auth := map[string]string{"Authorization": "Bearer tok"}
	start := time.Now().Add(-time.Second)

	id := s.St.Add(model.Request{
		Method: "PATCH", URL: "http://localhost:8089/api/profile", Host: "localhost:8089", Path: "/api/profile",
		ResourceType: "fetch", State: model.StateFinished, Status: 500, StartedAt: start, DurationMs: 130,
		ResponseHeaders: model.Headers{"x-devpeek-span": "sp1"},
	})
	body, _ := json.Marshal(IngestRequest{
		Spans: []backend.Span{
			{ID: "sp1", TraceID: "tr1", Service: "demo-api", Kind: backend.KindServer, Method: "PATCH", Host: "localhost:8089", Path: "/api/profile",
				Status: 500, Start: start.Add(5 * time.Millisecond), DurationMs: 120, Handler: "main.go:58 (main.updateProfile)",
				ErrorBody: `{"error":"bad","password":"hunter2"}`, Source: "middleware"},
			{ID: "db1", TraceID: "tr1", ParentID: "sp1", Service: "demo-api", Kind: backend.KindDB, Query: "SELECT * FROM users WHERE id = $1", Start: start.Add(10 * time.Millisecond), DurationMs: 3},
		},
		Logs: []backend.Log{{Time: start.Add(50 * time.Millisecond), Service: "demo-api", Level: "error", Message: "login failed password=hunter2 token: abc123", SpanID: "sp1",
			Attrs: map[string]string{"api_key": "sk-live-123", "user": "12"}}},
	})
	if rec := do(h, "POST", "/v1/ingest", "127.0.0.1:7331", auth, string(body)); rec.Code != 200 {
		t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/v1/ingest", "127.0.0.1:7331", nil, string(body)); rec.Code != 401 {
		t.Fatalf("ingest without token: %d", rec.Code)
	}

	d, _ := s.Detail(context.Background(), id, DetailOptions{Backend: true, MaxBackendLogs: 10})
	if d.Backend == nil || d.Backend.ServedBy != "main.go:58 (main.updateProfile)" || len(d.Backend.Spans) != 1 || len(d.Backend.Spans[0].Children) != 1 {
		t.Fatalf("backend detail: %+v", d.Backend)
	}
	raw, _ := json.Marshal(d)
	for _, leak := range []string{"hunter2", "abc123", "sk-live-123"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("leaked %q in %s", leak, raw)
		}
	}
	if !strings.Contains(string(raw), `"user":"12"`) {
		t.Error("harmless attributes should stay")
	}

	rec := do(h, "GET", "/v1/requests/1/trace", "127.0.0.1:7331", auth, "")
	var tr TraceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil || rec.Code != 200 {
		t.Fatalf("trace: %d %s", rec.Code, rec.Body)
	}
	var kinds []string
	for _, it := range tr.Timeline {
		kinds = append(kinds, it.Kind)
	}
	if strings.Join(kinds, ",") != "browser,server,db,log" {
		t.Fatalf("timeline kinds %v", kinds)
	}

	rec = do(h, "GET", "/v1/backend/logs?level=error", "127.0.0.1:7331", auth, "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "hunter2") || !strings.Contains(rec.Body.String(), "login failed") {
		t.Fatalf("logs: %d %s", rec.Code, rec.Body)
	}

	rec = do(h, "GET", "/v1/status", "127.0.0.1:7331", auth, "")
	if !strings.Contains(rec.Body.String(), `"name":"demo-api"`) {
		t.Fatalf("status should list the backend: %s", rec.Body)
	}
	do(h, "POST", "/v1/reset", "127.0.0.1:7331", auth, "{}")
	if !s.Backend.Empty() {
		t.Fatal("reset should clear backend data")
	}
}

func TestOTLPHandler(t *testing.T) {
	s := newServer()
	s.Backend = backend.New(backend.Limits{})
	h := s.OTLPHandler()
	js := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"node-api"}}]},"scopeSpans":[{"spans":[{"traceId":"aa","spanId":"bb","name":"GET /x","kind":2,"startTimeUnixNano":"1765447200000000000","endTimeUnixNano":"1765447200001000000"}]}]}]}`
	if rec := do(h, "POST", "/v1/traces", "localhost:4318", map[string]string{"Content-Type": "application/json"}, js); rec.Code != 200 || rec.Body.String() != "{}" {
		t.Fatalf("traces: %d %s", rec.Code, rec.Body)
	}
	if n := len(s.Backend.Spans(backend.SpanFilter{})); n != 1 {
		t.Fatalf("stored %d spans", n)
	}
	if rec := do(h, "POST", "/v1/traces", "localhost:4318", map[string]string{"Content-Type": "application/json", "Origin": "http://evil.example"}, js); rec.Code != 403 {
		t.Fatalf("browser-originated OTLP must be refused, got %d", rec.Code)
	}
	if rec := do(h, "POST", "/v1/traces", "evil.example:4318", nil, js); rec.Code != 403 {
		t.Fatalf("non-loopback Host must be refused, got %d", rec.Code)
	}
	if rec := do(h, "POST", "/v1/metrics", "127.0.0.1:4318", map[string]string{"Content-Type": "application/x-protobuf"}, ""); rec.Code != 200 {
		t.Fatalf("metrics should be accepted and ignored, got %d", rec.Code)
	}
}
