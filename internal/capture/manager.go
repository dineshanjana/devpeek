// Package capture attaches to every browser target over CDP, enables the
// domains Devpeek needs, and routes events to the correlator, the console
// collector and the body fetcher.
package capture

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/cdp"
	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/correlate"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/moment"
	"github.com/dineshanjana/devpeek/internal/store"
)

type session struct {
	id       string
	targetID string
	tabID    string
	typ      string
	parent   string
	ready    chan struct{} // closed when domains are enabled
	leaving  bool          // detached by Devpeek because the tab left scope
	panelCtx int           // execution context of the Agent Mode panel's world (top frame)
	picking  bool          // the user is pointing at an element

	// Browser control (Agent Mode).
	lastLoad    time.Time      // last load event of the top frame
	agentUntil  time.Time      // the agent's inputs are expected until then
	agentAt     time.Time      // the agent's last input
	agentExpect map[string]int // page reports still owed for the agent's inputs, by action type
	lastAgent   bool           // the latest click or key press was the agent's
	userAt      time.Time      // the user's last click or key press
	userWhat    string
	agentNav    bool // the agent asked for the next page load
}

// Options configures a Manager.
type Options struct {
	// Scope limits recording to some tabs. nil records every tab (the
	// managed browser). In attach mode Devpeek only attaches to tabs the
	// scope allows and detaches when they leave it.
	Scope *Scope
	// Attached is true when the browser belongs to the user: Devpeek never
	// closes it and opens new tabs instead of reusing blank ones.
	Attached bool
	// Panel builds and sends Agent Mode moments. nil turns the in-page panel
	// off. The panel is never added to an attached (personal) browser.
	Panel PanelHandler
}

// Manager owns one browser connection.
type Manager struct {
	conn  *cdp.Conn
	st    *store.Store
	cfg   config.Config
	log   *slog.Logger
	corr  *correlate.Correlator
	jobs  chan correlate.BodyJob
	ready chan struct{}

	opts Options

	mu        sync.Mutex
	sessions  map[string]*session // by session ID
	navs      map[string]uint64   // tab ID -> navigation counter
	pinned    map[string]bool     // targets opened by Devpeek: always recorded
	attaching map[string]bool     // targets with an attachToTarget in flight

	limiter actionLimiter
	panel   panelState
}

// New creates a Manager for an open connection.
func New(conn *cdp.Conn, st *store.Store, cfg config.Config, log *slog.Logger, opts Options) *Manager {
	m := &Manager{
		conn:      conn,
		st:        st,
		cfg:       cfg,
		log:       log,
		opts:      opts,
		jobs:      make(chan correlate.BodyJob, 2048),
		ready:     make(chan struct{}),
		sessions:  map[string]*session{},
		navs:      map[string]uint64{},
		pinned:    map[string]bool{},
		attaching: map[string]bool{},
		panel: panelState{
			picked: map[string]*moment.Element{}, failures: map[string]failCount{}, counted: map[uint64]bool{}, domOn: map[string]bool{},
			drawing: map[string]*moment.Drawing{}, rec: map[string]*recState{}, sizing: map[string]bool{},
		},
	}
	m.corr = correlate.New(st, correlate.Options{
		IgnoreURLs:   cfg.Capture.IgnoreURLs,
		BodyTypes:    cfg.Capture.BodyTypes,
		MaxBodyBytes: cfg.Capture.MaxBodyKB * 1024,
		TabOf:        m.tabOf,
		NavigationOf: m.navOf,
		RequestBody:  m.enqueueBody,
	})
	return m
}

// Ready is closed once auto-attach has been configured.
func (m *Manager) Ready() <-chan struct{} { return m.ready }

func (m *Manager) tabOf(sessionID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[sessionID]; ok {
		return s.tabID
	}
	return ""
}

func (m *Manager) navOf(tabID string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.navs[tabID]
}

func (m *Manager) enqueueBody(j correlate.BodyJob) {
	select {
	case m.jobs <- j:
	default:
		m.st.Update(j.ID, func(r *model.Request) {
			b := model.Body{State: model.BodyNotAvailable, Reason: "capture overloaded; body skipped"}
			if j.Kind == correlate.RequestBody {
				r.RequestBody = b
			} else {
				r.ResponseBody = b
			}
		})
	}
}

// Run processes events until the connection closes or ctx is canceled.
func (m *Manager) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.bodyWorker(ctx)
		}()
	}
	defer wg.Wait()

	go m.screenshotsOnFailure(ctx)
	if m.panelOn() {
		m.panel.mu.Lock()
		m.panel.ctx = ctx
		m.panel.mu.Unlock()
		go m.panelBadges(ctx)
	}
	go func() {
		if err := m.configure(ctx); err != nil {
			m.log.Error("configure browser", "err", err)
		}
		close(m.ready)
	}()

	sweep := time.NewTicker(15 * time.Second)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sweep.C:
			m.corr.Sweep()
		case ev, ok := <-m.conn.Events():
			if !ok {
				m.onDisconnect()
				return m.conn.Err()
			}
			m.handle(ctx, ev)
		}
	}
}

func (m *Manager) configure(ctx context.Context) error {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := m.conn.Send(c, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		return err
	}
	if m.opts.Scope != nil {
		// Attach mode: attach only to in-scope targets, driven by
		// targetCreated/targetInfoChanged (setDiscoverTargets reports the
		// existing ones too).
		return nil
	}
	params := map[string]any{
		"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true,
		"filter": []map[string]any{
			{"type": "browser", "exclude": true},
			{"type": "tab", "exclude": true},
			{},
		},
	}
	if err := m.conn.Send(c, "", "Target.setAutoAttach", params, nil); err != nil {
		delete(params, "filter")
		if err2 := m.conn.Send(c, "", "Target.setAutoAttach", params, nil); err2 != nil {
			return err2
		}
	}
	return nil
}

func (m *Manager) handle(ctx context.Context, ev cdp.Event) {
	switch {
	case strings.HasPrefix(ev.Method, "Network."):
		if m.recording(ev.SessionID) && !m.leavingNavigation(ev) {
			m.corr.Handle(ev)
		}
	case ev.Method == "Target.targetCreated":
		var p cdp.TargetCreated
		if json.Unmarshal(ev.Params, &p) == nil {
			m.maybeAttach(ctx, p.TargetInfo)
		}
	case ev.Method == "Target.attachedToTarget":
		var p cdp.AttachedToTarget
		if json.Unmarshal(ev.Params, &p) == nil {
			m.attached(ctx, ev.SessionID, &p)
		}
	case ev.Method == "Target.detachedFromTarget":
		var p cdp.DetachedFromTarget
		if json.Unmarshal(ev.Params, &p) == nil {
			m.detached(p.SessionID)
		}
	case ev.Method == "Target.targetInfoChanged":
		var p cdp.TargetInfoChanged
		if json.Unmarshal(ev.Params, &p) == nil {
			ti := p.TargetInfo
			if m.opts.Scope != nil && !m.scopeChanged(ctx, ti) {
				break
			}
			if _, ok := m.st.Tab(ti.TargetID); ok {
				m.st.UpdateTab(ti.TargetID, func(t *model.Tab) {
					t.Title, t.URL = ti.Title, ti.URL
				})
			}
		}
	case ev.Method == "Target.targetDestroyed":
		var p cdp.TargetDestroyed
		if json.Unmarshal(ev.Params, &p) == nil {
			m.mu.Lock()
			delete(m.pinned, p.TargetID)
			delete(m.attaching, p.TargetID)
			m.mu.Unlock()
			if _, ok := m.st.Tab(p.TargetID); ok {
				m.st.UpdateTab(p.TargetID, func(t *model.Tab) { t.State = "closed" })
			}
		}
	case ev.Method == "Page.frameNavigated":
		var p cdp.FrameNavigated
		if json.Unmarshal(ev.Params, &p) == nil && p.Frame.ParentID == "" {
			m.mu.Lock()
			s := m.sessions[ev.SessionID]
			top := s != nil && s.typ == "page" && s.parent == ""
			if s != nil && s.typ == "page" {
				m.navs[s.tabID]++
			}
			m.mu.Unlock()
			if top {
				// The element the user pointed at belongs to the old document.
				m.panel.mu.Lock()
				delete(m.panel.picked, s.tabID)
				m.panel.mu.Unlock()
			}
			if top && m.recording(ev.SessionID) {
				m.navigated(s.tabID, p.Frame.URL)
			}
		}
	case ev.Method == "Page.loadEventFired":
		m.mu.Lock()
		if s := m.sessions[ev.SessionID]; s != nil && s.typ == "page" && s.parent == "" {
			s.lastLoad = time.Now()
		}
		m.mu.Unlock()
	case ev.Method == "Runtime.consoleAPICalled":
		var p cdp.ConsoleAPICalled
		if json.Unmarshal(ev.Params, &p) == nil && m.recording(ev.SessionID) {
			m.console(ev.SessionID, &p)
		}
	case ev.Method == "Runtime.exceptionThrown":
		var p cdp.ExceptionThrown
		if json.Unmarshal(ev.Params, &p) == nil && m.recording(ev.SessionID) {
			m.exception(ev.SessionID, &p)
		}
	case ev.Method == "Runtime.bindingCalled":
		var p struct {
			Name      string `json:"name"`
			Payload   string `json:"payload"`
			ContextID int    `json:"executionContextId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.Name == panelBinding {
			go m.panelCalled(ctx, ev.SessionID, p.ContextID, p.Payload)
			break
		}
		m.bindingCalled(ev.SessionID, ev.Params)
	case ev.Method == "Runtime.executionContextCreated" || ev.Method == "Runtime.executionContextDestroyed" ||
		ev.Method == "Runtime.executionContextsCleared":
		if m.panelOn() {
			m.contextEvent(ev.SessionID, ev.Method, ev.Params)
		}
	case ev.Method == "Overlay.inspectNodeRequested":
		if m.panelOn() {
			go m.inspected(ctx, ev.SessionID, ev.Params)
		}
	case ev.Method == "Log.entryAdded":
		var p cdp.LogEntryAdded
		if json.Unmarshal(ev.Params, &p) == nil && m.recording(ev.SessionID) {
			m.logEntry(ev.SessionID, &p.Entry)
		}
	}
}

var trafficTypes = map[string]bool{
	"page": true, "iframe": true, "worker": true, "service_worker": true, "shared_worker": true,
}

func (m *Manager) attached(ctx context.Context, parent string, p *cdp.AttachedToTarget) {
	ti := p.TargetInfo
	s := &session{id: p.SessionID, targetID: ti.TargetID, typ: ti.Type, parent: parent, tabID: ti.TargetID, ready: make(chan struct{})}
	m.mu.Lock()
	delete(m.attaching, ti.TargetID)
	if ps, ok := m.sessions[parent]; ok && parent != "" {
		s.tabID = ps.tabID
	}
	m.sessions[s.id] = s
	m.mu.Unlock()

	if isInternalURL(ti.URL) {
		// Browser/extension internals (e.g. component extension workers):
		// let them run, but don't record or list them.
		s.typ = "internal"
		go m.setupSession(ctx, s, p.WaitingForDebugger)
		return
	}
	if parent == "" && trafficTypes[ti.Type] {
		m.st.UpsertTab(model.Tab{ID: ti.TargetID, Type: ti.Type, Title: ti.Title, URL: ti.URL, State: "open"})
	}
	go m.setupSession(ctx, s, p.WaitingForDebugger)
}

func (m *Manager) setupSession(ctx context.Context, s *session, waiting bool) {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	send := func(method string, params any) {
		if err := m.conn.Send(c, s.id, method, params, nil); err != nil {
			m.log.Debug("session setup", "type", s.typ, "method", method, "err", err)
		}
	}
	// Always resume a paused target and mark the session ready, even if setup fails.
	defer func() {
		if waiting {
			send("Runtime.runIfWaitingForDebugger", nil)
		}
		close(s.ready)
	}()
	if !trafficTypes[s.typ] {
		return
	}
	send("Network.enable", map[string]any{
		"maxTotalBufferSize":    100 << 20,
		"maxResourceBufferSize": max(10<<20, 2*m.cfg.Capture.MaxBodyKB*1024),
	})
	if s.typ == "page" || s.typ == "iframe" {
		send("Page.enable", nil)
		send("Log.enable", nil)
	}
	send("Runtime.enable", nil)
	send("Runtime.setAsyncCallStackDepth", map[string]any{"maxDepth": 16})
	if (s.typ == "page" || s.typ == "iframe") && m.actionsEnabled() {
		m.installActions(c, s.id)
	}
	if s.typ == "page" && s.parent == "" && m.panelOn() {
		m.installPanel(c, s.id)
	}
	if s.typ == "page" || s.typ == "iframe" {
		send("Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true})
	}
}

func (m *Manager) detached(sessionID string) {
	m.mu.Lock()
	s := m.sessions[sessionID]
	delete(m.sessions, sessionID)
	replaced := false
	if s != nil && s.parent == "" {
		if t := m.topLocked(s.targetID); t != nil && !t.leaving {
			replaced = true // re-attached already; keep the tab open
		}
	}
	m.mu.Unlock()
	m.corr.SessionClosed(sessionID)
	m.panel.mu.Lock()
	delete(m.panel.domOn, sessionID)
	if s != nil && s.parent == "" && !replaced {
		delete(m.panel.picked, s.tabID)
		delete(m.panel.failures, s.tabID)
	}
	m.panel.mu.Unlock()
	if s != nil && s.parent == "" && trafficTypes[s.typ] && !replaced {
		state := "closed"
		if s.leaving {
			state = "paused"
		}
		m.st.UpdateTab(s.tabID, func(t *model.Tab) { t.State = state })
	}
}

func (m *Manager) onDisconnect() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	m.sessions = map[string]*session{}
	m.mu.Unlock()
	for _, id := range ids {
		m.corr.SessionClosed(id)
	}
	m.st.CloseAllTabs()
}

// ---- console ----

func msTime(ms float64) time.Time {
	if ms <= 0 {
		return time.Now()
	}
	return time.UnixMilli(int64(ms))
}

func (m *Manager) console(sess string, p *cdp.ConsoleAPICalled) {
	level := ""
	switch p.Type {
	case "error", "assert":
		level = "error"
	case "warning":
		level = "warning"
	default:
		return
	}
	var parts []string
	for _, a := range p.Args {
		parts = append(parts, remoteText(a))
	}
	e := model.ConsoleEntry{
		TabID: m.tabOf(sess), Time: msTime(p.Timestamp), Level: level, Source: "console",
		Text: clip(strings.Join(parts, " "), 4000), Stack: correlate.ConvertStack(p.StackTrace),
	}
	if len(e.Stack) > 0 {
		e.URL, e.Line = e.Stack[0].URL, e.Stack[0].Line
	}
	m.st.AddConsole(e)
}

func (m *Manager) exception(sess string, p *cdp.ExceptionThrown) {
	d := p.ExceptionDetails
	text := d.Text
	if d.Exception != nil && d.Exception.Description != "" {
		text = d.Exception.Description
		if d.Text != "" && !strings.Contains(text, d.Text) && d.Text != "Uncaught" {
			text = d.Text + " " + text
		}
	}
	e := model.ConsoleEntry{
		TabID: m.tabOf(sess), Time: msTime(p.Timestamp), Level: "error", Source: "exception",
		Text: clip(text, 4000), URL: d.URL, Line: d.LineNumber + 1, Stack: correlate.ConvertStack(d.StackTrace),
	}
	m.st.AddConsole(e)
}

func (m *Manager) logEntry(sess string, l *cdp.LogEntry) {
	if l.Level != "error" && l.Level != "warning" {
		return
	}
	e := model.ConsoleEntry{
		TabID: m.tabOf(sess), Time: msTime(l.Timestamp), Level: l.Level, Source: "browser",
		Text: clip(l.Text, 4000), URL: l.URL, Stack: correlate.ConvertStack(l.StackTrace),
	}
	if l.LineNumber > 0 {
		e.Line = l.LineNumber + 1
	}
	m.st.AddConsole(e)
}

func remoteText(o cdp.RemoteObject) string {
	if o.Value != nil {
		if s, ok := o.Value.(string); ok {
			return s
		}
		if b, err := json.Marshal(o.Value); err == nil {
			return string(b)
		}
	}
	if o.Description != "" {
		return o.Description
	}
	if o.Type == "undefined" {
		return "undefined"
	}
	return o.Type
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	out, _ := correlate.TruncateUTF8(s, n)
	return out + "…"
}

// ---- browser actions ----

// OpenURL navigates an existing blank tab to url, or opens a new tab.
func (m *Manager) OpenURL(ctx context.Context, url string) (string, error) {
	select {
	case <-m.ready:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if m.opts.Attached {
		return m.openPinned(ctx, url)
	}
	var blank *session
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.typ != "page" || s.parent != "" {
			continue
		}
		if t, ok := m.st.Tab(s.targetID); ok && t.State == "open" && isBlank(t.URL) {
			blank = s
			break
		}
	}
	m.mu.Unlock()
	if blank != nil {
		// Navigate only after Network.enable took effect on that tab, or the
		// page's own document and first requests would be missed.
		select {
		case <-blank.ready:
		case <-time.After(10 * time.Second):
		case <-ctx.Done():
			return "", ctx.Err()
		}
		err := m.conn.Send(ctx, blank.id, "Page.navigate", map[string]any{"url": url}, nil)
		if err == nil {
			return blank.targetID, nil
		}
	}
	// Open a blank tab and navigate once it is recorded; creating the tab
	// with the URL directly would load the page before Network is enabled.
	return m.openPinned(ctx, url)
}

// isInternalURL reports targets that belong to the browser itself.
func isInternalURL(u string) bool {
	for _, p := range []string{"chrome-extension://", "devtools://", "chrome-untrusted://", "edge://", "brave://"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return strings.HasPrefix(u, "chrome://") && !isBlank(u)
}

func isBlank(u string) bool {
	return u == "" || u == "about:blank" || strings.HasPrefix(u, "chrome://newtab") ||
		strings.HasPrefix(u, "edge://newtab") || strings.HasPrefix(u, "chrome://new-tab-page")
}

// CloseBrowser asks the browser to exit. A browser Devpeek attached to is
// left running.
func (m *Manager) CloseBrowser(ctx context.Context) error {
	if m.opts.Attached {
		return nil
	}
	err := m.conn.Send(ctx, "", "Browser.close", nil, nil)
	if errors.Is(err, cdp.ErrClosed) {
		return nil
	}
	return err
}
