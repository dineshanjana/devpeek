package agentrun

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// Browser control and the verify loop (Agent Mode): the daemon's browser
// endpoints call these to find a chat's tab, ask the user, and show the
// agent's result.

// note is the system note for a chat, with the browser loop when the agent
// may use the browser.
func (m *Manager) note() string {
	if m.opts.Browser == "off" {
		return systemNote
	}
	rounds := m.opts.Rounds
	if rounds <= 0 {
		rounds = 3
	}
	return systemNote + fmt.Sprintf(browserNote, rounds)
}

// ChatInfo describes a chat for the browser endpoints.
type ChatInfo struct {
	ID      string
	Tab     string
	Agent   string // display name
	Origin  string
	Project string
	Running bool
}

// Info returns a chat by ID.
func (m *Manager) Info(id string) (ChatInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.convs[id]
	if c == nil {
		return ChatInfo{}, false
	}
	return ChatInfo{ID: c.ID, Tab: c.Tab, Agent: Name(c.Agent), Origin: c.Origin, Project: c.Project, Running: c.running}, true
}

// errEnded is returned for a chat that no longer exists.
var errEnded = errors.New("this Devpeek chat has ended")

// AskBrowser asks the user before the agent acts in the page, unless the
// user already allowed browser use for this chat. It returns nil when the
// action may go ahead.
func (m *Manager) AskBrowser(ctx context.Context, id, summary, detail string) error {
	m.mu.Lock()
	c := m.convs[id]
	ok := c != nil && c.allowed["browser"]
	m.mu.Unlock()
	if c == nil {
		return errEnded
	}
	if ok {
		return nil
	}
	switch m.ask(ctx, c, &ask{kind: "browser", summary: summary, detail: detail, key: "browser"}) {
	case Allow, AllowChat:
		return nil
	}
	return errors.New("the user denied this in the Devpeek panel; don't retry it the same way, ask them instead")
}

// AskRestart asks before restarting a backend service.
func (m *Manager) AskRestart(ctx context.Context, id, service, command string) error {
	m.mu.Lock()
	c := m.convs[id]
	ok := c != nil && c.allowed["restart:"+service]
	m.mu.Unlock()
	if c == nil {
		return errEnded
	}
	if ok {
		return nil
	}
	switch m.ask(ctx, c, &ask{kind: "command", summary: "Restart the backend \"" + service + "\"", detail: command, key: "restart:" + service}) {
	case Allow, AllowChat:
		return nil
	}
	return errors.New("the user denied the restart; ask them to restart the backend themselves")
}

// LastEdit is when the agent last changed a file in the chat (zero if it
// hasn't), and the screenshot file of the latest user message.
func (m *Manager) LastEdit(id string) (time.Time, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.convs[id]
	if c == nil {
		return time.Time{}, ""
	}
	for i := len(c.events) - 1; i >= 0; i-- {
		ev := c.events[i]
		if ev.Type == "tool" && (editTools[ev.Tool] || ev.Tool == "Edit") && ev.Status == "ok" {
			return ev.Time, c.lastImage
		}
	}
	return time.Time{}, c.lastImage
}

// Check is one thing the agent verified.
type Check struct {
	Check  string `json:"check"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Result is what the agent reports at the end of the verify loop.
type Result struct {
	Summary string
	Checks  []Check
	Before  string // screenshot IDs
	After   string
}

// ShowResult adds a result card to the chat. The files the agent changed
// since the user's last message are listed from the chat itself.
func (m *Manager) ShowResult(id string, r Result) error {
	m.mu.Lock()
	c := m.convs[id]
	if c == nil {
		m.mu.Unlock()
		return errEnded
	}
	var files []string
	seen := map[string]bool{}
	for i := len(c.events) - 1; i >= 0; i-- {
		ev := c.events[i]
		if ev.Type == "user" {
			break
		}
		if ev.Type != "tool" || ev.Status != "ok" || !(editTools[ev.Tool] || ev.Tool == "Edit") {
			continue
		}
		f := ev.Summary
		if ev.path != "" {
			f = rel(c.Project, ev.path)
		}
		if f != "" && !seen[f] {
			seen[f] = true
			files = append([]string{filepath.ToSlash(f)}, files...)
		}
	}
	m.mu.Unlock()
	checks := r.Checks
	if len(checks) > 12 {
		checks = checks[:12]
	}
	for i := range checks {
		checks[i].Check = clip(checks[i].Check, 160)
		checks[i].Detail = clip(checks[i].Detail, 300)
	}
	c.emit(Event{Type: "result", Text: clip(r.Summary, 400), Checks: checks, Files: files, Before: r.Before, After: r.After})
	return nil
}
