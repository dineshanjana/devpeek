package redact

import (
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/model"
)

const testJWT = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdWQiOiJhcGkiLCJleHAiOjE3MDAwMDAwMDB9.c2lnbmF0dXJlLXNpZ25hdHVyZQ"

func newTest() *Redactor {
	d := config.Default()
	return New(Options{
		Headers: d.Redaction.Headers, JSONFields: d.Redaction.JSONFields, QueryParams: d.Redaction.QueryParams,
		JWTSummary: true, Now: func() time.Time { return time.Unix(1800000000, 0) },
	})
}

func TestAuthorizationJWTSummary(t *testing.T) {
	rep := &Report{}
	h := newTest().Headers(model.Headers{"Authorization": "Bearer " + testJWT}, "request.headers", rep)
	got := h["Authorization"]
	if strings.Contains(got, testJWT) || strings.Contains(got, "c2lnbmF0dXJl") {
		t.Fatalf("token leaked: %s", got)
	}
	for _, want := range []string{"Bearer ‹redacted JWT", "alg HS256", "aud api", "exp 2023-11-14T22:13:20Z", "EXPIRED"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if p := rep.Paths(); len(p) != 1 || p[0] != "request.headers.authorization" {
		t.Errorf("report = %v", p)
	}
}

func TestCookiesKeepNamesAndAttributes(t *testing.T) {
	r := newTest()
	h := r.Headers(model.Headers{
		"Cookie":     "session=s3cr3tvalue; theme=dark",
		"Set-Cookie": "session=newvalue; Path=/; HttpOnly; SameSite=Lax",
	}, "h", nil)
	if strings.Contains(h["Cookie"], "s3cr3t") || !strings.Contains(h["Cookie"], "session=‹redacted · 11 chars›") || !strings.Contains(h["Cookie"], "theme=") {
		t.Errorf("cookie = %s", h["Cookie"])
	}
	sc := h["Set-Cookie"]
	if strings.Contains(sc, "newvalue") || !strings.Contains(sc, "SameSite=Lax") || !strings.Contains(sc, "HttpOnly") {
		t.Errorf("set-cookie = %s", sc)
	}
}

func TestJSONBodyKeepsOrderAndRedactsFields(t *testing.T) {
	rep := &Report{}
	in := `{"display_name":"Sam","password":"hunter2","nested":{"access_token":"abc","n":5},"list":[{"token":"x"}],"dob":"10-12-1995"}`
	b := newTest().Body(model.Body{State: model.BodyCaptured, Text: in}, "request.body", rep)
	want := `{"display_name":"Sam","password":"‹redacted · 7 chars›","nested":{"access_token":"‹redacted · 3 chars›","n":5},"list":[{"token":"‹redacted · 1 chars›"}],"dob":"10-12-1995"}`
	if b.Text != want {
		t.Errorf("got  %s\nwant %s", b.Text, want)
	}
	paths := strings.Join(rep.Paths(), ",")
	for _, p := range []string{"request.body.password", "request.body.nested.access_token", "request.body.list[0].token"} {
		if !strings.Contains(paths, p) {
			t.Errorf("report missing %s: %s", p, paths)
		}
	}
}

func TestURLQueryAndPatterns(t *testing.T) {
	rep := &Report{}
	r := newTest()
	u := r.URL("http://localhost:8080/api/users?page=2&token=abc123&q=hi", "url", rep)
	if strings.Contains(u, "abc123") || !strings.Contains(u, "page=2") || !strings.Contains(u, "q=hi") {
		t.Errorf("url = %s", u)
	}
	txt := r.Text("key sk-ant-REDACTME0123456789abcdefghij and ghp_0123456789abcdefghijklmnopqrstuvwxyz and AKIAABCDEFGHIJKLMNOP", "x", rep)
	for _, leak := range []string{"REDACTME", "ghp_0123", "AKIAABCD"} {
		if strings.Contains(txt, leak) {
			t.Errorf("leaked %s: %s", leak, txt)
		}
	}
	body := r.Body(model.Body{State: model.BodyCaptured, Text: "grant_type=password&password=hunter2&username=sam"}, "request.body", rep)
	if strings.Contains(body.Text, "hunter2") || !strings.Contains(body.Text, "username=sam") {
		t.Errorf("form body = %s", body.Text)
	}
}

func TestRequestDoesNotMutateOriginal(t *testing.T) {
	orig := model.Request{
		URL:            "http://x/?token=secret",
		RequestHeaders: model.Headers{"Authorization": "Bearer " + testJWT},
		RequestBody:    model.Body{State: model.BodyCaptured, Text: `{"password":"p"}`},
	}
	_ = newTest().Request(orig, &Report{})
	if !strings.Contains(orig.RequestHeaders["Authorization"], testJWT) || !strings.Contains(orig.URL, "secret") {
		t.Fatal("redaction mutated the stored record")
	}
}

const multipartBody = "------WebKitFormBoundaryX1\r\n" +
	"Content-Disposition: form-data; name=\"1_$ACTION_REF_1\"\r\n\r\n\r\n" +
	"------WebKitFormBoundaryX1\r\n" +
	"Content-Disposition: form-data; name=\"_1_email\"\r\n\r\nasha@example.test\r\n" +
	"------WebKitFormBoundaryX1\r\n" +
	"Content-Disposition: form-data; name=\"_1_password\"\r\n\r\nhunter2-secret\r\n" +
	"------WebKitFormBoundaryX1\r\n" +
	"Content-Disposition: form-data; name=\"note\"\r\n\r\nline one\r\nline two " + testJWT + "\r\n" +
	"------WebKitFormBoundaryX1\r\n" +
	"Content-Disposition: form-data; name=\"file\"; filename=\"statement.pdf\"\r\nContent-Type: application/pdf\r\n\r\n%PDF-1.4\r\n" +
	"------WebKitFormBoundaryX1--\r\n"

func TestParseMultipart(t *testing.T) {
	parts, ok := ParseMultipart(multipartBody)
	if !ok || len(parts) != 5 {
		t.Fatalf("ok=%v parts=%+v", ok, parts)
	}
	if parts[1].Name != "_1_email" || parts[1].Value != "asha@example.test" {
		t.Errorf("email part = %+v", parts[1])
	}
	if parts[3].Value != "line one\r\nline two "+testJWT {
		t.Errorf("multi-line value = %q", parts[3].Value)
	}
	if parts[4].Filename != "statement.pdf" || parts[4].Value != "" {
		t.Errorf("file part = %+v", parts[4])
	}
	for _, s := range []string{"", "plain text", "a=1&b=2", `{"x":1}`, "--\r\nno parts here"} {
		if _, ok := ParseMultipart(s); ok {
			t.Errorf("ParseMultipart(%q) should fail", s)
		}
	}
}

func TestMultipartBodyRedaction(t *testing.T) {
	rep := &Report{}
	b := newTest().Body(model.Body{State: model.BodyCaptured, Text: multipartBody}, "request.body", rep)
	if strings.Contains(b.Text, "hunter2-secret") {
		t.Error("password value leaked")
	}
	if strings.Contains(b.Text, testJWT) {
		t.Error("JWT inside a field leaked")
	}
	if !strings.Contains(b.Text, "asha@example.test") || !strings.Contains(b.Text, "statement.pdf") {
		t.Error("non-secret fields should stay")
	}
	parts, ok := ParseMultipart(b.Text)
	if !ok || len(parts) != 5 || parts[2].Value != "‹redacted›" {
		t.Fatalf("redacted body no longer parses: %+v", parts)
	}
	got := strings.Join(rep.Paths(), ",")
	if !strings.Contains(got, "request.body._1_password") {
		t.Errorf("report = %s", got)
	}
}
