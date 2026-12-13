package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/sourcemap"
	"github.com/dineshanjana/devpeek/internal/store"
)

type fakeBrowser struct{}

func (fakeBrowser) Status() BrowserStatus { return BrowserStatus{State: "connected"} }
func (fakeBrowser) OpenURL(context.Context, string) (string, error) {
	return "T1", nil
}

func newServer() *Server {
	cfg := config.Default()
	return &Server{
		St:       store.New(store.Limits{}),
		Redactor: redact.New(redact.Options{Headers: cfg.Redaction.Headers, JSONFields: cfg.Redaction.JSONFields, QueryParams: cfg.Redaction.QueryParams, JWTSummary: true}),
		Resolver: sourcemap.New(nil),
		Browser:  fakeBrowser{},
		Cfg:      cfg,
		Token:    "tok",
	}
}

func do(h http.Handler, method, path, host string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = host
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSecurityMiddleware(t *testing.T) {
	h := newServer().Handler()
	auth := map[string]string{"Authorization": "Bearer tok"}
	cases := []struct {
		name string
		host string
		hdr  map[string]string
		want int
	}{
		{"ok", "127.0.0.1:7331", auth, 200},
		{"localhost ok", "localhost:7331", auth, 200},
		{"no token", "127.0.0.1:7331", nil, 401},
		{"wrong token", "127.0.0.1:7331", map[string]string{"Authorization": "Bearer nope"}, 401},
		{"dns rebinding host", "evil.example:7331", auth, 403},
		{"browser origin", "127.0.0.1:7331", map[string]string{"Authorization": "Bearer tok", "Origin": "http://evil.example"}, 403},
		{"browser fetch metadata", "127.0.0.1:7331", map[string]string{"Authorization": "Bearer tok", "Sec-Fetch-Mode": "no-cors"}, 403},
	}
	for _, c := range cases {
		if rec := do(h, "GET", "/v1/status", c.host, c.hdr, ""); rec.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, rec.Code, c.want)
		}
	}
}

func TestDetailIsRedactedUnlessRevealed(t *testing.T) {
	s := newServer()
	id := s.St.Add(model.Request{
		Method: "PATCH", URL: "http://localhost:8080/api/profile?token=abc", State: model.StateFinished, Status: 500,
		RequestHeaders: model.Headers{"Authorization": "Bearer supersecretvalue123"},
		RequestBody:    model.Body{State: model.BodyCaptured, Text: `{"password":"hunter2"}`},
		ResponseBody:   model.Body{State: model.BodyEvicted, Reason: "gone"},
	})
	d, ok := s.Detail(context.Background(), id, DetailOptions{Bodies: true})
	if !ok {
		t.Fatal("not found")
	}
	raw, _ := json.Marshal(d)
	for _, leak := range []string{"supersecretvalue123", "hunter2", "token=abc"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("leaked %q", leak)
		}
	}
	if len(d.Redacted) < 3 || !d.UntrustedContent || len(d.Unavailable) != 1 || d.Unavailable[0].Field != "response.body" {
		t.Errorf("detail meta: redacted=%v unavailable=%v", d.Redacted, d.Unavailable)
	}
	d2, _ := s.Detail(context.Background(), id, DetailOptions{Bodies: true, Reveal: true})
	if !strings.Contains(d2.Item.RequestBody.Text, "hunter2") {
		t.Error("reveal should return raw values")
	}
}

func TestURLMatcher(t *testing.T) {
	cases := []struct {
		expr, url string
		want      bool
	}{
		{"/api/profile", "http://localhost:8080/api/profile", true},
		{"/API/PROFILE", "http://localhost:8080/api/profile", true},
		{"/api/users/:id", "http://localhost:8080/api/users/12", true},
		{"/api/users/:id", "http://localhost:8080/api/users/12?x=1", true},
		{"/api/users/:id", "http://localhost:8080/api/users/12/orders", false},
		{"*/api/users/*", "http://localhost:8080/api/users/12", true},
		{"http://localhost:8080/api/users/:id", "http://localhost:8080/api/users/7", true},
		{"", "http://anything", true},
	}
	for _, c := range cases {
		if got := URLMatcher(c.expr)(c.url); got != c.want {
			t.Errorf("URLMatcher(%q)(%q) = %v, want %v", c.expr, c.url, got, c.want)
		}
	}
}

func TestExpect(t *testing.T) {
	s := newServer()
	go func() {
		time.Sleep(50 * time.Millisecond)
		s.St.Add(model.Request{Method: "GET", URL: "http://localhost:8080/api/other", State: model.StateFinished, Status: 200, StartedAt: time.Now()})
		id := s.St.Add(model.Request{Method: "PATCH", URL: "http://localhost:8080/api/profile", State: model.StatePending, StartedAt: time.Now()})
		s.St.Update(id, func(r *model.Request) { r.State, r.Status = model.StateFinished, 500 })
	}()
	res, err := s.Expect(context.Background(), ExpectRequest{Method: "patch", URL: "/api/profile", Status: "2xx", TimeoutS: 5})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Matched || res.OK || !strings.Contains(res.Reason, "status was 500") {
		t.Errorf("want matched but not ok: %+v", res)
	}

	res, _ = s.Expect(context.Background(), ExpectRequest{URL: "/api/profile", Status: "5xx", IncludePast: "1m", TimeoutS: 1})
	if !res.Matched || !res.OK {
		t.Errorf("include_past should match the earlier request: %+v", res)
	}

	res, _ = s.Expect(context.Background(), ExpectRequest{URL: "/never", TimeoutS: 1})
	if !res.TimedOut || res.Matched {
		t.Errorf("want timeout: %+v", res)
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		":3000":           "http://localhost:3000",
		"localhost:5173/": "http://localhost:5173/",
		"https://x.dev":   "https://x.dev",
	} {
		if got := NormalizeURL(in); got != want {
			t.Errorf("%s → %s, want %s", in, got, want)
		}
	}
}
