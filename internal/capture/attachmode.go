package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dineshanjana/devpeek/internal/cdp"
)

// Attach mode: Devpeek is connected to the user's own browser. It attaches
// only to tabs the Scope allows (local dev pages, tabs it opened, extra
// hosts from config) and detaches as soon as a tab navigates elsewhere, so
// other browsing is never connected to, let alone recorded.

var scopeTypes = map[string]bool{"page": true, "service_worker": true, "shared_worker": true}

// recording reports whether events from a session should be recorded.
func (m *Manager) recording(sessionID string) bool {
	if m.opts.Scope == nil {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[sessionID]
	if s == nil || s.leaving {
		return false
	}
	if top := m.topLocked(s.tabID); top != nil && top.leaving {
		return false
	}
	return true
}

// topLocked returns the top-level session of a tab. Caller holds m.mu.
// A live session wins over one that is being detached.
func (m *Manager) topLocked(targetID string) *session {
	var leaving *session
	for _, s := range m.sessions {
		if s.parent == "" && s.targetID == targetID {
			if !s.leaving {
				return s
			}
			leaving = s
		}
	}
	return leaving
}

// maybeAttach attaches to a target if it is in scope and not attached yet.
// Safe to call from any goroutine.
func (m *Manager) maybeAttach(ctx context.Context, ti cdp.TargetInfo) {
	if m.opts.Scope == nil || !scopeTypes[ti.Type] {
		return
	}
	m.mu.Lock()
	if m.attaching[ti.TargetID] {
		m.mu.Unlock()
		return
	}
	if top := m.topLocked(ti.TargetID); top != nil && !top.leaving {
		m.mu.Unlock()
		return
	}
	if !m.pinned[ti.TargetID] && !m.opts.Scope.Allows(ti.URL) {
		m.mu.Unlock()
		return
	}
	m.attaching[ti.TargetID] = true
	m.mu.Unlock()
	go func() {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		err := m.conn.Send(c, "", "Target.attachToTarget", map[string]any{"targetId": ti.TargetID, "flatten": true}, nil)
		if err != nil {
			m.mu.Lock()
			delete(m.attaching, ti.TargetID)
			m.mu.Unlock()
			m.log.Debug("attach to tab", "err", err)
		}
	}()
}

// scopeChanged handles a URL change of a target in attach mode. It returns
// true if the tab is recorded and its title/URL may be updated.
func (m *Manager) scopeChanged(ctx context.Context, ti cdp.TargetInfo) bool {
	if !scopeTypes[ti.Type] {
		return false
	}
	m.mu.Lock()
	top := m.topLocked(ti.TargetID)
	allowed := m.pinned[ti.TargetID] || m.opts.Scope.Allows(ti.URL)
	m.mu.Unlock()
	switch {
	case top == nil || top.leaving:
		if allowed {
			m.maybeAttach(ctx, ti)
		}
		return false
	case !allowed:
		m.leave(ctx, top, "tab left local dev pages")
		return false
	}
	return true
}

// leave stops recording a tab and detaches from it. Runs on the event loop.
func (m *Manager) leave(ctx context.Context, top *session, why string) {
	m.mu.Lock()
	top.leaving = true
	var ids []string
	for id, s := range m.sessions {
		if s.tabID == top.tabID {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.corr.SessionStopped(id, why)
	}
	go func() {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = m.conn.Send(c, "", "Target.detachFromTarget", map[string]any{"sessionId": top.id}, nil)
	}()
}

// openPinned opens a new blank tab, waits until it is attached and
// recording, and then navigates, so the page load itself is captured. In
// attach mode, tabs opened this way are recorded whatever their URL.
func (m *Manager) openPinned(ctx context.Context, url string) (string, error) {
	var res struct {
		TargetID string `json:"targetId"`
	}
	if err := m.conn.Send(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &res); err != nil {
		return "", fmt.Errorf("open tab: %w", err)
	}
	m.mu.Lock()
	m.pinned[res.TargetID] = true
	m.mu.Unlock()
	m.maybeAttach(ctx, cdp.TargetInfo{TargetID: res.TargetID, Type: "page", URL: "about:blank"})

	var top *session
	deadline := time.Now().Add(10 * time.Second)
	for top == nil {
		m.mu.Lock()
		top = m.topLocked(res.TargetID)
		m.mu.Unlock()
		if top != nil {
			break
		}
		if time.Now().After(deadline) {
			return res.TargetID, errors.New("opened the tab but could not attach to it")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	select {
	case <-top.ready:
	case <-time.After(10 * time.Second):
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err := m.conn.Send(ctx, top.id, "Page.navigate", map[string]any{"url": url}, nil); err != nil {
		return res.TargetID, fmt.Errorf("navigate: %w", err)
	}
	return res.TargetID, nil
}

// leavingNavigation reports a top-frame navigation of a recorded tab to a
// page outside the scope. The local page starts that request just before
// the tab leaves, so without this check the first URL of the user's other
// browsing would be recorded.
func (m *Manager) leavingNavigation(ev cdp.Event) bool {
	if m.opts.Scope == nil || ev.Method != "Network.requestWillBeSent" {
		return false
	}
	var p cdp.RequestWillBeSent
	if json.Unmarshal(ev.Params, &p) != nil || p.Type != "Document" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[ev.SessionID]
	if s == nil || s.parent != "" || s.typ != "page" || p.FrameID != s.targetID || m.pinned[s.targetID] {
		return false
	}
	return !m.opts.Scope.Allows(p.Request.URL)
}
