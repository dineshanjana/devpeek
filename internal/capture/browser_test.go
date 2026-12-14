package capture

import (
	"os"
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Only the page reports the agent's inputs produce are the agent's: a user
// who clicks while the agent works keeps their step.
func TestNoteInputSeparatesAgentAndUser(t *testing.T) {
	m := &Manager{sessions: map[string]*session{}}
	s := &session{id: "S1", tabID: "TAB1", typ: "page"}
	m.sessions[s.id] = s
	by := func(typ, target string) string {
		a := model.Action{Type: typ, Target: target}
		m.noteInput(s.id, &a)
		return a.By
	}

	// The agent clicks Save: the click and the form submit it causes are its.
	m.markAgent(s, "click")
	if got := by("click", "Save"); got != "agent" {
		t.Fatalf("agent click: by %q", got)
	}
	if got := by("submit", "form"); got != "agent" {
		t.Fatalf("submit after the agent's click: by %q", got)
	}
	if !m.agentLoad("TAB1") {
		t.Fatal("a page load right after the agent's click should be the agent's")
	}

	// Within the same window, the user clicks something else: it's theirs,
	// and so is what follows from it.
	if got := by("click", "Load team"); got != "" {
		t.Fatalf("user click during the agent's window: by %q", got)
	}
	if got := by("change", "checkbox"); got != "" {
		t.Fatalf("change after the user's click: by %q", got)
	}
	if m.agentLoad("TAB1") {
		t.Fatal("a page load right after the user's click should be the user's")
	}
	if what, busy := m.UserBusy("TAB1"); !busy || what != "checkbox" {
		t.Fatalf("UserBusy = %q, %v; want the user's last input", what, busy)
	}

	// The agent's direct value change (a select) owes one change report.
	m.markAgent(s, "click", "change")
	by("click", "Country")
	if got := by("change", "Country"); got != "agent" {
		t.Fatalf("agent's select change: by %q", got)
	}
	if got := by("key", "field"); got != "" {
		t.Fatalf("key press nobody expected: by %q", got)
	}
	// Owed reports expire with the window.
	m.markAgent(s, "key")
	s.agentUntil = s.agentUntil.Add(-agentWindow * 2)
	if got := by("key", "field"); got != "" {
		t.Fatalf("expired expectation: by %q", got)
	}
}

// While the panel is hidden for a screenshot, clicks meant for it must not
// reach the page; the agent's own click under the panel must.
func TestPanelHiddenForScreenshotShieldsClicks(t *testing.T) {
	if !strings.Contains(panelScript, `mask.classList.toggle("shield", !!on && !passThrough)`) ||
		!strings.Contains(panelScript, ".mask.shield { pointer-events: auto; }") {
		t.Fatal("the panel no longer shields clicks while hidden for a screenshot")
	}
	src, err := os.ReadFile("browser.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "__devpeekPanelCapture(true, null, true)") {
		t.Fatal("the agent's click under the panel must hide it without the shield")
	}
	src, err = os.ReadFile("panel.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `__devpeekPanelCapture(true, " + arg + ")"`) {
		t.Fatal("screenshots must hide the panel with the shield (no passThrough)")
	}
}
