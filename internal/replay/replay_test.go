package replay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

func sample() model.Request {
	return model.Request{
		Method: "PATCH", URL: "http://localhost:8080/api/profile?x=1",
		RequestHeaders: model.Headers{
			"Content-Type": "application/json", "Cookie": "sid=abc", "Host": "localhost:8080",
			"Content-Length": "20", "Accept-Encoding": "gzip", "sec-ch-ua": `"Chromium";v="1"`, "Origin": "http://localhost:3000",
		},
		RequestBody: model.Body{State: model.BodyCaptured, Text: `{"dob":"10-12-1995"}`},
	}
}

func TestFromRequestDropsBrowserHeaders(t *testing.T) {
	s, err := FromRequest(sample())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range s.Headers {
		names = append(names, h.Name)
	}
	if got := strings.Join(names, ","); got != "Content-Type,Cookie,Origin" {
		t.Errorf("headers = %s", got)
	}
	if s.Body != `{"dob":"10-12-1995"}` {
		t.Errorf("body = %q", s.Body)
	}

	r := sample()
	r.RequestBody = model.Body{State: model.BodyTooLarge}
	if _, err := FromRequest(r); err == nil {
		t.Error("uncaptured body should be an error")
	}
}

func TestFormatParseRoundTrip(t *testing.T) {
	s, _ := FromRequest(sample())
	s.Body = "--B\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1\r\n--B--\r\n"
	got, err := Parse(Format(s))
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != s.Method || got.URL != s.URL || got.Body != s.Body || len(got.Headers) != len(s.Headers) {
		t.Errorf("round trip changed the request:\n%#v\n%#v", s, got)
	}
	// Edited in an editor that adds a BOM, comments and CRLF line endings.
	edited := "\ufeff# replay of #42\r\nPOST http://localhost:8080/api/profile\r\nContent-Type: application/json\r\n\r\n{\"dob\":\"1995-12-10\"}"
	got, err = Parse(edited)
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != "POST" || got.Get("content-type") != "application/json" || got.Body != `{"dob":"1995-12-10"}` {
		t.Errorf("parsed %#v", got)
	}
	for _, bad := range []string{"", "GET", "GET not a url", "GET http://x/\nbad header line"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}

func TestCurl(t *testing.T) {
	s, _ := FromRequest(sample())
	bash, _ := Curl(s, ShellBash)
	for _, want := range []string{"curl -X PATCH 'http://localhost:8080/api/profile?x=1'", "-H 'Cookie: sid=abc'", `--data-raw '{"dob":"10-12-1995"}'`, "--compressed"} {
		if !strings.Contains(bash, want) {
			t.Errorf("bash curl missing %q:\n%s", want, bash)
		}
	}
	s.Body = "it's\r\nmultiline"
	bash, _ = Curl(s, ShellBash)
	if !strings.Contains(bash, `--data-raw $'it\'s\r\nmultiline'`) {
		t.Errorf("bash multi-line quoting:\n%s", bash)
	}
	ps, _ := Curl(s, ShellPowerShell)
	if !strings.HasPrefix(ps, "curl.exe -X PATCH 'http") || !strings.Contains(ps, "--data-raw \"it's`r`nmultiline\"") {
		t.Errorf("powershell curl:\n%s", ps)
	}
	if _, err := Curl(s, ShellCmd); err == nil {
		t.Error("cmd can't do multi-line bodies")
	}
	s.Body = `{"a":"50%"}`
	cmd, _ := Curl(s, ShellCmd)
	if !strings.Contains(cmd, `--data-raw "{\"a\":\"50%%\"}"`) {
		t.Errorf("cmd curl:\n%s", cmd)
	}
	get, _ := Curl(Spec{Method: "GET", URL: "http://x/"}, ShellBash)
	if strings.Contains(get, "-X") {
		t.Errorf("GET should not need -X: %s", get)
	}
}

func TestSend(t *testing.T) {
	var gotCookie, gotBody, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie, gotMethod = r.Header.Get("Cookie"), r.Method
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	s := Spec{Method: "PATCH", URL: srv.URL + "/api", Headers: []Header{{"Cookie", "sid=abc"}}, Body: `{"x":1}`}
	res, err := Send(context.Background(), s, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != 201 || string(res.Body) != `{"ok":true}` || gotCookie != "sid=abc" || gotBody != `{"x":1}` || gotMethod != "PATCH" {
		t.Errorf("res=%+v cookie=%q body=%q method=%q", res, gotCookie, gotBody, gotMethod)
	}
	res, err = Send(context.Background(), Spec{Method: "GET", URL: srv.URL + "/redirect"}, 5*time.Second)
	if err != nil || res.Status != http.StatusFound {
		t.Errorf("redirects must not be followed: %+v %v", res, err)
	}
}
