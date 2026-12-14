package capture

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/moment"
	"github.com/dineshanjana/devpeek/internal/store"
)

type countingHandler struct{ calls atomic.Int32 }

func (h *countingHandler) PanelOpen(context.Context, string, *moment.Element) (any, error) {
	h.calls.Add(1)
	return nil, nil
}
func (h *countingHandler) PanelSend(context.Context, string, PanelSend) (any, error) {
	h.calls.Add(1)
	return nil, nil
}
func (h *countingHandler) ResolveElement(context.Context, *moment.Element) {}
func (h *countingHandler) PanelAgent(context.Context, string, string, json.RawMessage, *moment.Element) (any, error) {
	h.calls.Add(1)
	return nil, nil
}

func panelManager(h PanelHandler, opts Options) *Manager {
	opts.Panel = h
	m := New(nil, store.New(store.Limits{}), config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)), opts)
	m.sessions["S1"] = &session{id: "S1", targetID: "T1", tabID: "T1", typ: "page", ready: make(chan struct{})}
	return m
}

func ctxCreated(id int, name, typ, frame string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"context": map[string]any{
		"id": id, "name": name, "auxData": map[string]any{"isDefault": typ == "default", "type": typ, "frameId": frame},
	}})
	return b
}

// The panel's bridge must only accept calls from Devpeek's own isolated
// world in the top frame: never from the page's main world, an iframe, or a
// world with another name.
func TestPanelBridgeOnlyFromDevpeekWorld(t *testing.T) {
	h := &countingHandler{}
	m := panelManager(h, Options{})
	for _, c := range []json.RawMessage{
		ctxCreated(1, "", "default", "T1"),          // the page's main world
		ctxCreated(2, panelWorld, "isolated", "F2"), // an iframe's Devpeek world
		ctxCreated(3, "other", "isolated", "T1"),    // someone else's world
		ctxCreated(4, panelWorld, "default", "T1"),  // wrong type
		ctxCreated(5, panelWorld, "isolated", "T1"), // the real one
	} {
		m.contextEvent("S1", "Runtime.executionContextCreated", c)
	}
	if got := m.panelContext("S1"); got != 5 {
		t.Fatalf("panel context = %d, want 5", got)
	}
	open := `{"id":1,"op":"open"}`
	for _, ctx := range []int{0, 1, 2, 3, 4} {
		m.panelCalled(context.Background(), "S1", ctx, open)
	}
	if n := h.calls.Load(); n != 0 {
		t.Fatalf("handler called %d times from foreign contexts", n)
	}
	// Malformed or oversized payloads from the right world are dropped too.
	for _, p := range []string{"", "not json", `{"op":"open"}`, `{"id":1}`, `{"id":1,"op":"open","pad":"` + strings.Repeat("x", maxPanelCall) + `"}`} {
		m.panelCalled(context.Background(), "S1", 5, p)
	}
	if n := h.calls.Load(); n != 0 {
		t.Fatalf("handler called for a malformed payload")
	}
	// The context goes away on navigation.
	m.contextEvent("S1", "Runtime.executionContextsCleared", nil)
	if got := m.panelContext("S1"); got != 0 {
		t.Errorf("context kept after clear: %d", got)
	}
	m.contextEvent("S1", "Runtime.executionContextCreated", ctxCreated(9, panelWorld, "isolated", "T1"))
	destroyed, _ := json.Marshal(map[string]any{"executionContextId": 9})
	m.contextEvent("S1", "Runtime.executionContextDestroyed", destroyed)
	if got := m.panelContext("S1"); got != 0 {
		t.Errorf("context kept after destroy: %d", got)
	}
}

func TestPanelOffInAttachedBrowser(t *testing.T) {
	h := &countingHandler{}
	if !panelManager(h, Options{}).panelOn() {
		t.Error("panel should be on in the managed browser")
	}
	if panelManager(h, Options{Attached: true}).panelOn() {
		t.Error("panel must stay off in the user's own browser")
	}
	if panelManager(nil, Options{}).panelOn() {
		t.Error("panel on without a handler")
	}
}

func TestParseElement(t *testing.T) {
	raw := json.RawMessage(`{"tag":"span","classes":["a","b","c","d","e","f","g","h","i","j"],"text":"` + strings.Repeat("x", 900) +
		`","rect":{"x":1,"y":2,"w":3,"h":4},"viewport":{"w":1280,"h":720,"dpr":2},` +
		`"component":{"framework":"react","name":"TotalCard","stack":"Error\n at TotalCard (http://x/src/T.tsx:4:5)",` +
		`"parents":[{"name":"A"},{"name":"B"},{"name":"C"},{"name":"D"}]}}`)
	el, err := parseElement(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(el.Classes) != 8 || len([]rune(el.Text)) > 401 || el.Rect.W != 3 || el.Viewport.DPR != 2 {
		t.Errorf("limits not applied: %+v", el)
	}
	c := el.Component
	if c == nil || c.Name != "TotalCard" || !strings.Contains(c.Stack, "T.tsx:4:5") || len(c.Parents) != 3 {
		t.Errorf("component = %+v", c)
	}
	if el, err := parseElement(json.RawMessage(`{"tag":"div","component":{"framework":""}}`)); err != nil || el.Component != nil {
		t.Errorf("empty component kept: %+v %v", el, err)
	}
	if _, err := parseElement(json.RawMessage(`{"error":"boom"}`)); err == nil {
		t.Error("error description accepted")
	}
}

// The launcher badge counts each failed request once, although a request
// emits several events after it finishes, and counts page errors apart.
func TestBadgeCountsEachFailureOnce(t *testing.T) {
	m := panelManager(&countingHandler{}, Options{})
	failed := &model.Request{ID: 6, TabID: "T1", Method: "GET", Path: "/api/categories",
		Status: 404, State: model.StateFinished, ResourceType: "fetch"}
	req := store.Event{Kind: store.KindRequest, Request: failed}
	exc := store.Event{Kind: store.KindConsole, Console: &model.ConsoleEntry{TabID: "T1", Source: "exception", Text: "TypeError: x"}}
	ok200 := store.Event{Kind: store.KindRequest, Request: &model.Request{ID: 7, TabID: "T1", Status: 200, State: model.StateFinished, ResourceType: "fetch"}}
	script := store.Event{Kind: store.KindRequest, Request: &model.Request{ID: 8, TabID: "T1", Status: 404, State: model.StateFinished, ResourceType: "script"}}

	var last failCount
	for _, ev := range []store.Event{req, req, req, ok200, script, exc} {
		if _, n, _, ok := m.countFailure(ev); ok {
			last = n
		}
	}
	if last != (failCount{Requests: 1, Errors: 1}) {
		t.Fatalf("badge = %+v, want 1 request and 1 error", last)
	}
	if _, _, text, _ := m.countFailure(store.Event{Kind: store.KindRequest, Request: &model.Request{ID: 9, TabID: "T1",
		Method: "POST", Path: "/api/save", Status: 500, State: model.StateFinished, ResourceType: "xhr"}}); text != "POST /api/save → 500" {
		t.Errorf("badge text = %q", text)
	}
}

// After a moment is sent, the next one starts without an element.
func TestSendClearsPickedElement(t *testing.T) {
	m := panelManager(&countingHandler{}, Options{})
	m.panel.picked["T1"] = &moment.Element{Tag: "span"}
	if _, err := m.panelOp(context.Background(), "S1", "T1", panelCallMsg{ID: 1, Op: "send"}); err != nil {
		t.Fatal(err)
	}
	if m.panel.picked["T1"] != nil {
		t.Error("picked element kept after send")
	}
}
