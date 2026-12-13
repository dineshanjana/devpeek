package contract

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/model"
)

var nid uint64

func post(method, raw, body string, status int, resp string) model.Request {
	nid++
	u, _ := url.Parse(raw)
	r := model.Request{ID: nid, Method: method, URL: raw, Host: u.Host, Path: u.Path, ResourceType: "fetch",
		Status: status, State: model.StateFinished,
		RequestHeaders:  model.Headers{"Content-Type": "application/json"},
		ResponseHeaders: model.Headers{"Content-Type": "application/json"}}
	if body != "" {
		r.RequestBody = model.Body{State: model.BodyCaptured, Text: body}
	}
	if resp != "" {
		r.ResponseBody = model.Body{State: model.BodyCaptured, Text: resp}
	}
	return r
}

func goTraffic() []model.Request {
	return []model.Request{
		post("PATCH", "http://localhost:8089/api/profile", `{"display_name":"Sam","dob":"10-12-1995"}`, 500, `{}`),
		post("POST", "http://localhost:8089/api/invites", `{"email":"a@b.test","role":"admin","team_id":"7","sendEmail":true,"org_id":3}`, 400, `{}`),
		post("POST", "http://localhost:8089/api/events", `{"name":"x","at":"2026-01-02","extra":1}`, 400, `{}`),
		post("POST", "http://localhost:8089/v2/orders", `{"items":[{"sku":"A","qty":1.5}],"Note":"x"}`, 400, `{}`),
		post("POST", "http://localhost:8089/v3/notes/5", `{"text":"hi","pinned":null}`, 200, `{}`),
		post("PUT", "http://localhost:8089/v4/tags", `["a", 3]`, 200, `{}`),
		post("POST", "http://localhost:8089/api/nowhere", `{"a":1}`, 404, `{}`),
	}
}

func find(rep *Report, endpoint, code, field string) *Finding {
	for i := range rep.Findings {
		f := &rep.Findings[i]
		if f.Endpoint == endpoint && f.Code == code && f.Field == field {
			return f
		}
	}
	return nil
}

func dump(rep *Report) string {
	var b strings.Builder
	for _, c := range rep.Checked {
		b.WriteString("checked " + c.Endpoint + " | " + c.Against + " | " + c.Handler + " | " + c.Note + "\n")
	}
	for _, f := range rep.Findings {
		b.WriteString(f.Severity + " " + f.Endpoint + " " + f.Field + " " + f.Code + ": " + f.Message + " [" + f.Location + "] " + f.Suggestion + "\n")
	}
	return b.String()
}

func TestRoutesFound(t *testing.T) {
	idx, err := ScanGo("testdata/backend")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range idx.Routes {
		got = append(got, r.Label())
	}
	all := strings.Join(got, ", ")
	for _, want := range []string{"PATCH /api/profile", "POST /api/invites", "POST /v2/orders", "POST /v3/notes/{id}", "PUT /v4/tags"} {
		if !strings.Contains(all, want) {
			t.Errorf("route %s not found in %s", want, all)
		}
	}
	if r := idx.MatchRoute("POST", "/v3/notes/77"); r == nil || r.Path != "/v3/notes/{id}" {
		t.Errorf("match = %+v", r)
	}
}

func TestCheckGo(t *testing.T) {
	idx, err := ScanGo("testdata/backend")
	if err != nil {
		t.Fatal(err)
	}
	rep := CheckGo(idx, goTraffic(), GoOptions{})
	d := dump(rep)

	if f := find(rep, "POST /api/invites", CodeTypeMismatch, "team_id"); f == nil || f.Severity != SevError || !strings.Contains(f.Location, "handlers/handlers.go:") || f.Got != `"7"` {
		t.Errorf("team_id mismatch: %+v\n%s", f, d)
	}
	if f := find(rep, "POST /api/invites", CodeUnknownField, "sendEmail"); f == nil || f.Severity != SevError || !strings.HasPrefix(f.Suggestion, "send_email") {
		t.Errorf("sendEmail: %+v\n%s", f, d)
	}
	if f := find(rep, "POST /api/invites", CodeUnknownField, "org_id"); f != nil {
		t.Errorf("embedded field org_id reported unknown:\n%s", d)
	}
	if f := find(rep, "POST /api/invites", CodeNotSent, "send_email"); f == nil || f.Severity != SevInfo {
		t.Errorf("send_email never sent: %+v\n%s", f, d)
	}
	if f := find(rep, "POST /api/events", CodeFormat, "at"); f == nil || f.Severity != SevError {
		t.Errorf("time.Time format: %+v\n%s", f, d)
	}
	if f := find(rep, "POST /api/events", CodeUnknownField, "extra"); f == nil || f.Severity != SevError {
		t.Errorf("DisallowUnknownFields: %+v\n%s", f, d)
	}
	if f := find(rep, "POST /v2/orders", CodeTypeMismatch, "items[].qty"); f == nil {
		t.Errorf("fractional qty:\n%s", d)
	}
	if f := find(rep, "POST /v2/orders", CodeCaseOnly, "Note"); f == nil || f.Severity != SevInfo {
		t.Errorf("case-only Note:\n%s", d)
	}
	if f := find(rep, "PUT /v4/tags", CodeTypeMismatch, "[]"); f == nil {
		t.Errorf("tags []string with a number:\n%s", d)
	}
	for _, f := range rep.Findings {
		if f.Endpoint == "PATCH /api/profile" || f.Endpoint == "POST /v3/notes/:id" {
			if f.Severity != SevInfo {
				t.Errorf("unexpected finding: %+v", f)
			}
		}
	}
	var nowhere, notes *Checked
	for i := range rep.Checked {
		switch rep.Checked[i].Endpoint {
		case "POST /api/nowhere":
			nowhere = &rep.Checked[i]
		case "POST /v3/notes/:id":
			notes = &rep.Checked[i]
		}
	}
	if nowhere == nil || !strings.Contains(nowhere.Note, "no matching route") {
		t.Errorf("nowhere: %+v", nowhere)
	}
	if notes == nil || !strings.Contains(notes.Against, "Note") {
		t.Errorf("notes via helper: %+v\n%s", notes, d)
	}
}

func TestCheckGoServedBy(t *testing.T) {
	idx, err := ScanGo("testdata/backend")
	if err != nil {
		t.Fatal(err)
	}
	reqs := []model.Request{post("PATCH", "http://localhost:8089/somewhere/else", `{"displayName":"Sam"}`, 200, `{}`)}
	// No route matches /somewhere/else, but the middleware reported the handler.
	rep := CheckGo(idx, reqs, GoOptions{ServedBy: map[string]string{"PATCH /somewhere/else": "main.go:17 (main.main.func1)"}})
	if f := find(rep, "PATCH /somewhere/else", CodeUnknownField, "displayName"); f == nil || !strings.HasPrefix(f.Suggestion, "display_name") {
		t.Fatalf("served-by handler not used:\n%s", dump(rep))
	}
}

const specYAML = `openapi: 3.1.0
info: {title: t, version: "1"}
servers:
  - url: http://localhost:8089/api
paths:
  /profile:
    patch:
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/Profile'}
      responses:
        "200":
          content:
            application/json:
              schema:
                type: object
                properties:
                  ok: {type: boolean}
                required: [ok]
  /users/{id}:
    get:
      responses:
        "200":
          content:
            application/json:
              schema:
                type: object
                additionalProperties: false
                properties:
                  id: {type: integer}
                  role: {type: string, enum: [admin, member]}
                  nick: {type: [string, "null"]}
components:
  schemas:
    Profile:
      type: object
      required: [display_name, dob]
      properties:
        display_name: {type: string}
        dob: {type: string, format: date}
`

func TestCheckSpec(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.yaml")
	if err := os.WriteFile(path, []byte(specYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSpec(path)
	if err != nil {
		t.Fatal(err)
	}
	reqs := []model.Request{
		post("PATCH", "http://localhost:8089/api/profile", `{"display_name":"Sam","dob":"10-12-1995"}`, 500, `{"error":"bad"}`),
		post("PATCH", "http://localhost:8089/api/profile", `{"dob":"1995-12-10"}`, 200, `{"ok":"yes"}`),
		post("GET", "http://localhost:8089/api/users/12", ``, 200, `{"id":12,"role":"owner","nick":null,"extra":1}`),
		post("GET", "http://localhost:8089/api/teams", ``, 200, `[]`),
	}
	rep := CheckSpec(s, reqs)
	d := dump(rep)
	checks := []struct{ ep, code, field, sev string }{
		{"PATCH /api/profile", CodeFormat, "dob", SevWarning},
		{"PATCH /api/profile", CodeMissingRequired, "display_name", SevError},
		{"PATCH /api/profile", CodeUndocStatus, "", SevWarning},
		{"PATCH /api/profile", CodeTypeMismatch, "ok", SevError},
		{"GET /api/users/:id", CodeEnum, "role", SevError},
		{"GET /api/users/:id", CodeUnknownField, "extra", SevError},
		{"GET /api/teams", CodeUndocumented, "", SevWarning},
	}
	for _, c := range checks {
		f := find(rep, c.ep, c.code, c.field)
		if f == nil || f.Severity != c.sev {
			t.Errorf("want %s %s %s %s:\n%s", c.sev, c.ep, c.field, c.code, d)
		}
	}
	if f := find(rep, "GET /api/users/:id", CodeNull, "nick"); f != nil {
		t.Errorf("nullable nick reported:\n%s", d)
	}
	if f := find(rep, "PATCH /api/profile", CodeFormat, "dob"); f == nil || !strings.Contains(f.Location, "#/paths/~1profile/patch/requestBody") {
		t.Errorf("location: %+v", f)
	}
}

func TestLoadSpecErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadSpec(filepath.Join(dir, "x.txt")); err == nil {
		t.Error("non-yaml accepted")
	}
	p := filepath.Join(dir, "s.json")
	os.WriteFile(p, []byte(`{"swagger":"2.0"}`), 0o600)
	if _, err := LoadSpec(p); err == nil || !strings.Contains(err.Error(), "Swagger 2.0") {
		t.Errorf("swagger: %v", err)
	}
}

// Traffic to two hosts (e.g. the real API and `devpeek mock`) must not merge
// two endpoints under one label, and served-by lookups still use the
// host-less key.
func TestGroupsSeveralHosts(t *testing.T) {
	reqs := []model.Request{
		post("GET", "http://localhost:8089/api/users", "", 200, `[]`),
		post("GET", "http://localhost:4010/api/users", "", 200, `[]`),
	}
	gs := groupRequests(reqs)
	if len(gs) != 2 {
		t.Fatalf("groups = %d, want 2", len(gs))
	}
	if gs[0].label == gs[1].label {
		t.Fatalf("both groups are labelled %q", gs[0].label)
	}
	for _, g := range gs {
		if g.key != "GET /api/users" {
			t.Errorf("key = %q, want GET /api/users", g.key)
		}
	}
	one := groupRequests(reqs[:1])
	if one[0].label != "GET /api/users" {
		t.Errorf("single-host label = %q, want GET /api/users", one[0].label)
	}
}
