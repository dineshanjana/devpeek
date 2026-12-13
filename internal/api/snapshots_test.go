package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/snapdiff"
	"github.com/dineshanjana/devpeek/internal/store"
)

func addProfile(s *Server, status int, at time.Time) uint64 {
	return s.St.Add(model.Request{Method: "PATCH", URL: "http://localhost:8080/api/profile", Host: "localhost:8080",
		ResourceType: "fetch", State: model.StateFinished, Status: status, StartedAt: at})
}

func TestSnapshotDiffAcrossDaemonRestart(t *testing.T) {
	dir := t.TempDir()
	auth := map[string]string{"Authorization": "Bearer tok"}
	t0 := time.Now().Add(-time.Minute)

	// First daemon run: a failing call, then the snapshot.
	s1 := newServer()
	s1.SnapshotDir, s1.StartedAt = dir, t0
	addProfile(s1, 500, t0.Add(time.Second))
	addProfile(s1, 500, t0.Add(2*time.Second))
	if rec := do(s1.Handler(), "POST", "/v1/snapshots", "127.0.0.1:7331", auth, `{"name":"before"}`); rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}

	// Same run: only requests after the snapshot count as "now".
	addProfile(s1, 200, time.Now())
	res := diffNow(t, s1)
	if res.AfterCount != 1 || res.Counts[string(snapdiff.Fixed)] != 1 {
		t.Fatalf("same run: after=%d counts=%v", res.AfterCount, res.Counts)
	}

	// Restarted daemon: IDs start at 1 again. A request made before the
	// snapshot was saved must not count as "after" because of its ID.
	s2 := newServer()
	s2.SnapshotDir, s2.StartedAt = dir, time.Now()
	s2.St = store.New(store.Limits{})
	addProfile(s2, 500, t0.Add(-time.Hour)) // older than the snapshot (e.g. replayed history)
	addProfile(s2, 500, time.Now())
	addProfile(s2, 500, time.Now())
	addProfile(s2, 200, time.Now())
	res = diffNow(t, s2)
	if res.AfterCount != 3 {
		t.Fatalf("after restart: compared %d requests, want 3 (time-based)", res.AfterCount)
	}
}

func diffNow(t *testing.T, s *Server) snapdiff.Result {
	t.Helper()
	req := httptest.NewRequest("GET", "/v1/diff?before=before", nil)
	res, code, err := s.Diff(req, "before", "")
	if err != nil {
		t.Fatalf("diff: %d %v", code, err)
	}
	b, _ := json.Marshal(res)
	var out snapdiff.Result
	_ = json.Unmarshal(b, &out)
	return out
}
