package api

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/agentrun"
	"github.com/dineshanjana/devpeek/internal/moment"
)

// agentServer runs chats with an "agent" that can't start, so the test sees
// what Devpeek sent without running a real one.
func agentServer(t *testing.T) (*Server, string) {
	s, _ := momentServer(t)
	proj := t.TempDir()
	missing := filepath.Join(t.TempDir(), "no-such-agent")
	s.Agent = agentrun.New(agentrun.Options{Dir: t.TempDir(), Exe: "devpeek", StartDir: proj,
		Detect: func(context.Context) []agentrun.Agent { return []agentrun.Agent{agentrun.NewAgent("claude", missing)} }})
	t.Cleanup(s.Agent.Close)
	return s, proj
}

func TestPanelAgentSendAttachesMoment(t *testing.T) {
	s, proj := agentServer(t)
	ctx := context.Background()
	st, err := s.PanelAgent(ctx, "T1", "state", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	state := st.(agentrun.State)
	if state.Agent != "claude" || state.Project != proj || state.Chat != nil {
		t.Fatalf("state = %+v", state)
	}
	args, _ := json.Marshal(map[string]any{"text": "total is wrong", "context": true, "screenshot": true})
	if _, err := s.PanelAgent(ctx, "T1", "send", args, &moment.Attach{Element: pickedTotal}); err != nil {
		t.Fatal(err)
	}
	var chat *agentrun.ChatView
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		chat = s.Agent.Chat("T1")
		if chat != nil && !chat.Running {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if chat == nil || len(chat.Events) == 0 {
		t.Fatal("no chat")
	}
	user := chat.Events[0]
	if user.Type != "user" || user.Text != "total is wrong" {
		t.Fatalf("first event = %+v", user)
	}
	labels := strings.Join(user.Attach, "|")
	for _, want := range []string{"screenshot", "<span> src/components/TotalCard.tsx:42", "1 failed request", "console message"} {
		if !strings.Contains(labels, want) {
			t.Errorf("attachments %q miss %q", labels, want)
		}
	}
	// The agent couldn't start: the panel says so and the turn ends.
	var sawErr bool
	for _, e := range chat.Events {
		if e.Type == "error" && strings.Contains(e.Text, "couldn't start Claude Code") {
			sawErr = true
		}
	}
	if !sawErr || chat.Running {
		t.Errorf("events = %+v", chat.Events)
	}
	// The moment went to the panel chat, not the terminal queue.
	items := s.Moments.List()
	if len(items) != 1 || items[0].Destination != "panel" {
		t.Fatalf("moments = %+v", items)
	}
	if p := s.Moments.Pending(time.Time{}); len(p) != 0 {
		t.Error("a panel moment must not wait for the terminal agent")
	}
	// A follow-up without context sends only the text.
	args, _ = json.Marshal(map[string]any{"text": "and the tax?"})
	if _, err := s.PanelAgent(ctx, "T1", "send", args, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(s.Moments.List()); n != 1 {
		t.Errorf("follow-up created a moment (%d)", n)
	}
	// Light state: only the chat, no agent detection.
	light, _ := s.PanelAgent(ctx, "T1", "state", json.RawMessage(`{"light":true}`), nil)
	if light.(map[string]any)["chat"].(*agentrun.ChatView) == nil {
		t.Error("light state lost the chat")
	}
	// New chat forgets it.
	if _, err := s.PanelAgent(ctx, "T1", "new", nil, nil); err != nil {
		t.Fatal(err)
	}
	if s.Agent.Chat("T1") != nil {
		t.Error("chat kept after new")
	}
}

func TestPanelAgentRefusals(t *testing.T) {
	s, _ := agentServer(t)
	ctx := context.Background()
	if _, err := s.PanelAgent(ctx, "T1", "send", json.RawMessage(`{"text":"   "}`), nil); err == nil {
		t.Error("empty message accepted")
	}
	if _, err := s.PanelAgent(ctx, "T1", "send", json.RawMessage(`{"text":"`+strings.Repeat("x", 4001)+`"}`), nil); err == nil {
		t.Error("over-long message accepted")
	}
	if _, err := s.PanelAgent(ctx, "T1", "setProject", json.RawMessage(`{"path":"not/absolute"}`), nil); err == nil {
		t.Error("relative project accepted")
	}
	if _, err := s.PanelAgent(ctx, "T1", "bogus", nil, nil); err == nil {
		t.Error("unknown op accepted")
	}
	s.Agent = nil
	if _, err := s.PanelAgent(ctx, "T1", "state", nil, nil); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Errorf("chat off: %v", err)
	}
}
