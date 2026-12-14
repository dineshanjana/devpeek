package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/agentrun"
	"github.com/dineshanjana/devpeek/internal/capture"
	"github.com/dineshanjana/devpeek/internal/model"
)

// fakeOps records browser actions instead of driving a browser.
type fakeOps struct {
	*momentBrowser
	mu     sync.Mutex
	url    string
	busy   string
	calls  []string
	pushed []map[string]any
}

func (f *fakeOps) Status() BrowserStatus                           { return BrowserStatus{} }
func (f *fakeOps) OpenURL(context.Context, string) (string, error) { return "", nil }
func (f *fakeOps) BrowserOps() BrowserOps                          { return f }
func (f *fakeOps) ActiveTab() string                               { return "T1" }
func (f *fakeOps) UserBusy(string) (string, bool)                  { return f.busy, f.busy != "" }
func (f *fakeOps) BrowserScreenshot(context.Context, string) ([]byte, error) {
	return []byte("JPEG"), nil
}
func (f *fakeOps) record(c string) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
}
func (f *fakeOps) got() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "|")
}
func (f *fakeOps) BrowserSnapshot(context.Context, string, int) (capture.BrowserPage, error) {
	return capture.BrowserPage{URL: f.url, Title: "Profile", Text: `- button "Save profile" [e3]` + "\n- text \"token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJlc2lnbmF0dXJl\""}, nil
}
func (f *fakeOps) BrowserDescribe(_ context.Context, _, ref, _ string) (string, bool, error) {
	if ref == "e9" {
		return `textbox "Password"`, true, nil
	}
	if ref != "e3" {
		return "", false, errors.New("No element " + ref)
	}
	return `button "Save profile"`, false, nil
}
func (f *fakeOps) BrowserClick(_ context.Context, _, ref, _ string) (capture.BrowserTarget, error) {
	f.record("click " + ref)
	return capture.BrowserTarget{Desc: `button "Save profile"`, X: 10, Y: 20}, nil
}
func (f *fakeOps) BrowserType(_ context.Context, _, ref, text string, _, _ bool) (capture.BrowserTarget, error) {
	f.record("type " + ref + " " + text)
	return capture.BrowserTarget{Desc: "field"}, nil
}
func (f *fakeOps) BrowserSelect(_ context.Context, _, ref, opt string) (string, error) {
	f.record("select " + ref + " " + opt)
	return opt, nil
}
func (f *fakeOps) BrowserPress(_ context.Context, _, key string) error {
	f.record("press " + key)
	return nil
}
func (f *fakeOps) BrowserNavigate(_ context.Context, _, u string) error {
	f.record("navigate " + u)
	if u != "" {
		f.url = u
	}
	return nil
}
func (f *fakeOps) BrowserCurrentURL(string) string { return f.url }
func (f *fakeOps) WaitReload(context.Context, string, time.Time, time.Duration) (string, error) {
	return "the page reloaded", nil
}
func (f *fakeOps) Replay(_ context.Context, _ string, acts []model.Action, _ func(string) bool) ([]capture.ReplayStep, error) {
	var out []capture.ReplayStep
	for _, a := range acts {
		f.record("replay " + a.Target)
		out = append(out, capture.ReplayStep{Step: a.Type + " " + a.Target, OK: true})
	}
	return out, nil
}
func (f *fakeOps) PanelPush(_ context.Context, _ string, msg any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := msg.(map[string]any); ok {
		f.pushed = append(f.pushed, m)
	}
}

// browserServer is a server with one panel chat in tab T1 (its agent can't
// start, which doesn't matter for the browser tools).
func browserServer(t *testing.T, control string) (*Server, *fakeOps, string) {
	s, proj := agentServer(t)
	f := &fakeOps{momentBrowser: s.Browser.(*momentBrowser), url: "http://localhost:5173/transactions"}
	s.Browser = f
	s.Cfg.Agent.Browser.Control = control
	args, _ := json.Marshal(map[string]any{"text": "save fails"})
	if _, err := s.PanelAgent(context.Background(), "T1", "send", args, nil); err != nil {
		t.Fatal(err)
	}
	waitChat(t, s)
	_ = proj
	return s, f, s.Agent.Chat("T1").ID
}

func waitChat(t *testing.T, s *Server) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if c := s.Agent.Chat("T1"); c != nil && !c.Running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the chat didn't settle")
}

func status(err error) int {
	var he httpErr
	if errors.As(err, &he) {
		return he.code
	}
	if err != nil {
		return 400
	}
	return 200
}

func TestBrowserOff(t *testing.T) {
	s, _, chat := browserServer(t, "off")
	_, err := s.browser(context.Background(), "snapshot", BrowserRequest{Conversation: chat})
	if status(err) != http.StatusForbidden || !strings.Contains(err.Error(), "agent.browser.control") {
		t.Fatalf("err = %v", err)
	}
}

func TestBrowserTerminalAgents(t *testing.T) {
	s, f, _ := browserServer(t, "ask")
	ctx := context.Background()
	if _, err := s.browser(ctx, "snapshot", BrowserRequest{}); status(err) != http.StatusForbidden {
		t.Fatalf("terminal agents are off by default: %v", err)
	}
	s.Cfg.Agent.Browser.TerminalAgents = true
	resp, err := s.browser(ctx, "snapshot", BrowserRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resp.Page.Text, "eyJhbGci") || len(resp.Redacted) == 0 {
		t.Errorf("the page text must be redacted: %+v", resp)
	}
	if _, err := s.browser(ctx, "click", BrowserRequest{Ref: "e3"}); status(err) != http.StatusForbidden || !strings.Contains(err.Error(), "control: allow") {
		t.Fatalf("ask mode can't ask a terminal agent's user: %v", err)
	}
	s.Cfg.Agent.Browser.Control = "allow"
	if _, err := s.browser(ctx, "click", BrowserRequest{Ref: "e3"}); err != nil {
		t.Fatal(err)
	}
	if f.got() != "click e3" {
		t.Errorf("calls = %s", f.got())
	}
}

func TestBrowserAsksOncePerChat(t *testing.T) {
	s, f, chat := browserServer(t, "ask")
	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		_, err := s.browser(ctx, "click", BrowserRequest{Conversation: chat, Ref: "e3"})
		done <- err
	}()
	var ap agentrun.PendingApproval
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := s.Agent.Pending(); len(p) == 1 {
			ap = p[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ap.Kind != "browser" || ap.Summary != `Click button "Save profile"` {
		t.Fatalf("approval = %+v", ap)
	}
	if f.got() != "" {
		t.Fatal("clicked before the user answered")
	}
	if err := s.Agent.Answer(ap.ID, agentrun.AllowChat); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Allowed for the chat: no second question.
	if _, err := s.browser(ctx, "type", BrowserRequest{Conversation: chat, Ref: "e3", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if len(s.Agent.Pending()) != 0 || f.got() != "click e3|type e3 hello" {
		t.Errorf("pending %v, calls %s", s.Agent.Pending(), f.got())
	}
	// The banner names the agent and the action.
	if len(f.pushed) == 0 || f.pushed[0]["type"] != "control" || f.pushed[0]["agent"] != "Claude Code" {
		t.Errorf("pushed = %v", f.pushed)
	}
}

func TestBrowserDenied(t *testing.T) {
	s, f, chat := browserServer(t, "ask")
	done := make(chan error, 1)
	go func() {
		_, err := s.browser(context.Background(), "type", BrowserRequest{Conversation: chat, Ref: "e9", Text: "hunter2"})
		done <- err
	}()
	var ap agentrun.PendingApproval
	for i := 0; i < 500 && ap.ID == ""; i++ {
		if p := s.Agent.Pending(); len(p) == 1 {
			ap = p[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	if strings.Contains(ap.Summary, "hunter2") || !strings.Contains(ap.Summary, "hidden field") {
		t.Errorf("a secret must not appear in the question: %q", ap.Summary)
	}
	_ = s.Agent.Answer(ap.ID, agentrun.Deny)
	if err := <-done; status(err) != http.StatusForbidden {
		t.Fatalf("err = %v", err)
	}
	if f.got() != "" {
		t.Errorf("a denied action ran: %s", f.got())
	}
}

func TestBrowserOrigins(t *testing.T) {
	s, f, chat := browserServer(t, "allow")
	ctx := context.Background()
	if _, err := s.browser(ctx, "navigate", BrowserRequest{Conversation: chat, URL: "https://evil.example/x"}); status(err) != http.StatusForbidden {
		t.Fatalf("other sites must be refused: %v", err)
	}
	if _, err := s.browser(ctx, "navigate", BrowserRequest{Conversation: chat, URL: "file:///etc/passwd"}); status(err) != http.StatusForbidden {
		t.Fatalf("file URLs must be refused: %v", err)
	}
	if _, err := s.browser(ctx, "navigate", BrowserRequest{Conversation: chat, URL: "/settings"}); err != nil {
		t.Fatal(err)
	}
	if f.got() != "navigate http://localhost:5173/settings" {
		t.Errorf("calls = %s", f.got())
	}
	s.Cfg.Agent.Browser.Origins = []string{"http://localhost:8080"}
	if _, err := s.browser(ctx, "navigate", BrowserRequest{Conversation: chat, URL: "http://localhost:8080/docs"}); err != nil {
		t.Fatalf("configured origins are allowed: %v", err)
	}
	// The page went somewhere else (a link): no clicking there.
	f.url = "https://payments.example/checkout"
	if _, err := s.browser(ctx, "click", BrowserRequest{Conversation: chat, Ref: "e3"}); status(err) != http.StatusForbidden || !strings.Contains(err.Error(), "outside the app") {
		t.Fatalf("err = %v", err)
	}
	// The user is clicking: the agent waits.
	f.url = "http://localhost:5173/"
	f.busy = `button "Cancel"`
	if _, err := s.browser(ctx, "click", BrowserRequest{Conversation: chat, Ref: "e3"}); status(err) != http.StatusConflict {
		t.Fatalf("err = %v", err)
	}
}

func TestBrowserReplayUsesUserSteps(t *testing.T) {
	s, f, chat := browserServer(t, "allow")
	now := time.Now()
	s.St.AddAction(model.Action{TabID: "T1", Time: now, Type: "click", Target: `button "Save profile"`, Selector: "#save"})
	s.St.AddAction(model.Action{TabID: "T1", Time: now, Type: "click", Target: `button "Agent"`, Selector: "#x", By: "agent"})
	resp, err := s.browser(context.Background(), "replay", BrowserRequest{Conversation: chat, Steps: 5})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.got(); got != `replay button "Refresh"|replay button "Save profile"` {
		t.Errorf("replayed %s (the agent's own clicks must be skipped)", got)
	}
	if len(resp.Steps) != 2 {
		t.Errorf("steps = %+v", resp.Steps)
	}
}

func TestShowResult(t *testing.T) {
	s, _, chat := browserServer(t, "ask")
	_, err := s.browser(context.Background(), "result", BrowserRequest{Conversation: chat, Summary: "dob is sent as ISO now",
		Checks: []agentrun.Check{{Check: "PATCH /api/profile → 200", OK: true}}})
	if err != nil {
		t.Fatal(err)
	}
	c := s.Agent.Chat("T1")
	last := c.Events[len(c.Events)-1]
	if last.Type != "result" || last.After == "" || len(last.Checks) != 1 || !last.Checks[0].OK {
		t.Fatalf("result = %+v", last)
	}
	src, err := s.ShotDataURL(last.After)
	if err != nil || !strings.HasPrefix(src, "data:image/jpeg;base64,") {
		t.Errorf("shot = %q, %v", src, err)
	}
	if _, err := s.browser(context.Background(), "result", BrowserRequest{Summary: "x"}); err == nil {
		t.Error("terminal agents have no result card")
	}
}

func TestRestartBackend(t *testing.T) {
	s, _, chat := browserServer(t, "ask")
	ctx := context.Background()
	if _, err := s.browser(ctx, "restart", BrowserRequest{Conversation: chat}); err == nil || !strings.Contains(err.Error(), "devpeek run") {
		t.Fatalf("no run service: %v", err)
	}
	// A `devpeek run` process polls for commands.
	polled := make(chan RunControlResponse, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.runControlPoll(rec, httptest.NewRequest("GET", "/v1/backend/control?instance=i1&service=api&command=go+run+.", nil))
		var r RunControlResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &r)
		polled <- r
	}()
	for i := 0; i < 200; i++ {
		s.runs().mu.Lock()
		n := len(s.runs().insts)
		s.runs().mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.browser(ctx, "restart", BrowserRequest{Conversation: chat})
		done <- err
	}()
	var ap agentrun.PendingApproval
	for i := 0; i < 500 && ap.ID == ""; i++ {
		if p := s.Agent.Pending(); len(p) == 1 {
			ap = p[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ap.Kind != "command" || ap.Summary != `Restart the backend "api"` || ap.Detail != "go run ." {
		t.Fatalf("approval = %+v", ap)
	}
	_ = s.Agent.Answer(ap.ID, agentrun.Allow)
	r := <-polled
	if r.Restart == "" {
		t.Fatal("the run process didn't get the restart")
	}
	rec := httptest.NewRecorder()
	body, _ := json.Marshal(RunAck{Instance: "i1", Restart: r.Restart})
	s.runControlAck(rec, httptest.NewRequest("POST", "/v1/backend/control/ack", strings.NewReader(string(body))))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A page the agent just reloaded gets a fresh panel: it asks for the banner
// and keeps showing that the agent is using the tab.
func TestBannerSurvivesReload(t *testing.T) {
	s, f, chat := browserServer(t, "allow")
	ctx := context.Background()
	if _, err := s.browser(ctx, "navigate", BrowserRequest{Conversation: chat, Reload: true}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n := len(f.pushed)
	f.mu.Unlock()
	if n < 2 {
		t.Fatalf("the banner should be pushed again after the reload, pushed %d", n)
	}
	light, _ := json.Marshal(map[string]any{"light": true})
	out, err := s.PanelAgent(ctx, "T1", "state", light, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctl, _ := out.(map[string]any)["control"].(map[string]any)
	if ctl["type"] != "control" || ctl["what"] != "Reload the page" {
		t.Fatalf("state after the agent's reload: control = %v", ctl)
	}
	// Some seconds later, a reload by the user shows no banner.
	s.ctlMu.Lock()
	note := s.ctlLast["T1"]
	note.at = note.at.Add(-ctlFresh)
	s.ctlLast["T1"] = note
	s.ctlMu.Unlock()
	out, _ = s.PanelAgent(ctx, "T1", "state", light, nil)
	if _, ok := out.(map[string]any)["control"]; ok {
		t.Fatal("a stale banner must not come back")
	}
}
