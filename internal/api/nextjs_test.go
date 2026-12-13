package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/nextjs"
)

func TestServerActionDetailAndLists(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("web/.next/server/server-reference-manifest.json",
		`{"node":{"abc123":{"workers":{"app/login/page":{"exportedName":"signIn","filename":"src/actions.ts"}}}}}`)
	write("web/src/actions.ts", "'use server';\nexport async function signIn(prev, form) {}\n")
	write("web/src/LoginForm.tsx", "import { signIn } from './actions';\nconst [s, act] = useActionState(signIn, {});\n")

	s := newServer()
	s.Actions = nextjs.NewIndex([]string{root})
	body := "------B\r\nContent-Disposition: form-data; name=\"_1_email\"\r\n\r\nasha@example.test\r\n" +
		"------B\r\nContent-Disposition: form-data; name=\"_1_password\"\r\n\r\nhunter2\r\n------B--\r\n"
	h := model.Headers{"next-action": "abc123", "Content-Type": "multipart/form-data; boundary=----B"}
	id := s.St.Add(model.Request{
		Method: "POST", URL: "http://localhost:3000/login", Host: "localhost:3000", Path: "/login",
		ResourceType: "fetch", State: model.StateFinished, Status: 200, StartedAt: time.Now(),
		RequestHeaders: h, RequestBody: model.Body{State: model.BodyCaptured, Text: body},
		Framework: nextjs.Classify("POST", "http://localhost:3000/login", h),
		Initiator: &model.Initiator{Type: "script", Resolved: true, Stack: []model.StackFrame{
			{Function: "fetchServerAction", URL: "http://localhost:3000/_next/static/chunks/x.js", Library: true}}},
	})
	s.St.Add(model.Request{
		Method: "GET", URL: "http://localhost:3000/app?_rsc=1", Host: "localhost:3000", Path: "/app",
		ResourceType: "fetch", State: model.StateFinished, Status: 200, StartedAt: time.Now(),
		Framework: nextjs.Classify("GET", "http://localhost:3000/app?_rsc=1", nil),
	})

	d, ok := s.Detail(context.Background(), id, DetailOptions{Bodies: true, Source: true})
	if !ok {
		t.Fatal("not found")
	}
	wantFile := filepath.ToSlash(filepath.Join(root, "web/src/actions.ts"))
	if d.ServerAction != "signIn ("+wantFile+":2)" {
		t.Errorf("server_action = %q", d.ServerAction)
	}
	if a := d.Item.Framework.Action; a == nil || len(a.UsedIn) != 1 || !strings.HasSuffix(a.UsedIn[0], "LoginForm.tsx:2") {
		t.Errorf("action = %+v", a)
	}
	if len(d.RequestForm) != 2 || d.RequestForm[0].Name != "email" || d.RequestForm[1].Value != "‹redacted›" {
		t.Errorf("request_form = %+v", d.RequestForm)
	}
	note := false
	for _, u := range d.Unavailable {
		note = note || (u.Field == "sent_by" && strings.Contains(u.Reason, "server action"))
	}
	if !note {
		t.Errorf("missing sent_by note: %+v", d.Unavailable)
	}
	// The stored record is not modified by enrichment.
	if rec, _ := s.St.Get(id); rec.Framework.Action != nil {
		t.Error("store record was mutated")
	}

	// Lists show the kind and action name; --type action filters by kind.
	rr := do(s.Handler(), "GET", "/v1/requests?type=action", "127.0.0.1:7331", map[string]string{"Authorization": "Bearer tok"}, "")
	var list ListResponse[RequestSummary]
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Kind != "action" || list.Items[0].Action != "signIn" {
		t.Errorf("type=action list = %+v", list.Items)
	}

	// Endpoints: the action is listed by name, the RSC fetch is not.
	rr = do(s.Handler(), "GET", "/v1/endpoints", "127.0.0.1:7331", map[string]string{"Authorization": "Bearer tok"}, "")
	var eps EndpointsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &eps); err != nil {
		t.Fatal(err)
	}
	if len(eps.Items) != 1 || eps.Items[0].Pattern != "action signIn" {
		t.Errorf("endpoints = %+v", eps.Items)
	}

	// expect_request can wait for an action by name.
	res, err := s.Expect(context.Background(), ExpectRequest{URL: "action:signIn", IncludePast: "1m", TimeoutS: 1})
	if err != nil || !res.Matched || res.Request == nil || res.Request.Item.ID != id {
		t.Errorf("expect action:signIn = %+v, %v", res, err)
	}
}
