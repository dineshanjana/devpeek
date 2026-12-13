package correlate

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/cdp"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/store"
)

// replay feeds a recorded CDP event stream (testdata/cdp/*.jsonl) through a
// correlator. Contributors can reproduce capture bugs by adding a fixture.
func replay(t *testing.T, name string) (*store.Store, []BodyJob, *Correlator) {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "testdata", "cdp", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st := store.New(store.Limits{})
	var jobs []BodyJob
	c := New(st, Options{
		IgnoreURLs:   []string{"*/@vite/*"},
		BodyTypes:    []string{"fetch", "xhr", "document"},
		MaxBodyBytes: 1024,
		TabOf: func(s string) string {
			return map[string]string{"S1": "T1", "S2": "T1"}[s]
		},
		RequestBody: func(j BodyJob) { jobs = append(jobs, j) },
	})
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var line struct {
			SessionID string          `json:"sessionId"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("bad fixture line: %v", err)
		}
		c.Handle(cdp.Event{SessionID: line.SessionID, Method: line.Method, Params: line.Params})
	}
	return st, jobs, c
}

func byURL(t *testing.T, st *store.Store, sub string) model.Request {
	t.Helper()
	items, _ := st.Query(store.Filter{URL: sub})
	if len(items) != 1 {
		t.Fatalf("expected 1 request matching %q, got %d", sub, len(items))
	}
	return items[0]
}

func TestReplayBasic(t *testing.T) {
	st, jobs, c := replay(t, "basic.jsonl")

	if got := st.Stats().Requests; got != 7 {
		t.Fatalf("want 7 records (HMR ignored), got %d", got)
	}
	if c.InFlight() != 0 {
		t.Errorf("want nothing in flight, got %d", c.InFlight())
	}

	users := byURL(t, st, "/api/users")
	if users.State != model.StateFinished || users.Status != 200 || users.ResourceType != "fetch" {
		t.Errorf("users: %+v", users)
	}
	if users.DurationMs != 42 {
		t.Errorf("users duration = %v, want 42", users.DurationMs)
	}
	if users.Timing == nil || users.Timing.WaitMs != 36.5 || users.Timing.DNSMs != -1 {
		t.Errorf("users timing = %+v", users.Timing)
	}
	if users.Query["page"][0] != "2" || users.Host != "localhost:8080" || users.Path != "/api/users" {
		t.Errorf("users url parts: host=%s path=%s query=%v", users.Host, users.Path, users.Query)
	}
	if users.StartedAt.Unix() != 1765400000 {
		t.Errorf("wall time = %v", users.StartedAt)
	}
	if in := users.Initiator; in == nil || len(in.Stack) != 3 || in.Stack[1].Line != 58 || in.Stack[2].Async != "await" {
		t.Errorf("initiator = %+v", users.Initiator)
	}

	profile := byURL(t, st, "/api/profile")
	if profile.Status != 500 || profile.State != model.StateFinished {
		t.Errorf("profile status/state = %d/%s", profile.Status, profile.State)
	}
	if !strings.HasPrefix(profile.RequestHeaders["Authorization"], "Bearer eyJ") {
		t.Errorf("extra-info request headers not merged: %v", profile.RequestHeaders)
	}
	if !strings.Contains(profile.ResponseHeaders["set-cookie"], "SameSite") {
		t.Errorf("extra-info response headers not applied: %v", profile.ResponseHeaders)
	}
	if profile.RequestBody.State != model.BodyCaptured || !strings.Contains(profile.RequestBody.Text, "10-12-1995") {
		t.Errorf("request body = %+v", profile.RequestBody)
	}
	if profile.ResponseBody.State != model.BodyPending {
		t.Errorf("response body should be pending a fetch, got %s", profile.ResponseBody.State)
	}

	doc := byURL(t, st, "/new")
	if len(doc.Redirects) != 1 || doc.Redirects[0].Status != 302 || doc.Redirects[0].Location != "/new" ||
		!strings.HasSuffix(doc.Redirects[0].URL, "/old") || doc.Status != 200 {
		t.Errorf("redirect chain = %+v status=%d", doc.Redirects, doc.Status)
	}

	cors := byURL(t, st, "api.example.test")
	if cors.State != model.StateFailed || cors.Failure == nil || cors.Failure.CORSError != "MissingAllowOriginHeader" {
		t.Errorf("cors = %+v", cors.Failure)
	}
	slow := byURL(t, st, "/api/slow")
	if !slow.IsCanceled() {
		t.Errorf("slow should be canceled: %+v", slow.Failure)
	}
	img := byURL(t, st, "logo.png")
	if img.ResponseBody.State != model.BodySkippedPolicy {
		t.Errorf("image body state = %s", img.ResponseBody.State)
	}
	if img.Initiator == nil || img.Initiator.Line != 12 {
		t.Errorf("parser initiator = %+v", img.Initiator)
	}
	upload := byURL(t, st, "/api/upload")
	if upload.TabID != "T1" || upload.RequestBody.State != model.BodyPending {
		t.Errorf("upload tab=%s body=%s", upload.TabID, upload.RequestBody.State)
	}

	// Body jobs: users, profile, document, upload (response) + upload (request body).
	kinds := map[string]int{}
	for _, j := range jobs {
		kinds[string(j.Kind)]++
	}
	if kinds["response"] != 4 || kinds["request"] != 1 {
		t.Errorf("body jobs = %v (%+v)", kinds, jobs)
	}

	errs, _ := st.Query(store.Filter{OnlyErrors: true})
	if len(errs) != 2 { // profile 500 + CORS; canceled excluded
		t.Errorf("errors = %d", len(errs))
	}
}

func TestSessionClosedAndSweep(t *testing.T) {
	st := store.New(store.Limits{})
	now := time.Unix(1000, 0)
	c := New(st, Options{Now: func() time.Time { return now }, BodyTypes: []string{"fetch"}})
	send := func(method string, p any) {
		b, _ := json.Marshal(p)
		c.Handle(cdp.Event{SessionID: "S", Method: method, Params: b})
	}
	send("Network.requestWillBeSent", map[string]any{"requestId": "a", "request": map[string]any{"url": "http://x/a", "method": "GET"}, "timestamp": 1, "type": "Fetch"})
	send("Network.requestWillBeSent", map[string]any{"requestId": "b", "request": map[string]any{"url": "http://x/b", "method": "GET"}, "timestamp": 1, "type": "Fetch"})
	send("Network.responseReceived", map[string]any{"requestId": "b", "timestamp": 1.1, "response": map[string]any{"status": 200}})

	now = now.Add(6 * time.Minute)
	c.Sweep()
	a, _ := st.Get(1)
	b, _ := st.Get(2)
	if a.State != model.StateFailed || !strings.Contains(a.Failure.ErrorText, "stalled") {
		t.Errorf("a = %s %+v", a.State, a.Failure)
	}
	if b.State != model.StateResponded || b.ResponseBody.State != model.BodyNotAvailable {
		t.Errorf("streaming b = %s %s", b.State, b.ResponseBody.State)
	}

	send("Network.requestWillBeSent", map[string]any{"requestId": "c", "request": map[string]any{"url": "http://x/c", "method": "GET"}, "timestamp": 2, "type": "Fetch"})
	c.SessionClosed("S")
	cr, _ := st.Get(3)
	if cr.State != model.StateFailed || !cr.IsCanceled() {
		t.Errorf("c after tab close = %s %+v", cr.State, cr.Failure)
	}
}

func TestTruncateUTF8(t *testing.T) {
	s, cut := TruncateUTF8("héllo", 2) // 'é' is 2 bytes starting at index 1
	if s != "h" || !cut {
		t.Errorf("got %q %v", s, cut)
	}
	if s, cut := TruncateUTF8("abc", 10); s != "abc" || cut {
		t.Errorf("got %q %v", s, cut)
	}
}

func TestPreflightFinishesOnResponse(t *testing.T) {
	st := store.New(store.Limits{})
	c := New(st, Options{BodyTypes: []string{"fetch"}})
	send := func(method string, p any) {
		b, _ := json.Marshal(p)
		c.Handle(cdp.Event{SessionID: "S", Method: method, Params: b})
	}
	send("Network.requestWillBeSent", map[string]any{"requestId": "p", "timestamp": 5.0, "type": "Other",
		"initiator": map[string]any{"type": "preflight"},
		"request":   map[string]any{"url": "http://localhost:8089/api/users", "method": "OPTIONS"}})
	send("Network.responseReceived", map[string]any{"requestId": "p", "timestamp": 5.004, "response": map[string]any{"status": 204}})
	r, _ := st.Get(1)
	if r.ResourceType != "preflight" || r.State != model.StateFinished || r.DurationMs != 4 || c.InFlight() != 0 {
		t.Errorf("preflight = type %s state %s dur %v inflight %d", r.ResourceType, r.State, r.DurationMs, c.InFlight())
	}
}
