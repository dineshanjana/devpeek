package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/agentrun"
	"github.com/dineshanjana/devpeek/internal/moment"
)

// PanelAgent handles the panel's chat with the user's coding agent.
func (s *Server) PanelAgent(ctx context.Context, tab, op string, args json.RawMessage, att *moment.Attach) (any, error) {
	if s.Agent == nil {
		return nil, errors.New("chatting with an agent from the panel is turned off (agent.chat in the config)")
	}
	host := s.tabHost(tab)
	decode := func(v any) error {
		if len(args) == 0 {
			return nil
		}
		if err := json.Unmarshal(args, v); err != nil {
			return errors.New("invalid message")
		}
		return nil
	}
	switch op {
	case "state":
		var in struct {
			Light bool `json:"light"` // only the chat: no agent detection (runs on every page load)
		}
		_ = decode(&in)
		if in.Light {
			out := map[string]any{"chat": s.Agent.Chat(tab)}
			if c := s.recentControl(tab); c != nil {
				out["control"] = c
			}
			return out, nil
		}
		return s.Agent.State(ctx, tab, host), nil
	case "setAgent":
		var in struct {
			ID string `json:"id"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		if err := s.Agent.SetAgent(tab, in.ID); err != nil {
			return nil, err
		}
		return s.Agent.State(ctx, tab, host), nil
	case "setProject":
		var in struct {
			Path string `json:"path"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		if host == "" {
			return nil, errors.New("this tab has no app address")
		}
		if _, err := s.Agent.SetProject(host, in.Path); err != nil {
			return nil, err
		}
		return s.Agent.State(ctx, tab, host), nil
	case "new":
		s.Agent.Forget(tab)
		return s.Agent.State(ctx, tab, host), nil
	case "stop":
		return s.Agent.Stop(tab), nil
	case "answer":
		var in struct {
			ID       string `json:"id"`
			Decision string `json:"decision"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		return true, s.Agent.Answer(in.ID, in.Decision)
	case "shot":
		var in struct {
			ID string `json:"id"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		src, err := s.ShotDataURL(in.ID)
		if err != nil {
			return nil, err
		}
		return map[string]string{"src": src}, nil
	case "send":
		var in struct {
			Text       string   `json:"text"`
			Context    bool     `json:"context"` // attach the page context (first message)
			Screenshot bool     `json:"screenshot"`
			Sizes      bool     `json:"sizes"`
			Exclude    []string `json:"exclude"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		return s.agentSend(ctx, tab, host, agentInput{Text: in.Text, Context: in.Context, Screenshot: in.Screenshot, Sizes: in.Sizes, Exclude: in.Exclude}, att)
	}
	return nil, fmt.Errorf("unknown agent operation %q", op)
}

type agentInput struct {
	Text       string
	Context    bool // attach the page context (first message)
	Screenshot bool
	Sizes      bool
	Exclude    []string
}

// agentSend sends the user's message to the agent, with a moment attached
// when it's the first message or the user attached something.
func (s *Server) agentSend(ctx context.Context, tab, host string, in agentInput, att *moment.Attach) (any, error) {
	text := strings.TrimSpace(in.Text)
	el := att.El()
	attached := el != nil || att.Draw() != nil || att.Rec() != nil
	if text == "" && !attached {
		return nil, errors.New("write a message first")
	}
	if len([]rune(text)) > 4000 {
		return nil, errors.New("the message is too long (4,000 characters at most)")
	}
	msg := agentrun.Message{Tab: tab, Host: host, Text: text, Display: text}
	if t, ok := s.St.Tab(tab); ok {
		msg.Origin = originOf(t.URL)
	}
	shot := in.Screenshot && s.Cfg.Agent.ScreenshotMode() != "never"
	if (in.Context || attached || shot || in.Sizes) && s.momentsEnabled() {
		m, img, err := s.buildMoment(ctx, momentInput{
			Tab: tab, Note: text, Attach: att, Screenshot: shot, Sizes: in.Sizes, Exclude: in.Exclude, Source: "panel", Dest: moment.ToPanel,
		})
		if err != nil {
			return nil, err
		}
		if shot {
			momentShots.Store(true)
		}
		if _, err := s.Moments.Add(m, img); err != nil {
			return nil, err
		}
		body := text
		if body == "" {
			body = "Look at what I " + attachedWhat(m) + "."
		}
		msg.Text = body + "\n\n" + moment.Markdown(*m, time.Now())
		msg.Image = m.Screenshot
		for _, im := range m.Images {
			if im.File != "" {
				msg.Images = append(msg.Images, im.File)
			}
		}
		msg.Attach = s.momentLabels(m)
		if msg.Display == "" {
			msg.Display = "(" + attachedWhat(m) + ")"
		}
	}
	id, err := s.Agent.Send(ctx, msg)
	if err != nil {
		return nil, err
	}
	return map[string]any{"chat": id}, nil
}

// attachedWhat is "pointed at", "drew", "recorded" or a mix, for a message
// without text.
func attachedWhat(m *moment.Moment) string {
	var parts []string
	if m.Element != nil {
		parts = append(parts, "pointed at")
	}
	if len(m.Marks) > 0 {
		parts = append(parts, "drew on the page")
	}
	if m.Recording != nil {
		parts = append(parts, "recorded")
	}
	if len(parts) == 0 {
		return "attached"
	}
	return strings.Join(parts, " and ")
}

// momentLabels lists what a moment carries, for the user's chat bubble.
func (s *Server) momentLabels(m *moment.Moment) []string {
	var out []string
	switch {
	case m.Screenshot != "" && len(m.Marks) > 0:
		out = append(out, fmt.Sprintf("drawing · %d %s", len(m.Marks), plural2(len(m.Marks), "mark", "marks")))
	case m.Screenshot != "":
		out = append(out, "screenshot")
	}
	if r := m.Recording; r != nil {
		steps := 0
		for _, st := range r.Steps {
			if st.Kind == moment.StepAction {
				steps++
			}
		}
		out = append(out, fmt.Sprintf("recording · %d %s · %s", steps, plural2(steps, "step", "steps"), offset(r.End.Sub(r.Start))))
	}
	sizes := 0
	for _, im := range m.Images {
		if im.Kind == moment.ImageSize {
			sizes++
		}
	}
	if sizes > 0 {
		out = append(out, "phone, tablet, desktop")
	}
	if e := m.Element; e != nil {
		l := "<" + e.Tag + ">"
		if c := e.Component; c != nil && c.Location() != "" {
			l += " " + s.shortLocation(c.Location())
		}
		out = append(out, l)
	}
	failed := 0
	for _, r := range m.Requests {
		if r.Why == "failed" {
			failed++
		}
	}
	switch {
	case failed == 1:
		out = append(out, "1 failed request")
	case failed > 1:
		out = append(out, fmt.Sprintf("%d failed requests", failed))
	}
	if n := len(m.Requests) - failed; n > 0 {
		out = append(out, fmt.Sprintf("%d related request%s", n, plural(n)))
	}
	if n := len(m.Console); n > 0 {
		out = append(out, fmt.Sprintf("%d console message%s", n, plural(n)))
	}
	return out
}

func plural2(n int, one, many string) string { return pluralWord(n, one, many) }

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// tabHost is the host:port of the page in a tab ("localhost:5173").
func (s *Server) tabHost(tab string) string {
	t, ok := s.St.Tab(tab)
	if !ok {
		return ""
	}
	u, err := url.Parse(t.URL)
	if err != nil {
		return ""
	}
	return u.Host
}

// ---- HTTP ----

func (s *Server) agentsList(w http.ResponseWriter, r *http.Request) {
	if s.Agent == nil {
		writeErr(w, http.StatusNotImplemented, "the panel chat is turned off")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": s.Agent.Agents(r.Context())})
}

func (s *Server) chatsList(w http.ResponseWriter, r *http.Request) {
	if s.Agent == nil {
		writeErr(w, http.StatusNotImplemented, "the panel chat is turned off")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"chats": s.Agent.Chats()})
}

func (s *Server) approvalsList(w http.ResponseWriter, r *http.Request) {
	if s.Agent == nil {
		writeErr(w, http.StatusNotImplemented, "the panel chat is turned off")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": s.Agent.Pending()})
}

// approvalAnswer answers a question from the terminal.
func (s *Server) approvalAnswer(w http.ResponseWriter, r *http.Request) {
	if s.Agent == nil {
		writeErr(w, http.StatusNotImplemented, "the panel chat is turned off")
		return
	}
	var in struct {
		Decision string `json:"decision"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.Agent.Answer(r.PathValue("id"), in.Decision); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// approvalRequest is called by the PreToolUse hook (`devpeek agent
// approve`) for every tool call of a panel chat. It blocks until the user
// answers in the panel.
func (s *Server) approvalRequest(w http.ResponseWriter, r *http.Request) {
	if s.Agent == nil {
		writeJSON(w, http.StatusOK, agentrun.Decision{Decision: agentrun.Deny, Reason: "the Devpeek panel chat is turned off"})
		return
	}
	var in agentrun.ApprovalRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	writeJSON(w, http.StatusOK, s.Agent.Approve(r.Context(), in))
}
