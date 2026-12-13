package history

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/store"
)

func req(id uint64, typ, path string, status int, body string) model.Request {
	return model.Request{ID: id, Method: "POST", URL: "http://localhost:8080" + path, Host: "localhost:8080", Path: path,
		ResourceType: typ, Status: status, State: model.StateFinished, StartedAt: time.Now(),
		RequestHeaders: model.Headers{"Authorization": "Bearer abc.def.ghi", "Content-Type": "application/json"},
		RequestBody:    model.Body{State: model.BodyCaptured, Text: body}}
}

func TestRecorderRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := store.New(store.Limits{MaxRequests: 100, MaxBytes: 1 << 20, MaxConsole: 10})
	rd := redact.New(redact.Options{Headers: []string{"authorization"}, JSONFields: []string{"password"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec, err := Start(ctx, Options{Dir: dir, Tool: "test"}, st, rd, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	st.Add(req(0, "fetch", "/api/login", 401, `{"user":"sam","password":"hunter2"}`))
	st.Add(req(0, "script", "/app.js", 200, ""))     // static success: skipped
	st.Add(req(0, "image", "/missing.png", 404, "")) // static failure: kept
	st.AddAction(model.Action{TabID: "T", Time: time.Now(), Type: "click", Target: `button "Log in"`})

	all, _ := List(dir)
	if len(all) != 1 || !all[0].Active {
		t.Fatalf("sessions = %+v", all)
	}
	rec.Close()
	rec.Close() // twice is fine

	reqs, err := Requests(dir, rec.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 {
		t.Fatalf("recorded %d requests, want 2", len(reqs))
	}
	if strings.Contains(reqs[0].RequestBody.Text, "hunter2") || strings.Contains(reqs[0].RequestHeaders["Authorization"], "abc.def") {
		t.Errorf("secrets written to disk: %+v", reqs[0])
	}
	all, _ = List(dir)
	s := all[0]
	if s.Active || s.Requests != 2 || s.Errors != 2 || s.Actions != 1 || len(s.Hosts) != 1 {
		t.Errorf("summary = %+v", s)
	}

	if err := Rename(dir, s.ID, "login bug"); err != nil {
		t.Fatal(err)
	}
	if got, err := Resolve(dir, "LOGIN BUG"); err != nil || got.ID != s.ID {
		t.Errorf("Resolve by name: %v", err)
	}
	if got, err := Resolve(dir, "last"); err != nil || got.ID != s.ID {
		t.Errorf("Resolve last: %v", err)
	}
	hits, err := Search(dir, SearchOptions{Text: "SAM"})
	if err != nil || len(hits) != 1 || hits[0].Where != "request body" {
		t.Errorf("Search: %v %+v", err, hits)
	}
	if hits, _ := Search(dir, SearchOptions{Status: "4xx"}); len(hits) != 2 {
		t.Errorf("status search: %d", len(hits))
	}
	if err := Remove(dir, s); err != nil {
		t.Fatal(err)
	}
	if all, _ := List(dir); len(all) != 0 {
		t.Error("Remove left the session")
	}
}

func TestReadTruncatedFile(t *testing.T) {
	dir := t.TempDir()
	st := store.New(store.Limits{MaxRequests: 100, MaxBytes: 1 << 20, MaxConsole: 10})
	rec, err := Start(context.Background(), Options{Dir: dir}, st, redact.New(redact.Options{}), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	st.Add(req(0, "fetch", "/a", 500, ""))
	time.Sleep(50 * time.Millisecond) // the recorder receives the event
	rec.tick(true)                    // flushed, but the gzip stream is never closed (a crash)
	reqs, err := Requests(dir, rec.ID())
	if err != nil || len(reqs) != 1 {
		t.Errorf("truncated file: %v, %d requests", err, len(reqs))
	}
	rec.Close()
}

func TestPrune(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"20260101-100000", "20261201-100000"} {
		os.WriteFile(dataPath(dir, id), make([]byte, 1000), 0o600)
		old := time.Now().Add(-60 * 24 * time.Hour)
		if id == "20261201-100000" {
			old = time.Now()
		}
		os.Chtimes(dataPath(dir, id), old, old)
	}
	removed, err := Prune(dir, 30*24*time.Hour, 0)
	if err != nil || len(removed) != 1 || removed[0] != "20260101-100000" {
		t.Errorf("by age: %v %v", removed, err)
	}
	removed, _ = Prune(dir, 0, 500)
	if len(removed) != 1 {
		t.Errorf("by size: %v", removed)
	}
}
