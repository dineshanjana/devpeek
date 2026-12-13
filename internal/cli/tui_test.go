package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
)

type fakeSource struct {
	reqs   []api.RequestSummary
	resets int
}

func (f *fakeSource) Requests(context.Context) ([]api.RequestSummary, error) { return f.reqs, nil }
func (f *fakeSource) Tabs(context.Context) ([]model.Tab, error) {
	return []model.Tab{{ID: "T1", Type: "page", Title: "App", State: "open"}, {ID: "T2", Type: "page", Title: "Admin", State: "open"}}, nil
}
func (f *fakeSource) Endpoints(context.Context) ([]endpoints.Endpoint, error) {
	return []endpoints.Endpoint{{Method: "PATCH", Host: "localhost:8080", Pattern: "/api/profile", Calls: 3, Errors: 2, LastStatus: 500, LastID: 2}}, nil
}
func (f *fakeSource) Detail(_ context.Context, id uint64) (*api.DetailResponse, error) {
	return &api.DetailResponse{Item: model.Request{ID: id, Method: "PATCH", URL: "http://localhost:8080/api/profile", Status: 500, State: model.StateFinished,
		RequestHeaders: model.Headers{"Content-Type": "application/json"},
		RequestBody:    model.Body{State: model.BodyCaptured, Text: `{"dob":"10-12-1995"}`},
		ResponseBody:   model.Body{State: model.BodyCaptured, Text: `{"error":"invalid date"}`}}}, nil
}
func (f *fakeSource) Status(context.Context) (api.StatusResponse, error) {
	var st api.StatusResponse
	st.Browser.State = "connected"
	return st, nil
}
func (f *fakeSource) Reset(context.Context) error { f.resets++; return nil }
func (f *fakeSource) Stream(ctx context.Context, fn func(string, []byte)) error {
	<-ctx.Done()
	return nil
}

func sampleReqs() []api.RequestSummary {
	t := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	return []api.RequestSummary{
		{ID: 1, Time: t, Method: "GET", URL: "http://localhost:3000/", Type: "Document", Status: 200, State: model.StateFinished, TabID: "T1"},
		{ID: 2, Time: t, Method: "PATCH", URL: "http://localhost:8080/api/profile", Type: "Fetch", Status: 500, State: model.StateFinished, TabID: "T1"},
		{ID: 3, Time: t, Method: "GET", URL: "http://localhost:8080/api/users", Type: "Fetch", Status: 200, State: model.StateFinished, TabID: "T2"},
		{ID: 4, Time: t, Method: "GET", URL: "http://localhost:3000/app.js", Type: "Script", State: model.StateFailed, Error: "net::ERR_ABORTED", TabID: "T1"},
	}
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func newTestTUI(t *testing.T) (*tuiModel, *fakeSource) {
	t.Helper()
	src := &fakeSource{reqs: sampleReqs()}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := newTUI(ctx, src)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	reqs, _ := src.Requests(ctx)
	m.Update(tuiLoadedMsg{reqs: reqs})
	tabs, _ := src.Tabs(ctx)
	m.Update(tuiTabsMsg(tabs))
	return m, src
}

// run executes a command and feeds its message back, like the runtime.
func run(m *tuiModel, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if msg := cmd(); msg != nil {
		if _, ok := msg.(tea.BatchMsg); ok {
			return
		}
		m.Update(msg)
	}
}

func TestTUIListAndFollow(t *testing.T) {
	m, _ := newTestTUI(t)
	out := m.render()
	for _, want := range []string{"1 Requests", "2 Errors (2)", "/api/profile", "CANCEL", "● live"} {
		if !strings.Contains(out, want) {
			t.Fatalf("render missing %q:\n%s", want, out)
		}
	}
	if m.selectedID() != 4 {
		t.Fatalf("follow mode should select newest, got #%d", m.selectedID())
	}
	m.Update(key("up"))
	if m.selectedID() != 3 || m.follow {
		t.Fatalf("up should select #3 and pause, got #%d follow=%v", m.selectedID(), m.follow)
	}
	data, _ := json.Marshal(api.RequestSummary{ID: 5, Method: "POST", URL: "http://localhost:8080/api/save", Status: 201, State: model.StateFinished, TabID: "T1"})
	m.Update(tuiStreamMsg{event: "request", data: data})
	if m.selectedID() != 3 {
		t.Fatal("paused view must not jump to new requests")
	}
	if !strings.Contains(m.render(), "/api/save") {
		t.Fatal("streamed request not shown")
	}
	m.Update(key("G"))
	if m.selectedID() != 5 || !m.follow {
		t.Fatalf("G should follow newest, got #%d", m.selectedID())
	}
}

func TestTUIFilters(t *testing.T) {
	m, _ := newTestTUI(t)
	m.Update(key("2"))
	if got := len(m.visible()); got != 2 {
		t.Fatalf("errors view: %d rows, want 2", got)
	}
	m.Update(key("1"))
	m.Update(key("f"))
	if got := len(m.visible()); got != 2 {
		t.Fatalf("fetch/XHR filter: %d rows, want 2", got)
	}
	m.Update(key("f"))
	m.Update(key("t")) // first page tab: T1
	if m.tabFilter != "T1" || len(m.visible()) != 3 {
		t.Fatalf("tab filter %q rows %d", m.tabFilter, len(m.visible()))
	}
	m.Update(key("t"))
	m.Update(key("t")) // back to all
	if m.tabFilter != "" {
		t.Fatalf("tab filter should cycle back to all, got %q", m.tabFilter)
	}
	m.Update(key("/"))
	for _, r := range "users" {
		m.Update(key(string(r)))
	}
	m.Update(key("enter"))
	if vis := m.visible(); len(vis) != 1 || m.reqs[vis[0]].ID != 3 {
		t.Fatalf("search: %v", vis)
	}
	if !strings.Contains(m.render(), "search: users") {
		t.Fatal("search not shown in header")
	}
	m.Update(key("esc"))
	if m.search != "" {
		t.Fatal("esc should clear search")
	}
}

func TestTUIDetailAndReset(t *testing.T) {
	m, src := newTestTUI(t)
	m.Update(key("up"))
	m.Update(key("up")) // #2
	_, cmd := m.Update(key("enter"))
	if m.detailID != 2 {
		t.Fatalf("detail id %d", m.detailID)
	}
	run(m, cmd)
	out := m.render()
	for _, want := range []string{"PATCH", "invalid date", "10-12-1995", "copy as curl"} {
		if !strings.Contains(out, want) {
			t.Fatalf("detail missing %q:\n%s", want, out)
		}
	}
	_, cmd = m.Update(key("c"))
	if cmd == nil || !strings.Contains(m.flash, "copied curl") {
		t.Fatalf("copy as curl: flash=%q", m.flash)
	}
	m.Update(key("esc"))
	if m.detailID != 0 {
		t.Fatal("esc should close details")
	}

	m.Update(key("x"))
	if !m.confirmReset {
		t.Fatal("x should ask for confirmation")
	}
	_, cmd = m.Update(key("y"))
	run(m, cmd)
	if src.resets != 1 {
		t.Fatal("reset not sent")
	}
	m.Update(tuiStreamMsg{event: "reset", data: []byte(`{}`)})
	if len(m.reqs) != 0 || !strings.Contains(m.render(), "waiting for requests") {
		t.Fatal("reset event should clear the list")
	}
}

func TestTUIEndpoints(t *testing.T) {
	m, _ := newTestTUI(t)
	_, cmd := m.Update(key("3"))
	run(m, cmd)
	out := m.render()
	if !strings.Contains(out, "localhost:8080/api/profile") || !strings.Contains(out, "3 Endpoints") {
		t.Fatalf("endpoints view:\n%s", out)
	}
	_, cmd = m.Update(key("enter"))
	if m.detailID != 2 || cmd == nil {
		t.Fatalf("enter on endpoint should open its last request, got #%d", m.detailID)
	}
}

func TestTUISmallWindow(t *testing.T) {
	m, _ := newTestTUI(t)
	m.Update(tea.WindowSizeMsg{Width: 30, Height: 5})
	out := m.render()
	for i, l := range strings.Split(out, "\n") {
		if w := len([]rune(stripANSI(l))); w > 30 {
			t.Fatalf("line %d is %d wide: %q", i, w, l)
		}
	}
}

func stripANSI(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == 0x1b:
			in = true
		case in && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'):
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}
