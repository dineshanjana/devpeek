package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/capture"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/moment"
)

type momentBrowser struct {
	fakeBrowser
	shots   int
	outline *moment.Rect
}

func (b *momentBrowser) MomentScreenshot(_ context.Context, _ string, outline *moment.Rect) ([]byte, error) {
	b.shots++
	b.outline = outline
	return []byte("jpeg"), nil
}
func (b *momentBrowser) ElementBySelector(_ context.Context, _, css string) (*moment.Element, error) {
	return &moment.Element{Tag: "span", Selector: css, Text: "Total ₹1,240"}, nil
}
func (b *momentBrowser) ActiveTab() string { return "T1" }

func momentServer(t *testing.T) (*Server, *momentBrowser) {
	s := newServer()
	b := &momentBrowser{}
	s.Browser = b
	s.Moments = moment.NewStore(t.TempDir(), 10)
	s.CapsuleDir = t.TempDir()
	now := time.Now()
	s.St.UpsertTab(model.Tab{ID: "T1", Type: "page", URL: "http://localhost:5173/transactions?token=abc123", Title: "Expenses", State: "open"})
	ownFrame := func(file string) *model.Initiator {
		f := model.StackFrame{URL: "http://localhost:5173/" + file, Line: 18, Column: 3}
		return &model.Initiator{Type: "script", Stack: []model.StackFrame{f}, SentBy: &f, Resolved: true}
	}
	s.St.Add(model.Request{TabID: "T1", Method: "GET", URL: "http://localhost:8080/api/transactions?status=settled", Host: "localhost:8080",
		Path: "/api/transactions", ResourceType: "fetch", State: model.StateFinished, Status: 200, StartedAt: now.Add(-20 * time.Second),
		Initiator: ownFrame("src/components/TotalCard.tsx")})
	s.St.Add(model.Request{TabID: "T1", Method: "GET", URL: "http://localhost:8080/api/categories", Host: "localhost:8080",
		Path: "/api/categories", ResourceType: "fetch", State: model.StateFinished, Status: 500, StartedAt: now.Add(-10 * time.Second)})
	s.St.Add(model.Request{TabID: "T1", Method: "GET", URL: "http://localhost:8080/api/unrelated", Host: "localhost:8080",
		Path: "/api/unrelated", ResourceType: "fetch", State: model.StateFinished, Status: 200, StartedAt: now.Add(-5 * time.Second),
		Initiator: ownFrame("src/Other.tsx")})
	s.St.Add(model.Request{TabID: "T1", Method: "GET", URL: "http://localhost:5173/logo.png", Host: "localhost:5173",
		Path: "/logo.png", ResourceType: "image", State: model.StateFinished, Status: 404, StartedAt: now.Add(-4 * time.Second)})
	s.St.Add(model.Request{TabID: "T1", Method: "GET", URL: "http://localhost:8080/api/old", Host: "localhost:8080",
		Path: "/api/old", ResourceType: "fetch", State: model.StateFinished, Status: 500, StartedAt: now.Add(-10 * time.Minute)})
	s.St.AddConsole(model.ConsoleEntry{TabID: "T1", Time: now.Add(-3 * time.Second), Level: "error", Text: "TypeError: x is undefined, token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJlc2lnbmF0dXJl"})
	s.St.AddConsole(model.ConsoleEntry{TabID: "T1", Time: now.Add(-2 * time.Second), Level: "info", Text: "ignored"})
	s.St.AddAction(model.Action{TabID: "T1", Time: now.Add(-30 * time.Second), Type: "click", Target: `button "Refresh"`})
	return s, b
}

var pickedTotal = &moment.Element{
	Tag: "span", Classes: []string{"total-value"}, Text: "₹1,240", Rect: moment.Rect{X: 300, Y: 120, W: 96, H: 34},
	Component: &moment.Component{Framework: "react", Name: "TotalCard", File: "src/components/TotalCard.tsx", Line: 42,
		Props: `{"label":"Total spent","password":"hunter2"}`},
}

func TestPanelSendToTerminal(t *testing.T) {
	s, b := momentServer(t)
	out, err := s.PanelSend(context.Background(), "T1", capture.PanelSend{
		Note: "total is wrong", Dest: moment.ToTerminal, Screenshot: true, Attach: &moment.Attach{Element: pickedTotal},
	})
	if err != nil {
		t.Fatal(err)
	}
	res := out.(map[string]any)
	id, _ := res["id"].(string)
	if !strings.HasPrefix(id, "m_") || !strings.Contains(res["prompt"].(string), "get_moment with id "+id+"): total is wrong") {
		t.Fatalf("result = %+v", res)
	}
	if b.shots != 1 || b.outline == nil || b.outline.W != 96 {
		t.Errorf("screenshot not taken with the element outlined: %d %+v", b.shots, b.outline)
	}
	m, ok := s.Moments.Get(id)
	if !ok {
		t.Fatal("moment not stored")
	}
	if m.Destination != moment.ToTerminal || m.Screenshot == "" || m.Source != "panel" {
		t.Errorf("moment = %+v", m)
	}
	whys := map[uint64]string{}
	for _, r := range m.Requests {
		whys[r.ID] = r.Why
	}
	if !strings.HasPrefix(whys[1], "fed the picked element") || whys[2] != "failed" {
		t.Errorf("request picks = %v (want #1 fed, #2 failed)", whys)
	}
	if _, ok := whys[3]; ok {
		t.Error("an unrelated request was attached although the element had its own")
	}
	if _, ok := whys[4]; ok {
		t.Error("a failed image was attached")
	}
	if _, ok := whys[5]; ok {
		t.Error("a failure outside the 2-minute window was attached")
	}
	if len(m.Console) != 1 || strings.Contains(m.Console[0].Text, "eyJ") {
		t.Errorf("console = %+v (errors only, tokens redacted)", m.Console)
	}
	if strings.Contains(m.URL, "abc123") || strings.Contains(m.Element.Component.Props, "hunter2") {
		t.Errorf("secrets leaked: url %q props %q", m.URL, m.Element.Component.Props)
	}
	if len(m.Actions) != 1 || len(m.Redacted) == 0 {
		t.Errorf("actions %d, redacted %v", len(m.Actions), m.Redacted)
	}
	if pickedTotal.Component.Props != `{"label":"Total spent","password":"hunter2"}` {
		t.Error("redaction changed the caller's element")
	}
	// Remembered: with screenshots on "ask", the next preview has it on.
	prev, _ := s.PanelOpen(context.Background(), "T1", &moment.Attach{Element: pickedTotal})
	p := prev.(panelPreview)
	if !p.ScreenshotOn || p.Screenshots != "ask" || p.FailedTotal != 1 || p.Element == nil ||
		!strings.Contains(p.Element.Detail, "src/components/TotalCard.tsx:42") || p.Console.Count != 1 || p.Actions != 1 {
		t.Errorf("preview = %+v", p)
	}
}

func TestPanelSendExcludesAndReport(t *testing.T) {
	s, b := momentServer(t)
	out, err := s.PanelSend(context.Background(), "T1", capture.PanelSend{
		Note: "save fails", Dest: moment.ToReport, Attach: &moment.Attach{Element: pickedTotal}, Exclude: []string{"element", "console", "requests", "actions"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res := out.(map[string]any)
	path, _ := res["path"].(string)
	if path == "" || !strings.Contains(res["markdown"].(string), "save fails") {
		t.Fatalf("report result = %+v", res)
	}
	m, _ := s.Moments.Get(res["id"].(string))
	if m.Element != nil || len(m.Console) != 0 || len(m.Requests) != 0 || len(m.Actions) != 0 || len(m.Omitted) != 4 {
		t.Errorf("excluded parts kept: %+v", m)
	}
	if b.shots != 0 {
		t.Error("screenshot taken although not asked for")
	}
	if _, err := s.PanelSend(context.Background(), "T1", capture.PanelSend{Dest: "cloud"}); err == nil {
		t.Error("unknown destination accepted")
	}
}

func TestMomentEndpoints(t *testing.T) {
	s, _ := momentServer(t)
	h := s.Handler()
	auth := map[string]string{"Authorization": "Bearer tok", "Content-Type": "application/json"}
	rec := do(h, "POST", "/v1/moments", "127.0.0.1:7331", auth, `{"note":"why empty?","element":".total","screenshot":true,"destination":"terminal"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var created MomentResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Moment.Element == nil || created.Moment.Element.Selector != ".total" || !strings.Contains(created.Markdown, "> why empty?") {
		t.Fatalf("created = %+v", created)
	}
	id := created.Moment.ID
	rec = do(h, "GET", "/v1/moments?pending=1", "127.0.0.1:7331", auth, "")
	if !strings.Contains(rec.Body.String(), id) {
		t.Errorf("not pending: %s", rec.Body)
	}
	rec = do(h, "GET", "/v1/moments/"+id+"/screenshot", "127.0.0.1:7331", auth, "")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" || rec.Body.String() != "jpeg" {
		t.Errorf("screenshot: %d %q", rec.Code, rec.Body)
	}
	if rec = do(h, "POST", "/v1/moments/"+id+"/delivered", "127.0.0.1:7331", auth, ""); rec.Code != 200 {
		t.Errorf("delivered: %d", rec.Code)
	}
	rec = do(h, "GET", "/v1/moments?pending=1", "127.0.0.1:7331", auth, "")
	if strings.Contains(rec.Body.String(), id) {
		t.Error("still pending after delivery")
	}
	rec = do(h, "GET", "/v1/moments/last", "127.0.0.1:7331", auth, "")
	if !strings.Contains(rec.Body.String(), id) {
		t.Errorf("last: %s", rec.Body)
	}
	if rec = do(h, "GET", "/v1/moments/m_nope", "127.0.0.1:7331", auth, ""); rec.Code != 404 {
		t.Errorf("unknown id: %d", rec.Code)
	}
	if rec = do(h, "POST", "/v1/moments", "127.0.0.1:7331", auth, `{"destination":"report"}`); rec.Code != 400 {
		t.Errorf("report destination through the API: %d", rec.Code)
	}
	if rec = do(h, "GET", "/v1/moments", "127.0.0.1:7331", nil, ""); rec.Code != 401 {
		t.Errorf("moments readable without the token: %d", rec.Code)
	}
	do(h, "POST", "/v1/reset", "127.0.0.1:7331", auth, "")
	if len(s.Moments.List()) != 0 {
		t.Error("reset kept moments")
	}
}

func TestResolveElementFromStack(t *testing.T) {
	s := newServer()
	el := &moment.Element{Component: &moment.Component{Framework: "react", Name: "TotalCard", Stack: "Error: react-stack-top-frame\n" +
		"    at exports.jsxDEV (http://localhost:5173/node_modules/.vite/deps/react_jsx-dev-runtime.js?v=1:250:30)\n" +
		"    at TotalCard (http://localhost:5173/src/components/TotalCard.tsx?t=171:42:7)\n" +
		"    at react-stack-bottom-frame (http://localhost:5173/node_modules/.vite/deps/react-dom_client.js?v=1:10:1)"}}
	s.ResolveElement(context.Background(), el)
	c := el.Component
	if c.Line != 42 || !c.Likely || !strings.Contains(c.File, "TotalCard.tsx") || c.Stack != "" {
		t.Errorf("component = %+v", c)
	}
}

func TestShortLocation(t *testing.T) {
	s := newServer()
	if got := s.shortLocation("src/x.ts:12 (save)"); got != "src/x.ts:12 (save)" {
		t.Errorf("got %q", got)
	}
	if got := s.shortLocation(""); got != "" {
		t.Errorf("got %q", got)
	}
}
