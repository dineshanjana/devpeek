package devpeek

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDaemon collects what clients send.
type fakeDaemon struct {
	mu    sync.Mutex
	spans []span
	logs  []logRecord
	auth  []string
}

func startFakeDaemon(t *testing.T) (*fakeDaemon, *httptest.Server) {
	t.Helper()
	d := &fakeDaemon{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Spans []span      `json:"spans"`
			Logs  []logRecord `json:"logs"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		d.mu.Lock()
		d.spans = append(d.spans, body.Spans...)
		d.logs = append(d.logs, body.Logs...)
		d.auth = append(d.auth, r.Header.Get("Authorization"))
		d.mu.Unlock()
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return d, srv
}

func updateProfile(w http.ResponseWriter, r *http.Request) {
	sp := StartSpan(r.Context(), KindDB, "update user")
	sp.SetQuery("UPDATE users SET dob = $1")
	sp.End(nil)
	slog.New(SlogHandler(slog.NewTextHandler(io.Discard, nil), WithClient(testClient))).ErrorContext(r.Context(), "invalid date", "dob", "10-12-1995")
	RecordError(r.Context(), errors.New("invalid date format"))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(500)
	w.Write([]byte(`{"error":"invalid date format, expected YYYY-MM-DD"}`))
}

var testClient *Client

func TestHandler(t *testing.T) {
	d, srv := startFakeDaemon(t)
	t.Setenv("DEVPEEK_ENDPOINT", srv.URL)
	t.Setenv("DEVPEEK_TOKEN", "tok")
	testClient = NewClient("demo-api")

	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/profile/{id}", updateProfile)
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]int
		m["x"] = 1 // nil map write: panics
	})
	h := Handler(mux, WithClient(testClient))

	req := httptest.NewRequest("PATCH", "http://localhost:8080/api/profile/12", strings.NewReader(`{}`))
	req.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	spanID := rec.Header().Get(SpanHeader)
	if rec.Code != 500 || len(spanID) != 16 {
		t.Fatalf("response %d, span header %q", rec.Code, spanID)
	}

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic should still reach net/http")
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://localhost:8080/boom", nil))
	}()

	testClient.Flush(context.Background())
	d.mu.Lock()
	defer d.mu.Unlock()
	byKind := map[string][]span{}
	for _, s := range d.spans {
		byKind[s.Kind] = append(byKind[s.Kind], s)
	}
	if len(byKind["server"]) != 2 || len(byKind["db"]) != 1 {
		t.Fatalf("spans: %+v", d.spans)
	}
	var srvSpan, panicSpan span
	for _, s := range byKind["server"] {
		if s.Path == "/boom" {
			panicSpan = s
		} else {
			srvSpan = s
		}
	}
	if srvSpan.ID != spanID || srvSpan.TraceID != "0af7651916cd43dd8448eb211c80319c" || srvSpan.ParentID != "b7ad6b7169203331" ||
		srvSpan.Status != 500 || srvSpan.Route != "PATCH /api/profile/{id}" || srvSpan.Host != "localhost:8080" ||
		srvSpan.Error != "invalid date format" || !strings.Contains(srvSpan.ErrorBody, "expected YYYY-MM-DD") ||
		srvSpan.Service != "demo-api" || srvSpan.Source != "middleware" {
		t.Fatalf("server span: %+v", srvSpan)
	}
	if !strings.Contains(srvSpan.Handler, "devpeek_test.go:") || !strings.Contains(srvSpan.Handler, "updateProfile") {
		t.Fatalf("handler location %q", srvSpan.Handler)
	}
	db := byKind["db"][0]
	if db.ParentID != spanID || db.TraceID != srvSpan.TraceID || db.Query == "" {
		t.Fatalf("db span: %+v", db)
	}
	if panicSpan.Status != 500 || !strings.HasPrefix(panicSpan.Error, "panic: assignment to entry in nil map") || panicSpan.Stack == "" {
		t.Fatalf("panic span: %+v", panicSpan)
	}
	if len(d.logs) != 1 || d.logs[0].SpanID != spanID || d.logs[0].Level != "error" || d.logs[0].Attrs["dob"] != "10-12-1995" {
		t.Fatalf("logs: %+v", d.logs)
	}
	for _, a := range d.auth {
		if a != "Bearer tok" {
			t.Fatalf("auth header %q", a)
		}
	}
}

func TestDaemonDiscoveryAndNoDaemon(t *testing.T) {
	d, srv := startFakeDaemon(t)
	home := t.TempDir()
	t.Setenv("DEVPEEK_HOME", home)
	t.Setenv("DEVPEEK_ENDPOINT", "")
	t.Setenv("DEVPEEK_TOKEN", "")

	c := NewClient("svc")
	c.addLog(logRecord{Message: "kept: no daemon yet"})
	c.Flush(context.Background()) // must not fail or block; the line is kept for a retry

	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	os.WriteFile(filepath.Join(home, "daemon.json"), []byte(`{"pid":1,"port":`+port+`,"token":"filetok"}`), 0o600)
	c.lastFind = c.lastFind.Add(-3e9) // allow an immediate lookup
	c.addLog(logRecord{Message: "delivered"})
	c.Flush(context.Background())
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.logs) != 2 || d.logs[0].Message != "kept: no daemon yet" || d.logs[1].Message != "delivered" || d.auth[0] != "Bearer filetok" {
		t.Fatalf("got logs %+v auth %v", d.logs, d.auth)
	}
}

func TestDisabled(t *testing.T) {
	t.Setenv("DEVPEEK_DISABLE", "1")
	c := NewClient("x")
	c.addSpan(span{ID: "a"})
	if len(c.spans) != 0 {
		t.Fatal("disabled client must not queue")
	}
}

func TestTransportPropagates(t *testing.T) {
	var got string
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("traceparent") }))
	defer down.Close()
	t.Setenv("DEVPEEK_DISABLE", "1")
	c := NewClient("x")
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), "GET", down.URL, nil)
		resp, err := (&http.Client{Transport: Transport(nil)}).Do(req)
		if err == nil {
			resp.Body.Close()
		}
	}), WithClient(c))
	in := httptest.NewRequest("GET", "/", nil)
	in.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	h.ServeHTTP(httptest.NewRecorder(), in)
	if !strings.HasPrefix(got, "00-0af7651916cd43dd8448eb211c80319c-") {
		t.Fatalf("downstream traceparent %q", got)
	}
}

// A daemon restart while the app runs under `devpeek run`: the env token is
// stale, so the client must fall back to the new daemon.json.
func TestDaemonRestartWithStaleEnvToken(t *testing.T) {
	var mu sync.Mutex
	up := false
	var got []span
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !up {
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			conn.Close()
			return
		}
		if r.Header.Get("Authorization") != "Bearer new" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body struct {
			Spans []span `json:"spans"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body.Spans...)
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	t.Setenv("DEVPEEK_HOME", home)
	t.Setenv("DEVPEEK_ENDPOINT", srv.URL)
	t.Setenv("DEVPEEK_TOKEN", "old")

	c := NewClient("svc")
	c.addSpan(span{ID: "sent-while-down"})
	c.Flush(context.Background())

	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	os.WriteFile(filepath.Join(home, "daemon.json"), []byte(`{"pid":1,"port":`+port+`,"token":"new"}`), 0o600)
	mu.Lock()
	up = true
	mu.Unlock()
	time.Sleep(10 * time.Millisecond)
	for i := 0; i < 3; i++ {
		c.addSpan(span{ID: fmt.Sprintf("after-%d", i)})
		c.Flush(context.Background())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 4 || got[0].ID != "sent-while-down" {
		t.Fatalf("delivered %d spans after the restart, want 4 (oldest first): %+v", len(got), got)
	}
}

func TestRequeueDropsOldItems(t *testing.T) {
	c := &Client{wake: make(chan struct{}, 1)}
	c.requeue([]span{{ID: "old", Start: time.Now().Add(-2 * time.Minute)}, {ID: "new", Start: time.Now()}},
		[]logRecord{{Message: "old", Time: time.Now().Add(-2 * time.Minute)}})
	if len(c.spans) != 1 || c.spans[0].ID != "new" || len(c.logs) != 0 {
		t.Fatalf("spans %+v logs %+v", c.spans, c.logs)
	}
}
