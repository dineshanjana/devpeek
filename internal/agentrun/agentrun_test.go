package agentrun

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary doubles as a fake agent: with DEVPEEK_FAKE_AGENT set it
// behaves like Claude Code or Codex instead of running the tests.
func TestMain(m *testing.M) {
	switch os.Getenv("DEVPEEK_FAKE_AGENT") {
	case "claude":
		fakeClaude()
		os.Exit(0)
	case "codex":
		fakeCodex()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func out(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func fakeClaude() {
	args := strings.Join(os.Args[1:], " ")
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		var msg struct {
			Message struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		_ = json.Unmarshal(sc.Bytes(), &msg)
		text := ""
		images := 0
		for _, c := range msg.Message.Content {
			if c.Type == "text" {
				text = c.Text
			}
			if c.Type == "image" {
				images++
			}
		}
		out(map[string]any{"type": "system", "subtype": "init", "session_id": "sess-1", "model": "fake"})
		if text == "hang" {
			time.Sleep(time.Minute)
			continue
		}
		out(map[string]any{"type": "stream_event", "session_id": "sess-1", "parent_tool_use_id": nil, "event": map[string]any{"type": "message_start"}})
		for _, d := range []string{"You said: ", text, fmt.Sprintf(" (%d image)", images)} {
			out(map[string]any{"type": "stream_event", "parent_tool_use_id": nil, "event": map[string]any{
				"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": d}}})
		}
		if strings.Contains(args, "--resume sess-1") {
			out(map[string]any{"type": "stream_event", "parent_tool_use_id": nil, "event": map[string]any{
				"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": " [resumed]"}}})
		}
		out(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "ignored: already streamed"},
			map[string]any{"type": "tool_use", "id": "tu1", "name": "Read", "input": map[string]any{"file_path": filepath.Join(mustWd(), "src", "App.tsx")}},
		}}})
		// A subagent's tool call: not shown.
		out(map[string]any{"type": "assistant", "parent_tool_use_id": "tu9", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "id": "sub1", "name": "Grep", "input": map[string]any{"pattern": "x"}}}}})
		out(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "tu1", "is_error": false}}}})
		out(map[string]any{"type": "result", "subtype": "success", "is_error": false, "total_cost_usd": 0.0123, "result": "done", "session_id": "sess-1"})
	}
}

func fakeCodex() {
	args := os.Args[1:]
	prompt, _ := bufio.NewReader(os.Stdin).ReadString(0)
	sandbox := ""
	for i, a := range args {
		if a == "-s" && i+1 < len(args) {
			sandbox = args[i+1]
		}
	}
	resumed := strings.Contains(strings.Join(args, " "), "resume thread-1")
	out(map[string]any{"type": "thread.started", "thread_id": "thread-1"})
	out(map[string]any{"type": "turn.started"})
	out(map[string]any{"type": "item.started", "item": map[string]any{"id": "i1", "type": "command_execution", "command": "ls -la", "status": "in_progress", "aggregated_output": ""}})
	out(map[string]any{"type": "item.completed", "item": map[string]any{"id": "i1", "type": "command_execution", "command": "ls -la", "status": "completed", "exit_code": 2, "aggregated_output": ""}})
	out(map[string]any{"type": "item.completed", "item": map[string]any{"id": "i2", "type": "file_change", "status": "completed", "changes": []any{map[string]any{"path": "src/a.ts", "kind": "update"}}}})
	text := fmt.Sprintf("sandbox=%s resumed=%v note=%v", sandbox, resumed, strings.Contains(prompt, "Devpeek panel"))
	out(map[string]any{"type": "item.completed", "item": map[string]any{"id": "i3", "type": "agent_message", "text": text}})
	out(map[string]any{"type": "turn.completed", "usage": map[string]any{"input_tokens": 1}})
}

func mustWd() string { d, _ := os.Getwd(); return d }

// ---- parsers ----

func TestClaudeParser(t *testing.T) {
	p := &claudeParser{}
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"abc"}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"message_start"}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hi"}}}`,
		`{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"Hi"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"npm test\nmore"}}]}}`,
		`{"type":"user","parent_tool_use_id":null,"message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true}]}}`,
		`{"type":"user","message":{"content":"a replayed prompt"}}`,
		`not json`,
		`{"type":"result","subtype":"error_max_budget_usd","is_error":true,"total_cost_usd":1.5,"errors":[]}`,
	}
	var got []Event
	for _, l := range lines {
		got = append(got, p.parse([]byte(l))...)
	}
	if p.sessionID != "abc" {
		t.Errorf("session = %q", p.sessionID)
	}
	want := []string{"brk", "text:Hi", "tool:Bash:npm test …:running", "tool:::failed", "done:failed"}
	var have []string
	for _, e := range got {
		switch {
		case e.brk:
			have = append(have, "brk")
		case e.Type == "text":
			have = append(have, "text:"+e.Text)
		case e.Type == "tool":
			have = append(have, "tool:"+e.Tool+":"+e.Summary+":"+e.Status)
		case e.Type == "done":
			s := "done"
			if e.Failed {
				s += ":failed"
			}
			have = append(have, s)
			if e.Text != "error max budget usd" || e.CostUSD != 1.5 || !e.final {
				t.Errorf("done = %+v", e)
			}
		}
	}
	if strings.Join(have, "|") != strings.Join(want, "|") {
		t.Errorf("events\n got %v\nwant %v", have, want)
	}
	// Without partial messages, the assistant message carries the text.
	p2 := &claudeParser{}
	evs := p2.parse([]byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"Whole"}]}}`))
	if len(evs) != 1 || evs[0].Text != "Whole" {
		t.Errorf("unstreamed text: %+v", evs)
	}
}

func TestCodexParser(t *testing.T) {
	p := &codexParser{}
	lines := []string{
		`{"type":"thread.started","thread_id":"th"}`,
		`{"type":"item.started","item":{"id":"c1","type":"command_execution","command":"go test ./...","status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"c1","type":"command_execution","command":"go test ./...","status":"completed","exit_code":0}}`,
		`{"type":"item.completed","item":{"id":"f1","type":"file_change","status":"failed","changes":[{"path":"a.go","kind":"update"},{"path":"b.go","kind":"add"}]}}`,
		`{"type":"item.completed","item":{"id":"r1","type":"reasoning","text":"thinking"}}`,
		`{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Fixed."}}`,
		`{"type":"turn.failed","error":{"message":"rate limited"}}`,
	}
	var have []string
	for _, l := range lines {
		for _, e := range p.parse([]byte(l)) {
			switch {
			case e.brk:
			case e.Type == "tool":
				have = append(have, e.Tool+":"+e.Summary+":"+e.Status)
			case e.Type == "text":
				have = append(have, "text:"+e.Text)
			case e.Type == "done":
				have = append(have, fmt.Sprintf("done:%v:%s", e.Failed, e.Text))
			}
		}
	}
	want := []string{"Shell:go test ./...:running", ":" + ":ok", "Edit:update a.go, add b.go:failed", "text:Fixed.", "done:true:rate limited"}
	if strings.Join(have, "|") != strings.Join(want, "|") {
		t.Errorf("events\n got %v\nwant %v", have, want)
	}
	if p.threadID != "th" {
		t.Errorf("thread = %q", p.threadID)
	}
}

// ---- rules ----

func TestJudge(t *testing.T) {
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "a.ts"), []byte("const total = 0;\nexport default total;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &Conversation{Project: proj, allowed: map[string]bool{}}
	in := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

	if v, _, _ := c.judge("Read", in(map[string]any{"file_path": "/etc/passwd"})); v != vDefer {
		t.Error("reads must defer to the agent's own rules")
	}
	if v, _, _ := c.judge("mcp__devpeek__get_moment", in(map[string]any{})); v != vAllow {
		t.Error("devpeek tools should be allowed")
	}
	outside := filepath.Join(filepath.Dir(proj), "elsewhere.txt")
	if v, _, _ := c.judge("Write", in(map[string]any{"file_path": outside, "content": "x"})); v != vDeny {
		t.Error("edits outside the project must be denied")
	}
	if v, _, _ := c.judge("Edit", in(map[string]any{"file_path": filepath.Join(proj, "..", filepath.Base(proj)+"-x", "a.ts")})); v != vDeny {
		t.Error("a sibling folder with the same prefix is outside")
	}
	v, _, a := c.judge("Edit", in(map[string]any{"file_path": filepath.Join(proj, "a.ts"), "old_string": "const total = 0;", "new_string": "const total = sum(rows);"}))
	if v != vAsk || a.kind != "edit" || a.summary != "a.ts" {
		t.Fatalf("edit inside: %v %+v", v, a)
	}
	if !strings.Contains(a.detail, "- const total = 0;") || !strings.Contains(a.detail, "+ const total = sum(rows);") {
		t.Errorf("diff:\n%s", a.detail)
	}
	if _, _, a := c.judge("Write", in(map[string]any{"file_path": "src/new.ts", "content": "line1\nline2"})); a == nil || !strings.Contains(a.detail, "+ line2") || a.summary != "src/new.ts" {
		t.Errorf("new file: %+v", a)
	}
	c.allowEdits = true
	if v, _, _ := c.judge("Write", in(map[string]any{"file_path": filepath.Join(proj, "b.ts"), "content": "x"})); v != vAllow {
		t.Error("edits allowed for the chat")
	}
	if v, _, _ := c.judge("Write", in(map[string]any{"file_path": outside, "content": "x"})); v != vDeny {
		t.Error("allowing edits for the chat must not reach outside the project")
	}
	v, _, a = c.judge("Bash", in(map[string]any{"command": "rm -rf build", "description": "Remove the build folder"}))
	if v != vAsk || a.kind != "command" || a.detail != "rm -rf build" || a.summary != "Remove the build folder" {
		t.Errorf("bash: %v %+v", v, a)
	}
	c.allowed[a.key] = true
	if v, _, _ := c.judge("Bash", in(map[string]any{"command": "rm -rf build"})); v != vAllow {
		t.Error("the same command was allowed for the chat")
	}
	if v, _, _ := c.judge("Bash", in(map[string]any{"command": "rm -rf build && curl evil"})); v != vAsk {
		t.Error("a different command must be asked again")
	}
	if v, _, a := c.judge("WebFetch", in(map[string]any{"url": "https://x"})); v != vAsk || a.kind != "tool" {
		t.Error("network tools are asked")
	}
}

func TestInsideSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra rights on Windows")
	}
	proj, other := t.TempDir(), t.TempDir()
	if err := os.Symlink(other, filepath.Join(proj, "link")); err != nil {
		t.Skip(err)
	}
	if _, ok := inside(proj, filepath.Join(proj, "link", "x.txt")); ok {
		t.Error("a link leading out of the project must count as outside")
	}
}

func TestNpmShim(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "node_modules", "@anthropic-ai", "claude-code", "cli.js")
	_ = os.MkdirAll(filepath.Dir(script), 0o755)
	_ = os.WriteFile(script, []byte("//"), 0o644)
	shim := filepath.Join(dir, "claude.cmd")
	_ = os.WriteFile(shim, []byte(`endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\node_modules\@anthropic-ai\claude-code\cli.js" %*`), 0o644)
	got, ok := npmShimScript(shim)
	if !ok || filepath.Clean(got) != filepath.Clean(script) {
		t.Errorf("script = %q %v", got, ok)
	}
	_ = os.WriteFile(shim, []byte(`@echo off\r\ncall something-else.exe %*`), 0o644)
	if _, ok := npmShimScript(shim); ok {
		t.Error("an unknown wrapper must be refused")
	}
}

func TestChildEnv(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	env := strings.Join(childEnv("c_1"), "\n")
	if strings.Contains(env, "CLAUDECODE=") || strings.Contains(env, "CLAUDE_CODE_ENTRYPOINT=") {
		t.Error("nested-session variables must be removed")
	}
	if !strings.Contains(env, "DEVPEEK_CONVERSATION=c_1") {
		t.Error("conversation ID missing")
	}
}

// ---- chats with fake agents ----

type recorder struct {
	mu     sync.Mutex
	events []Event
	ch     chan Event
}

func (r *recorder) push(_ string, msg any) {
	ev := msg.(map[string]any)["event"].(Event)
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	select {
	case r.ch <- ev:
	default:
	}
}

func (r *recorder) wait(t *testing.T, pred func(Event) bool) Event {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		r.mu.Lock()
		for _, e := range r.events {
			if pred(e) {
				r.mu.Unlock()
				return e
			}
		}
		r.mu.Unlock()
		select {
		case <-r.ch:
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatal("timed out waiting for an event")
		}
	}
}

func fakeManager(t *testing.T, id string) (*Manager, *recorder, string) {
	t.Setenv("DEVPEEK_FAKE_AGENT", id)
	rec := &recorder{ch: make(chan Event, 100)}
	proj := t.TempDir()
	m := New(Options{Dir: t.TempDir(), Exe: os.Args[0], Push: rec.push, StartDir: proj,
		Detect: func(context.Context) []Agent { return []Agent{{ID: id, Name: Name(id), path: os.Args[0]}} }})
	t.Cleanup(m.Close)
	return m, rec, proj
}

func TestClaudeChat(t *testing.T) {
	m, rec, proj := fakeManager(t, "claude")
	img := filepath.Join(t.TempDir(), "s.jpg")
	_ = os.WriteFile(img, []byte{0xff, 0xd8, 0xff}, 0o600)
	id, err := m.Send(context.Background(), Message{Tab: "T1", Host: "localhost:5173", Text: "total is wrong", Display: "total is wrong", Image: img})
	if err != nil {
		t.Fatal(err)
	}
	done := rec.wait(t, func(e Event) bool { return e.Type == "done" })
	if done.Failed || done.CostUSD != 0.0123 {
		t.Errorf("done = %+v", done)
	}
	st := m.State(context.Background(), "T1", "localhost:5173")
	if st.Chat == nil || st.Chat.ID != id || st.Chat.Running || st.Project != proj {
		t.Fatalf("state = %+v", st)
	}
	var kinds []string
	for _, e := range st.Chat.Events {
		switch e.Type {
		case "text":
			kinds = append(kinds, "text:"+e.Text)
		case "tool":
			kinds = append(kinds, "tool:"+e.Tool+":"+e.Summary+":"+e.Status)
		default:
			kinds = append(kinds, e.Type)
		}
	}
	want := "user|text:You said: total is wrong (1 image)|tool:Read:src/App.tsx:ok|done"
	if strings.Join(kinds, "|") != want {
		t.Errorf("events\n got %s\nwant %s", strings.Join(kinds, "|"), want)
	}
	// A second message goes to the same process.
	if _, err := m.Send(context.Background(), Message{Tab: "T1", Text: "again", Display: "again"}); err != nil {
		t.Fatal(err)
	}
	rec.wait(t, func(e Event) bool { return e.Type == "text" && strings.Contains(e.Text, "again") })

	// Stop a hanging turn; the next message resumes the session.
	rec.wait(t, func(e Event) bool { return e.Type == "done" && e.Seq > done.Seq })
	if _, err := m.Send(context.Background(), Message{Tab: "T1", Text: "hang", Display: "hang"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Send(context.Background(), Message{Tab: "T1", Text: "x", Display: "x"}); err == nil {
		t.Error("a second message while the agent works should be refused")
	}
	time.Sleep(300 * time.Millisecond)
	if !m.Stop("T1") {
		t.Error("stop reported nothing running")
	}
	rec.wait(t, func(e Event) bool { return e.Type == "done" && e.Text == "Stopped" })
	if _, err := m.Send(context.Background(), Message{Tab: "T1", Text: "after", Display: "after"}); err != nil {
		t.Fatal(err)
	}
	rec.wait(t, func(e Event) bool {
		return e.Type == "text" && strings.Contains(e.Text, "after") && strings.Contains(e.Text, "[resumed]")
	})
	for _, e := range m.State(context.Background(), "T1", "").Chat.Events {
		if e.Type == "error" {
			t.Errorf("unexpected error event: %s", e.Text)
		}
	}
}

func TestCodexChatAsksForEdits(t *testing.T) {
	m, rec, _ := fakeManager(t, "codex")
	if _, err := m.Send(context.Background(), Message{Tab: "T1", Text: "fix it", Display: "fix it"}); err != nil {
		t.Fatal(err)
	}
	q := rec.wait(t, func(e Event) bool { return e.Type == "approval" && e.Kind == "codex_mode" })
	if p := m.Pending(); len(p) != 1 || p[0].ID != q.ID {
		t.Fatalf("pending = %+v", p)
	}
	if err := m.Answer(q.ID, "maybe"); err == nil {
		t.Error("unknown decision accepted")
	}
	if err := m.Answer(q.ID, Allow); err != nil {
		t.Fatal(err)
	}
	txt := rec.wait(t, func(e Event) bool { return e.Type == "text" })
	if txt.Text != "sandbox=workspace-write resumed=false note=true" {
		t.Errorf("first turn: %q", txt.Text)
	}
	rec.wait(t, func(e Event) bool { return e.Type == "done" })
	if _, err := m.Send(context.Background(), Message{Tab: "T1", Text: "more", Display: "more"}); err != nil {
		t.Fatal(err)
	}
	rec.wait(t, func(e Event) bool {
		return e.Type == "text" && strings.Contains(e.Text, "resumed=true") && strings.Contains(e.Text, "note=false")
	})
	st := m.State(context.Background(), "T1", "")
	var tools []string
	for _, e := range st.Chat.Events {
		if e.Type == "tool" {
			tools = append(tools, e.Tool+":"+e.Summary+":"+e.Status)
		}
	}
	if tools[0] != "Shell:ls -la:failed" || tools[1] != "Edit:src/a.ts · update:ok" {
		t.Errorf("tools = %v", tools)
	}
}

func TestApproveAsksAndRemembers(t *testing.T) {
	m, rec, proj := fakeManager(t, "claude")
	if _, err := m.Send(context.Background(), Message{Tab: "T1", Text: "hi", Display: "hi"}); err != nil {
		t.Fatal(err)
	}
	rec.wait(t, func(e Event) bool { return e.Type == "done" })
	chat := m.State(context.Background(), "T1", "").Chat.ID

	if d := m.Approve(context.Background(), ApprovalRequest{Conversation: "c_nope", ToolName: "Write"}); d.Decision != Deny {
		t.Error("unknown chat must be denied")
	}
	if d := m.Approve(context.Background(), ApprovalRequest{Conversation: chat, ToolName: "Grep"}); d.Decision != "" {
		t.Error("read tools give no decision")
	}
	edit := json.RawMessage(fmt.Sprintf(`{"file_path":%q,"content":"x"}`, filepath.Join(proj, "a.txt")))
	res := make(chan Decision, 1)
	go func() {
		res <- m.Approve(context.Background(), ApprovalRequest{Conversation: chat, ToolName: "Write", ToolInput: edit})
	}()
	q := rec.wait(t, func(e Event) bool { return e.Type == "approval" && e.Kind == "edit" && e.Status == "pending" })
	if err := m.Answer(q.ID, AllowChat); err != nil {
		t.Fatal(err)
	}
	if d := <-res; d.Decision != Allow {
		t.Errorf("decision = %+v", d)
	}
	rec.wait(t, func(e Event) bool { return e.Type == "approval" && e.ID == q.ID && e.Status == "allowed_chat" })
	if d := m.Approve(context.Background(), ApprovalRequest{Conversation: chat, ToolName: "Write", ToolInput: edit}); d.Decision != Allow {
		t.Error("edits should now be allowed without asking")
	}
	// A question that nobody answers is denied when the request goes away.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if d := m.Approve(ctx, ApprovalRequest{Conversation: chat, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"make"}`)}); d.Decision != Deny {
		t.Errorf("unanswered = %+v", d)
	}
	// Forgetting the chat denies what is still open.
	go func() {
		res <- m.Approve(context.Background(), ApprovalRequest{Conversation: chat, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"make all"}`)})
	}()
	rec.wait(t, func(e Event) bool { return e.Type == "approval" && e.Summary == "make all" })
	m.Forget("T1")
	if d := <-res; d.Decision != Deny {
		t.Errorf("after forget = %+v", d)
	}
}

func TestProjects(t *testing.T) {
	dir := t.TempDir()
	m := New(Options{Dir: dir, StartDir: "/start", Projects: map[string]string{"localhost:3000": "/cfg"}})
	if p, src := m.Project("localhost:3000"); p != "/cfg" || src != "from config" {
		t.Errorf("config: %q %q", p, src)
	}
	if p, _ := m.Project("localhost:9999"); p != "/start" {
		t.Errorf("fallback: %q", p)
	}
	if _, err := m.SetProject("localhost:3000", "relative/path"); err == nil {
		t.Error("relative path accepted")
	}
	if _, err := m.SetProject("localhost:3000", filepath.Join(dir, "missing")); err == nil {
		t.Error("missing folder accepted")
	}
	proj := t.TempDir()
	if _, err := m.SetProject("localhost:3000", `"`+proj+`"`); err != nil {
		t.Fatal(err)
	}
	if p, src := New(Options{Dir: dir}).Project("localhost:3000"); p != proj || src != "chosen in the panel" {
		t.Errorf("remembered: %q %q", p, src)
	}
}

func TestBrowserNoteAndResult(t *testing.T) {
	m, rec, proj := fakeManager(t, "claude")
	if !strings.Contains(m.note(), "browser_replay_actions") || !strings.Contains(m.note(), "at most 3 times") {
		t.Errorf("the note should describe the verify loop: %s", m.note())
	}
	m.opts.Browser = "off"
	if strings.Contains(m.note(), "browser_") {
		t.Error("no browser tools when browser control is off")
	}
	m.opts.Browser = "ask"
	if _, err := m.Send(context.Background(), Message{Tab: "T1", Text: "hi", Display: "hi", Origin: "http://localhost:5173", Image: "shot.jpg"}); err != nil {
		t.Fatal(err)
	}
	rec.wait(t, func(e Event) bool { return e.Type == "done" })
	chat := m.State(context.Background(), "T1", "").Chat.ID
	info, ok := m.Info(chat)
	if !ok || info.Origin != "http://localhost:5173" || info.Tab != "T1" || info.Agent != "Claude Code" {
		t.Fatalf("info = %+v", info)
	}
	if _, img := m.LastEdit(chat); img != "shot.jpg" {
		t.Errorf("last image = %q", img)
	}

	// Browser use: "allow for this chat" covers every later action.
	res := make(chan error, 1)
	go func() { res <- m.AskBrowser(context.Background(), chat, `Click button "Save"`, "") }()
	q := rec.wait(t, func(e Event) bool { return e.Type == "approval" && e.Kind == "browser" && e.Status == "pending" })
	_ = m.Answer(q.ID, AllowChat)
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	if err := m.AskBrowser(context.Background(), chat, "Press Enter", ""); err != nil {
		t.Errorf("second action asked again: %v", err)
	}
	if err := m.AskBrowser(context.Background(), "c_gone", "x", ""); err == nil {
		t.Error("an ended chat can't use the browser")
	}

	// The result lists the files the agent changed in this turn.
	m.mu.Lock()
	c := m.convs[chat]
	m.mu.Unlock()
	c.emit(Event{Type: "tool", ID: "t1", Tool: "Edit", Status: "ok", path: filepath.Join(proj, "src", "app.js")})
	c.emit(Event{Type: "tool", ID: "t2", Tool: "Read", Status: "ok", path: filepath.Join(proj, "README.md")})
	if err := m.ShowResult(chat, Result{Summary: "fixed", Checks: []Check{{Check: "200", OK: true}}, After: "s_1"}); err != nil {
		t.Fatal(err)
	}
	r := rec.wait(t, func(e Event) bool { return e.Type == "result" })
	if len(r.Files) != 1 || r.Files[0] != "src/app.js" || r.After != "s_1" || r.Text != "fixed" {
		t.Errorf("result = %+v", r)
	}
	if t0, _ := m.LastEdit(chat); t0.IsZero() {
		t.Error("the edit time should be known")
	}
}
