package apispec

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/dineshanjana/devpeek/internal/model"
)

var nextID uint64

func req(method, rawURL string, status int, reqBody, respBody string) model.Request {
	nextID++
	u, _ := url.Parse(rawURL)
	r := model.Request{
		ID: nextID, Method: method, URL: rawURL, Host: u.Host, Path: u.Path, ResourceType: "fetch",
		Status: status, State: model.StateFinished, MIMEType: "application/json",
		RequestHeaders:  model.Headers{"Authorization": "Bearer ‹redacted JWT›"},
		ResponseHeaders: model.Headers{"Content-Type": "application/json; charset=utf-8"},
	}
	if q := u.Query(); len(q) > 0 {
		r.Query = q
	}
	if reqBody != "" {
		r.RequestHeaders["Content-Type"] = "application/json"
		r.RequestBody = model.Body{State: model.BodyCaptured, Text: reqBody}
	}
	if respBody != "" {
		r.ResponseBody = model.Body{State: model.BodyCaptured, Text: respBody}
	}
	return r
}

func traffic() []model.Request {
	return []model.Request{
		req("GET", "http://localhost:8089/api/users?limit=10", 200, "", `[{"id":12,"name":"Sam"},{"id":13,"name":"Alex","email":"a@example.test"}]`),
		req("GET", "http://localhost:8089/api/users/12", 200, "", `{"id":12,"name":"Sam","email":"sam@example.test"}`),
		req("GET", "http://localhost:8089/api/users/13", 200, "", `{"id":13,"name":"Alex","email":"alex@example.test"}`),
		req("PATCH", "http://localhost:8089/api/profile", 500, `{"display_name":"Sam","dob":"10-12-1995"}`, `{"error":"invalid date format"}`),
		req("PATCH", "http://localhost:8089/api/profile", 200, `{"display_name":"Sam","dob":"1995-12-10"}`, `{"ok":true,"dob":"1995-12-10"}`),
		req("GET", "http://localhost:8089/api/orgs/7/teams/3", 200, "", `{"id":3}`),
	}
}

func TestBuildOperations(t *testing.T) {
	reqs := traffic()
	pre := req("OPTIONS", "http://localhost:8089/api/profile", 204, "", "")
	pre.ResourceType = "preflight"
	reqs = append(reqs, pre)
	sp := Build(reqs)
	if sp.Skipped["not fetch/XHR"] != 1 {
		t.Errorf("skipped = %v", sp.Skipped)
	}
	var labels []string
	for _, op := range sp.Operations {
		labels = append(labels, op.Label()+" "+op.OperationID)
	}
	got := strings.Join(labels, "|")
	for _, w := range []string{"GET /api/orgs/{orgId}/teams/{teamId} getOrgsByOrgIdTeamsByTeamId", "GET /api/users getUsers", "GET /api/users/{userId} getUsersByUserId", "PATCH /api/profile patchProfile"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %s", w, got)
		}
	}
	prof := sp.Find("PATCH", "/api/profile")
	if prof == nil || prof.Request == nil || len(prof.Responses) != 2 {
		t.Fatalf("profile op: %+v", prof)
	}
	if prof.Request.Schema.Props["dob"].HasFormat() {
		t.Error("dob format should be dropped: one sample was DD-MM-YYYY")
	}
	if code, b := prof.Success(); code != 200 || b == nil {
		t.Errorf("success = %d", code)
	}
	if u := sp.Find("GET", "/api/users/99"); u == nil || u.PathParams[0].Name != "userId" || !u.PathParams[0].Schema.Is("integer") {
		t.Fatalf("users by id: %+v", u)
	}
	if u := sp.Find("GET", "/api/users"); len(u.Query) != 1 || !u.Query[0].Required || !u.Query[0].Schema.Is("integer") {
		t.Fatalf("query: %+v", u.Query)
	}
}

func TestOpenAPIDocument(t *testing.T) {
	sp := Build(traffic())
	doc := sp.OpenAPI(DocOptions{Examples: true, Tool: "devpeek test"})
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	for _, want := range []string{
		`"openapi":"3.1.0"`,
		`"servers":[{"url":"http://localhost:8089"}]`,
		`"/api/users/{userId}":{"get":{"operationId":"getUsersByUserId"`,
		`{"name":"userId","in":"path","required":true,"schema":{"type":"integer"},"example":"12"}`,
		`"email":{"type":"string","format":"email"}`,
		`"securitySchemes":{"bearerAuth":{"type":"http","scheme":"bearer"}}`,
		`"500":{"description":"Internal Server Error","content":{"application/json":{"schema":{"type":"object","properties":{"error":{"type":"string"}},"required":["error"]}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	// The users list: email only in one of two items, so not required.
	if !strings.Contains(out, `"items":{"type":"object","properties":{"id":{"type":"integer"},"name":{"type":"string"},"email":{"type":"string","format":"email"}},"required":["id","name"]}`) {
		t.Errorf("users list schema wrong:\n%s", out)
	}
	if _, err := yaml.Marshal(doc); err != nil {
		t.Fatal(err)
	}
}

func TestNonJSONAndFrameworkTraffic(t *testing.T) {
	html := req("GET", "http://localhost:3000/page", 200, "", "<html></html>")
	html.ResponseHeaders["Content-Type"] = "text/html"
	textJSON := req("POST", "http://localhost:3000/api/log", 202, "", "")
	textJSON.RequestHeaders["Content-Type"] = "text/plain;charset=UTF-8"
	textJSON.RequestBody = model.Body{State: model.BodyCaptured, Text: `{"event":"click"}`}
	act := req("POST", "http://localhost:3000/onboarding", 200, "", "0:{}")
	act.Framework = &model.Framework{Kind: model.KindServerAction, ActionID: "abc"}
	sp := Build([]model.Request{html, textJSON, act})
	if sp.Skipped["Next.js server action"] != 1 {
		t.Errorf("skipped = %v", sp.Skipped)
	}
	if op := sp.Find("GET", "/page"); op.Responses[200] == nil || !op.Responses[200].Opaque || op.Responses[200].ContentType != "text/html" {
		t.Errorf("html op: %+v", op.Responses[200])
	}
	if op := sp.Find("POST", "/api/log"); op.Request == nil || op.Request.ContentType != "application/json" || op.Request.Opaque {
		t.Errorf("text/plain JSON body: %+v", op.Request)
	}
}

func TestSingular(t *testing.T) {
	for in, want := range map[string]string{"users": "user", "categories": "category", "addresses": "address", "boxes": "box", "status": "status", "data": "data"} {
		if got := singular(in); got != want {
			t.Errorf("singular(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestFindSeveralHosts(t *testing.T) {
	mk := func(id uint64, host string) model.Request {
		return model.Request{ID: id, Method: "GET", URL: "http://" + host + "/api/users/12", Host: host, Path: "/api/users/12",
			ResourceType: "fetch", Status: 200, State: model.StateFinished,
			ResponseHeaders: model.Headers{"Content-Type": "application/json"},
			ResponseBody:    model.Body{State: model.BodyCaptured, Text: `{"id":12}`}}
	}
	sp := Build([]model.Request{mk(1, "localhost:8089"), mk(2, "localhost:4010"), mk(3, "localhost:4010")})
	if got := len(sp.FindAll("GET", "/api/users/:id")); got != 2 {
		t.Fatalf("FindAll = %d operations, want 2", got)
	}
	if op := sp.Find("get", "/api/users/7"); op == nil || op.Host != "localhost:4010" {
		t.Errorf("Find should pick the most-called host, got %+v", op)
	}
	if op := sp.FindOn("localhost:8089", "GET", "/api/users/12"); op == nil || op.Host != "localhost:8089" {
		t.Errorf("FindOn(8089) = %+v", op)
	}
	if op := sp.FindOn("example.test", "GET", "/api/users/12"); op != nil {
		t.Errorf("FindOn(unknown host) = %+v, want nil", op)
	}
}

// A mock or second backend with fewer calls must not take over a path from
// the main API in the OpenAPI document.
func TestOpenAPIMainHostOwnsPaths(t *testing.T) {
	mk := func(id uint64, host, method, path string) model.Request {
		return model.Request{ID: id, Method: method, URL: "http://" + host + path, Host: host, Path: path,
			ResourceType: "fetch", Status: 200, State: model.StateFinished,
			ResponseHeaders: model.Headers{"Content-Type": "application/json"},
			ResponseBody:    model.Body{State: model.BodyCaptured, Text: `{"ok":true}`}}
	}
	sp := Build([]model.Request{
		mk(1, "a.test:4010", "GET", "/api/users"), // the mock, seen first
		mk(2, "a.test:8089", "GET", "/api/users"),
		mk(3, "a.test:8089", "GET", "/api/users"),
		mk(5, "a.test:8089", "GET", "/api/users"),
		mk(4, "a.test:4010", "POST", "/api/users"), // only on the mock
	})
	doc := sp.OpenAPI(DocOptions{Tool: "test"})
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Servers []struct{ URL string }
		Paths   map[string]map[string]struct {
			Servers  []struct{ URL string }
			XDevpeek struct {
				RequestIDs []int `json:"request_ids"`
			} `json:"x-devpeek"`
		}
		Skipped struct{ Operations []string } `json:"x-devpeek-skipped"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Servers[0].URL != "http://a.test:8089" {
		t.Errorf("servers[0] = %s, want the busiest host", got.Servers[0].URL)
	}
	item := got.Paths["/api/users"]
	if ids := item["get"].XDevpeek.RequestIDs; len(ids) != 3 {
		t.Errorf("GET /api/users came from request %v, want the main host's [2 3 5]", ids)
	}
	if s := item["post"].Servers; len(s) != 1 || s[0].URL != "http://a.test:4010" {
		t.Errorf("POST from the other host needs its own servers entry, got %+v", s)
	}
	if len(got.Skipped.Operations) != 1 || got.Skipped.Operations[0] != "GET a.test:4010/api/users" {
		t.Errorf("skipped = %v", got.Skipped.Operations)
	}
}
