package mock

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

func rec(id uint64, method, raw string, status int, body string) model.Request {
	u, _ := url.Parse(raw)
	return model.Request{
		ID: id, Method: method, URL: raw, Host: u.Host, Path: u.Path, ResourceType: "fetch", Status: status,
		State: model.StateFinished, ResponseHeaders: model.Headers{"Content-Type": "application/json"},
		ResponseBody: model.Body{State: model.BodyCaptured, Text: body},
	}
}

func traffic() []model.Request {
	gql := rec(7, "POST", "http://localhost:8089/graphql", 200, `{"data":{"me":{"id":1}}}`)
	gql.RequestBody = model.Body{State: model.BodyCaptured, Text: `{"operationName":"Me","query":"{me{id}}"}`}
	gql2 := rec(8, "POST", "http://localhost:8089/graphql", 200, `{"data":{"teams":[]}}`)
	gql2.RequestBody = model.Body{State: model.BodyCaptured, Text: `{"operationName":"Teams","query":"{teams{id}}"}`}
	return []model.Request{
		rec(1, "GET", "http://localhost:8089/api/users/12", 200, `{"id":12,"name":"Sam"}`),
		rec(2, "GET", "http://localhost:8089/api/users/13", 200, `{"id":13,"name":"Alex"}`),
		rec(3, "PATCH", "http://localhost:8089/api/profile", 500, `{"error":"invalid date"}`),
		rec(4, "PATCH", "http://localhost:8089/api/profile", 200, `{"ok":true}`),
		rec(5, "GET", "http://localhost:8089/api/users?page=2", 200, `[{"id":14}]`),
		rec(6, "GET", "http://localhost:8089/api/users?page=1", 200, `[{"id":12}]`),
		gql, gql2,
	}
}

func do(t *testing.T, h http.Handler, method, target, body string, hdr map[string]string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Result()
}

func text(r *http.Response) string { b, _ := io.ReadAll(r.Body); return string(b) }

func TestServesRecordedResponses(t *testing.T) {
	var log bytes.Buffer
	s := New(traffic(), Options{Log: &log})
	if r := do(t, s, "GET", "/api/users/13", "", nil); r.StatusCode != 200 || !strings.Contains(text(r), `"Alex"`) {
		t.Fatalf("exact path: %d", r.StatusCode)
	}
	// Unseen ID: newest response for the pattern.
	if r := do(t, s, "GET", "/api/users/99", "", nil); r.StatusCode != 200 || !strings.Contains(text(r), `"Alex"`) {
		t.Fatalf("pattern fallback: %d", r.StatusCode)
	}
	// Query match.
	if r := do(t, s, "GET", "/api/users?page=2", "", nil); !strings.Contains(text(r), `14`) {
		t.Fatal("query not matched")
	}
	// Success preferred over a captured 500.
	if r := do(t, s, "PATCH", "/api/profile", `{}`, nil); r.StatusCode != 200 || r.Header.Get("X-Devpeek-Mock") != "request #4" {
		t.Fatalf("profile: %d %s", r.StatusCode, r.Header.Get("X-Devpeek-Mock"))
	}
	// GraphQL by operationName.
	if r := do(t, s, "POST", "/graphql", `{"operationName":"Me"}`, nil); !strings.Contains(text(r), `"me"`) {
		t.Fatal("graphql operation not matched")
	}
	r := do(t, s, "GET", "/api/nope", "", nil)
	var nf map[string]any
	_ = json.NewDecoder(r.Body).Decode(&nf)
	if r.StatusCode != 404 || !strings.Contains(nf["error"].(string), "GET /api/nope") {
		t.Fatalf("404: %d %v", r.StatusCode, nf)
	}
	if !strings.Contains(log.String(), "GET /api/users/13 → 200  (#2)") {
		t.Errorf("log: %s", log.String())
	}
}

func TestCORS(t *testing.T) {
	s := New(traffic(), Options{})
	r := do(t, s, "OPTIONS", "/api/profile", "", map[string]string{
		"Origin": "http://localhost:3000", "Access-Control-Request-Method": "PATCH", "Access-Control-Request-Headers": "authorization,content-type"})
	if r.StatusCode != 204 || r.Header.Get("Access-Control-Allow-Origin") != "http://localhost:3000" ||
		r.Header.Get("Access-Control-Allow-Headers") != "authorization,content-type" || r.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("preflight: %d %v", r.StatusCode, r.Header)
	}
}

func TestForceAndFailRateAndLatency(t *testing.T) {
	s := New(traffic(), Options{Force: map[string]int{"PATCH /api/profile": 500, "GET /api/users/{userId}": 503}})
	if r := do(t, s, "PATCH", "/api/profile", "", nil); r.StatusCode != 500 || r.Header.Get("X-Devpeek-Mock") != "request #3" {
		t.Fatalf("forced recorded 500: %d", r.StatusCode)
	}
	if r := do(t, s, "GET", "/api/users/12", "", nil); r.StatusCode != 503 || !strings.Contains(text(r), "forced") {
		t.Fatalf("forced synthetic 503: %d", r.StatusCode)
	}
	n := 0
	s = New(traffic(), Options{FailRate: 0.5, Rand: func() float64 { n++; return []float64{0.1, 0.9}[n%2] }})
	codes := []int{do(t, s, "GET", "/api/users/12", "", nil).StatusCode, do(t, s, "GET", "/api/users/12", "", nil).StatusCode}
	if codes[0] == codes[1] {
		t.Fatalf("fail rate not applied: %v", codes)
	}
	s = New(traffic(), Options{Latency: 30 * time.Millisecond})
	start := time.Now()
	do(t, s, "GET", "/api/users/12", "", nil)
	if time.Since(start) < 30*time.Millisecond {
		t.Fatal("latency not applied")
	}
	if len(s.Routes()) != 4 {
		t.Fatalf("routes: %+v", s.Routes())
	}
}
