package endpoints

import (
	"testing"

	"github.com/dineshanjana/devpeek/internal/model"
)

func TestPattern(t *testing.T) {
	cases := map[string]string{
		"/api/users":    "/api/users",
		"/api/users/12": "/api/users/:id",
		"/api/users/me": "/api/users/me",
		"/api/orders/3f2b8c1e-9a4d-4e6f-8b2a-1c3d5e7f9a0b":   "/api/orders/:id",
		"/api/items/507f1f77bcf86cd799439011/reviews":        "/api/items/:id/reviews",
		"/blog/getting-started-with-devpeek-in-five-minutes": "/blog/getting-started-with-devpeek-in-five-minutes",
		"/files/01ARZ3NDEKTSV4RRFFQ69G5FAV":                  "/files/:id",
		"/v2/users/12/posts/7":                               "/v2/users/:id/posts/:id",
		"":                                                   "/",
	}
	for in, want := range cases {
		if got := Pattern(in); got != want {
			t.Errorf("Pattern(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGroup(t *testing.T) {
	mk := func(id uint64, method, path string, status int, dur float64) model.Request {
		return model.Request{ID: id, Method: method, Host: "localhost:8080", Path: path, Status: status,
			State: model.StateFinished, ResourceType: "fetch", DurationMs: dur}
	}
	reqs := []model.Request{
		mk(1, "GET", "/api/users/1", 200, 10),
		mk(2, "GET", "/api/users/2", 200, 30),
		mk(3, "PATCH", "/api/users/2", 500, 200),
		mk(4, "GET", "/api/users", 200, 20),
		{ID: 5, Method: "GET", Path: "/logo.png", State: model.StateFinished, ResourceType: "image"},
	}
	eps := Group(reqs, false)
	if len(eps) != 3 {
		t.Fatalf("want 3 endpoints, got %d: %+v", len(eps), eps)
	}
	var byID *Endpoint
	for i := range eps {
		if eps[i].Method == "GET" && eps[i].Pattern == "/api/users/:id" {
			byID = &eps[i]
		}
	}
	if byID == nil || byID.Calls != 2 || byID.AvgMs != 20 || len(byID.Examples) != 2 {
		t.Errorf("GET /api/users/:id = %+v", byID)
	}
	for _, e := range eps {
		if e.Method == "PATCH" && (e.Errors != 1 || e.LastStatus != 500) {
			t.Errorf("PATCH = %+v", e)
		}
	}
}

func TestGroupNextJS(t *testing.T) {
	action := func(id uint64, actionID, page string, status int) model.Request {
		return model.Request{ID: id, Method: "POST", Host: "localhost:3000", Path: page, Status: status,
			State: model.StateFinished, ResourceType: "fetch",
			Framework: &model.Framework{Name: "nextjs", Kind: model.KindServerAction, ActionID: actionID}}
	}
	reqs := []model.Request{
		action(1, "605e9b13cc1b90109e0223611f", "/onboarding", 303),
		action(2, "605e9b13cc1b90109e0223611f", "/onboarding", 200),
		action(3, "60eb082c8f763838b85e39cefd", "/onboarding", 500),
		{ID: 4, Method: "GET", Host: "localhost:3000", Path: "/app/402cdd6d-3a1b-4083-84a1-3177bf33ce6c", Status: 200,
			State: model.StateFinished, ResourceType: "fetch", Framework: &model.Framework{Name: "nextjs", Kind: model.KindRSC}},
	}
	named := action(5, "605e9b13cc1b90109e0223611f", "/onboarding", 200)
	named.Framework.Action = &model.ServerAction{Name: "createAccountStep", File: "C:/app/actions.ts", Line: 76}
	reqs = append(reqs, named)

	eps := Group(reqs, false)
	if len(eps) != 2 {
		t.Fatalf("want 2 action endpoints (RSC skipped), got %+v", eps)
	}
	var acc *Endpoint
	for i := range eps {
		if eps[i].ActionID == "605e9b13cc1b90109e0223611f" {
			acc = &eps[i]
		}
	}
	if acc == nil || acc.Calls != 3 || acc.Pattern != "action createAccountStep" || acc.Action != "createAccountStep" ||
		acc.Source != "C:/app/actions.ts:76" || acc.Kind != model.KindServerAction {
		t.Errorf("createAccountStep endpoint = %+v", acc)
	}
	if len(Group(reqs, true)) != 3 {
		t.Error("all_types should include the RSC fetch")
	}
}
