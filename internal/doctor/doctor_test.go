package doctor

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

var t0 = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

type builder struct {
	reqs []model.Request
	id   uint64
}

func (b *builder) add(method, rawURL, typ string, status int, at, durMs float64, mod ...func(*model.Request)) *model.Request {
	b.id++
	u, _ := url.Parse(rawURL)
	r := model.Request{ID: b.id, TabID: "T", Method: method, URL: rawURL, Host: u.Host, Path: u.Path, Query: u.Query(),
		ResourceType: typ, Status: status, State: model.StateFinished, DurationMs: durMs,
		StartedAt: t0.Add(time.Duration(at * float64(time.Millisecond))), MIMEType: "application/json"}
	if status == 0 {
		r.State = model.StateFailed
	}
	for _, m := range mod {
		m(&r)
	}
	b.reqs = append(b.reqs, r)
	return &b.reqs[len(b.reqs)-1]
}

func find(rep Report, rule string) []Finding {
	var out []Finding
	for _, f := range rep.Findings {
		if f.Rule == rule {
			out = append(out, f)
		}
	}
	return out
}

func body(s string) func(*model.Request) {
	return func(r *model.Request) {
		r.ResponseBody = model.Body{State: model.BodyCaptured, Text: s, Size: int64(len(s))}
	}
}

func hdr(kv ...string) func(*model.Request) {
	return func(r *model.Request) {
		r.ResponseHeaders = model.Headers{}
		for i := 0; i+1 < len(kv); i += 2 {
			r.ResponseHeaders[kv[i]] = kv[i+1]
		}
	}
}

func TestReliabilityRules(t *testing.T) {
	var b builder
	b.add("GET", "http://localhost:3000/", "document", 200, 0, 50)
	b.add("GET", "http://localhost:8080/api/users", "fetch", 0, 10, 2, func(r *model.Request) {
		r.Failure = &model.Failure{ErrorText: "net::ERR_CONNECTION_REFUSED"}
	})
	b.add("GET", "http://localhost:8089/api/no-cors", "fetch", 0, 20, 3, func(r *model.Request) {
		r.Failure = &model.Failure{ErrorText: "net::ERR_FAILED", CORSError: "MissingAllowOriginHeader"}
		r.RequestHeaders = model.Headers{"Origin": "http://localhost:3000"}
	})
	b.add("PATCH", "http://localhost:8089/api/profile/12", "fetch", 500, 30, 230, body(`{"error":"invalid date format, expected YYYY-MM-DD"}`))
	b.add("PATCH", "http://localhost:8089/api/profile/13", "fetch", 200, 40, 30)
	b.add("GET", "http://localhost:8089/api/me", "fetch", 401, 50, 5)
	b.add("GET", "http://localhost:8089/api/canceled", "fetch", 0, 60, 1, func(r *model.Request) {
		r.Failure = &model.Failure{ErrorText: "net::ERR_ABORTED", Canceled: true}
	})
	rep := Run(b.reqs, Options{Now: func() time.Time { return t0 }, Console: []model.ConsoleEntry{
		{Source: "exception", Level: "error", Text: "TypeError: x is undefined\n    at f (app.js:1)", URL: "http://localhost:3000/app.js", Line: 1},
		{Source: "exception", Level: "error", Text: "TypeError: x is undefined\n    at f (app.js:1)"},
		{Source: "console", Level: "error", Text: "boom"},
	}})

	if f := find(rep, "unreachable-host"); len(f) != 1 || f[0].Severity != SevError || !strings.Contains(f[0].Title, "localhost:8080") {
		t.Errorf("unreachable = %+v", f)
	}
	if f := find(rep, "cors-failure"); len(f) != 1 || !strings.Contains(f[0].Hint, "Access-Control-Allow-Origin") ||
		!strings.Contains(f[0].Detail, "http://localhost:3000") {
		t.Errorf("cors = %+v", f)
	}
	fail := find(rep, "failing-endpoint")
	if len(fail) != 2 {
		t.Fatalf("failing = %+v", fail)
	}
	if fail[0].Severity != SevError || !strings.Contains(fail[0].Detail, "1 of 2 calls failed: 500 ×1") ||
		!strings.Contains(fail[0].Detail, "invalid date format") || fail[0].Endpoint != "PATCH localhost:8089 /api/profile/:id" {
		t.Errorf("500 endpoint = %+v", fail[0])
	}
	if fail[1].Severity != SevInfo { // 401
		t.Errorf("401 endpoint = %+v", fail[1])
	}
	if f := find(rep, "console-exceptions"); len(f) != 2 || f[0].Count != 2 || !strings.Contains(f[0].Detail, "app.js:1") {
		t.Errorf("console = %+v", f)
	}
	if rep.Findings[0].Severity != SevError || rep.Findings[len(rep.Findings)-1].Severity != SevInfo {
		t.Error("findings must be sorted by severity")
	}
	if len(rep.Notes) == 0 {
		t.Error("expected a local dev-server note")
	}
}

func TestPerformanceRules(t *testing.T) {
	var b builder
	b.add("GET", "http://localhost:3000/", "document", 200, 0, 50)
	// StrictMode-style pair, and a triple.
	b.add("GET", "http://localhost:8080/api/settings", "fetch", 200, 100, 20)
	b.add("GET", "http://localhost:8080/api/settings", "fetch", 200, 105, 20)
	for i := 0; i < 3; i++ {
		b.add("GET", "http://localhost:8080/api/feed", "fetch", 200, 200+float64(i), 20)
	}
	// N+1: 6 user lookups within 300ms.
	for i := 0; i < 6; i++ {
		b.add("GET", fmt.Sprintf("http://localhost:8080/api/users/%d", i+1), "fetch", 200, 1000+float64(i*50), 30)
	}
	// Slow endpoint, mostly server time.
	for i := 0; i < 3; i++ {
		b.add("GET", "http://localhost:8080/api/report", "xhr", 200, 5000+float64(i*3000), 2400, func(r *model.Request) {
			r.Timing = &model.Timing{WaitMs: 2300}
		})
	}
	// Waterfall: three sequential calls.
	b.add("GET", "http://localhost:8080/api/a", "fetch", 200, 20000, 200)
	b.add("GET", "http://localhost:8080/api/b", "fetch", 200, 20210, 200)
	b.add("GET", "http://localhost:8080/api/c", "fetch", 200, 20420, 200)
	// Large array response + uncompressed.
	items := "[" + strings.TrimSuffix(strings.Repeat(`{"id":1},`, 600), ",") + "]"
	b.add("GET", "http://localhost:8080/api/all", "fetch", 200, 30000, 50, body(items))
	big := strings.Repeat("x", 120<<10)
	b.add("GET", "http://localhost:8080/api/blob", "fetch", 200, 40000, 50, body(big))

	rep := Run(b.reqs, Options{Now: func() time.Time { return t0 }})
	dup := find(rep, "duplicate-requests")
	if len(dup) != 2 || dup[0].Severity != SevWarning || dup[0].Count != 2 || dup[1].Severity != SevInfo || dup[1].Count != 1 {
		t.Errorf("duplicates = %+v", dup)
	}
	if f := find(rep, "n-plus-one"); len(f) != 1 || f[0].Count != 6 || f[0].Endpoint != "GET localhost:8080 /api/users/:id" {
		t.Errorf("n+1 = %+v", f)
	}
	if f := find(rep, "slow-endpoint"); len(f) != 1 || !strings.Contains(f[0].Detail, "server time") {
		t.Errorf("slow = %+v", f)
	}
	if f := find(rep, "waterfall"); len(f) != 1 || f[0].Count != 3 || !strings.Contains(f[0].Detail, "/api/a → GET localhost:8080 /api/b") {
		t.Errorf("waterfall = %+v", f)
	}
	if f := find(rep, "large-response"); len(f) != 1 || !strings.Contains(f[0].Detail, "600 items") {
		t.Errorf("large = %+v", f)
	}
	if f := find(rep, "uncompressed-response"); len(f) != 1 || f[0].Severity != SevInfo {
		t.Errorf("uncompressed = %+v", f)
	}
}

func TestSecurityRules(t *testing.T) {
	var b builder
	b.add("GET", "https://app.example.com/", "document", 200, 0, 50, func(r *model.Request) {
		r.MIMEType = "text/html"
		r.ResponseHeaders = model.Headers{"X-Frame-Options": "DENY"}
	})
	b.add("GET", "https://api.example.com/v1/data?api_key=abc123&page=2", "fetch", 200, 10, 20)
	b.add("GET", "https://api.example.com/v1/me", "fetch", 200, 20, 20,
		hdr("Access-Control-Allow-Origin", "*", "Access-Control-Allow-Credentials", "true"),
		func(r *model.Request) {})
	b.add("POST", "https://api.example.com/v1/login", "fetch", 200, 30, 20,
		hdr("Set-Cookie", "session_id=abc; Path=/\ntheme=dark; Path=/; Secure"))
	b.add("GET", "http://cdn.other.net/lib.js", "script", 200, 40, 20)
	b.add("GET", "https://www.google-analytics.com/collect", "image", 200, 50, 20)

	rep := Run(b.reqs, Options{Now: func() time.Time { return t0 }, SensitiveQuery: []string{"api_key", "token"},
		RedactURL: func(s string) string { return s }})
	if f := find(rep, "token-in-url"); len(f) != 1 || f[0].Severity != SevError || !strings.Contains(f[0].Detail, "api_key") ||
		strings.Contains(f[0].Detail, "abc123") {
		t.Errorf("token-in-url = %+v", f)
	}
	if f := find(rep, "risky-cors"); len(f) != 1 || f[0].Severity != SevWarning {
		t.Errorf("risky-cors = %+v", f)
	}
	ck := find(rep, "insecure-cookie")
	if len(ck) != 1 || !strings.Contains(ck[0].Title, "session_id") || !strings.Contains(ck[0].Detail, "Secure") ||
		!strings.Contains(ck[0].Detail, "HttpOnly") || ck[0].Severity != SevWarning {
		t.Errorf("cookies = %+v", ck)
	}
	hs := find(rep, "missing-security-headers")
	if len(hs) != 1 || hs[0].Severity != SevWarning || !strings.Contains(hs[0].Detail, "Strict-Transport-Security") ||
		strings.Contains(hs[0].Detail, "clickjacking") {
		t.Errorf("headers = %+v", hs)
	}
	if f := find(rep, "mixed-content"); len(f) != 1 || !strings.Contains(f[0].Title, "cdn.other.net") {
		t.Errorf("mixed = %+v", f)
	}
	tp := find(rep, "third-party-hosts")
	if len(tp) != 1 || !strings.Contains(tp[0].Detail, "google-analytics") || strings.Contains(tp[0].Detail, "api.example.com") {
		t.Errorf("third-party = %+v", tp)
	}
}

func TestLocalDevDowngrades(t *testing.T) {
	var b builder
	b.add("GET", "http://localhost:3000/", "document", 200, 0, 50, func(r *model.Request) { r.MIMEType = "text/html" })
	b.add("POST", "http://localhost:3000/api/login", "fetch", 200, 10, 20, hdr("Set-Cookie", "sid=1; Path=/"))
	rep := Run(b.reqs, Options{Now: func() time.Time { return t0 }})
	for _, f := range rep.Findings {
		if f.Severity != SevInfo {
			t.Errorf("local dev finding should be info: %+v", f)
		}
	}
	if len(find(rep, "third-party-hosts")) != 0 {
		t.Error("localhost ports are not third parties")
	}
}

func TestEmpty(t *testing.T) {
	rep := Run(nil, Options{})
	if rep.Findings == nil || len(rep.Notes) == 0 || rep.BySeverity["error"] != 0 {
		t.Errorf("empty report = %+v", rep)
	}
}

func TestRender(t *testing.T) {
	rep := Report{GeneratedAt: t0, Requests: 3, BySeverity: map[string]int{"error": 1, "warning": 0, "info": 0},
		Findings: []Finding{{Rule: "failing-endpoint", Category: CatReliability, Severity: SevError,
			Title: "GET /api/<x> fails", Detail: "1 of 1 calls failed.", Hint: "Run `devpeek inspect 4`.", Requests: []uint64{4}}}}
	md := Markdown(rep)
	for _, want := range []string{"# Devpeek doctor report", "1 error, 0 warnings, 0 notes in 3 requests.", "### GET /api/<x> fails", "requests #4", "**Fix:** Run `devpeek inspect 4`."} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
	h := HTML(rep)
	for _, want := range []string{"GET /api/&lt;x&gt; fails", "<code>devpeek inspect 4</code>", `class="f error"`} {
		if !strings.Contains(h, want) {
			t.Errorf("html missing %q", want)
		}
	}
	for _, bad := range []string{"<script", "http://", "https://"} {
		if strings.Contains(h, bad) {
			t.Errorf("html must be self-contained, found %q", bad)
		}
	}
}
