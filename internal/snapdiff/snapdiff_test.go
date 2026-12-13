package snapdiff

import (
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/model"
)

func req(id uint64, method, path string, status int, dur float64, reqBody, respBody string) model.Request {
	r := model.Request{ID: id, Method: method, Host: "localhost:8080", Path: path, URL: "http://localhost:8080" + path,
		ResourceType: "fetch", Status: status, State: model.StateFinished, DurationMs: dur}
	if reqBody != "" {
		r.RequestBody = model.Body{State: model.BodyCaptured, Text: reqBody}
	}
	if respBody != "" {
		r.ResponseBody = model.Body{State: model.BodyCaptured, Text: respBody}
	}
	return r
}

func TestCompare(t *testing.T) {
	before := []model.Request{
		req(1, "PATCH", "/api/profile/7", 500, 230, `{"dob":"10-12-1995"}`, `{"error":"invalid date"}`),
		req(2, "GET", "/api/users", 200, 40, "", `{"items":[{"id":1,"name":"a"}],"total":1}`),
		req(3, "GET", "/api/settings", 200, 30, "", `{}`),
		req(4, "GET", "/api/slow", 200, 100, "", ""),
		req(5, "GET", "/api/old", 200, 10, "", ""),
		req(6, "GET", "/api/broken", 404, 10, "", ""),
	}
	after := []model.Request{
		req(11, "PATCH", "/api/profile/7", 200, 45, `{"dob":"1995-12-10"}`, `{"ok":true}`),
		req(12, "GET", "/api/users", 200, 42, "", `{"items":[{"id":"1","name":"a","email":"x"}]}`),
		req(13, "GET", "/api/settings", 500, 30, "", `{"error":"db down"}`),
		req(14, "GET", "/api/slow", 200, 400, "", ""),
		req(15, "GET", "/api/new", 201, 10, "", ""),
		req(16, "GET", "/api/broken", 404, 10, "", ""),
	}
	res := Compare("before", "now", before, after, 3, 0)
	byKind := map[string]Change{}
	for _, c := range res.Changes {
		byKind[c.Kind] = c
	}
	if res.Changes[0].Kind != Regressed {
		t.Errorf("regressions must come first: %+v", res.Changes[0])
	}
	fixed := byKind[Fixed]
	if fixed.Endpoint != "PATCH localhost:8080 /api/profile/:id" || fixed.Summary != "fixed: 500 → 200" ||
		!strings.Contains(fixed.RequestDiff, `-   "dob": "10-12-1995"`) || !strings.Contains(fixed.RequestDiff, `+   "dob": "1995-12-10"`) {
		t.Errorf("fixed = %+v", fixed)
	}
	if r := byKind[Regressed]; r.Endpoint != "GET localhost:8080 /api/settings" {
		t.Errorf("regressed = %+v", r)
	}
	if s := byKind[StillFailing]; s.Endpoint != "GET localhost:8080 /api/broken" {
		t.Errorf("still failing = %+v", s)
	}
	shape := byKind[ShapeChanged]
	if strings.Join(shape.FieldsAdded, ",") != "$.items[].email" || strings.Join(shape.FieldsGone, ",") != "$.total" ||
		strings.Join(shape.TypesChanged, ",") != "$.items[].id: number → string" {
		t.Errorf("shape = %+v", shape)
	}
	if byKind[Slower].Endpoint != "GET localhost:8080 /api/slow" || byKind[New].Endpoint != "GET localhost:8080 /api/new" ||
		byKind[Gone].Endpoint != "GET localhost:8080 /api/old" {
		t.Errorf("slower/new/gone = %+v", res.Changes)
	}
	if !strings.Contains(res.Verdict, "1 fixed, 1 regressed, 1 still failing, 1 new, 1 gone") || !strings.Contains(res.Verdict, "console errors 3 → 0") {
		t.Errorf("verdict = %q", res.Verdict)
	}
	if empty := Compare("a", "now", before, nil, 0, 0); !strings.Contains(empty.Verdict, "Nothing was captured") {
		t.Errorf("empty verdict = %q", empty.Verdict)
	}
}
