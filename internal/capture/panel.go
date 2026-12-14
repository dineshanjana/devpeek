package capture

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/moment"
	"github.com/dineshanjana/devpeek/internal/store"
)

// The Agent Mode panel lives in an isolated JavaScript world. Its bridge
// binding exists only in that world, and Devpeek also checks that every call
// comes from the world's execution context, so the page can't send prompts to
// the user's agent even in browsers that ignore executionContextName.
const (
	panelBinding = "__devpeekPanel"
	panelWorld   = "devpeek"
	maxPanelCall = 64 << 10
)

//go:embed panel.js
var panelScript string

// PanelHandler builds what the panel shows and sends. The API server
// implements it; the capture manager only relays.
type PanelHandler interface {
	// PanelOpen returns the preview for the composer: what would be attached.
	PanelOpen(ctx context.Context, tabID string, att *moment.Attach) (any, error)
	// PanelSend builds a moment and delivers it.
	PanelSend(ctx context.Context, tabID string, in PanelSend) (any, error)
	// ResolveElement fills in source locations (source maps, project paths).
	ResolveElement(ctx context.Context, el *moment.Element)
	// PanelAgent handles the chat with the user's coding agent: op is
	// state, send, stop, new, answer, setAgent or setProject. el is the
	// element the user pointed at, if any.
	PanelAgent(ctx context.Context, tabID, op string, args json.RawMessage, att *moment.Attach) (any, error)
}

// PanelSend is what the user sent from the panel.
type PanelSend struct {
	Note       string         `json:"note"`
	Dest       string         `json:"dest"`
	Screenshot bool           `json:"screenshot"`
	Exclude    []string       `json:"exclude"`
	Sizes      bool           `json:"sizes"` // phone, tablet and desktop screenshots
	Attach     *moment.Attach `json:"-"`
}

type panelCallMsg struct {
	ID   int             `json:"id"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args"`
}

type panelState struct {
	mu       sync.Mutex
	picked   map[string]*moment.Element // tab -> element the user pointed at
	failures map[string]failCount       // tab -> problems since the panel was last opened
	counted  map[uint64]bool            // failed request IDs already counted (a request emits several events)
	domOn    map[string]bool            // session -> DOM and Overlay enabled
	drawing  map[string]*moment.Drawing // tab -> screenshot the user drew on
	rec      map[string]*recState       // tab -> "watch me" recording
	sizing   map[string]bool            // session -> screen-size screenshots in progress
	limiter  actionLimiter
	ctx      context.Context // the manager's run context, for recording timers
}

// panelOn reports whether pages get the panel: only in the browser Devpeek
// launched (never in the user's own attached browser) and when an API
// handler is wired up.
func (m *Manager) panelOn() bool {
	return m.opts.Panel != nil && !m.opts.Attached && m.opts.Scope == nil
}

// installPanel adds the bridge and the panel script to a top-level page.
// Must run before the target resumes, so new documents get it first.
func (m *Manager) installPanel(ctx context.Context, sessionID string) {
	send := func(method string, params any) {
		if err := m.conn.Send(ctx, sessionID, method, params, nil); err != nil {
			m.log.Debug("panel setup", "method", method, "err", err)
		}
	}
	send("Runtime.addBinding", map[string]any{"name": panelBinding, "executionContextName": panelWorld})
	send("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": panelScript, "worldName": panelWorld, "runImmediately": true})
}

// ---- execution contexts ----

type executionContext struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	AuxData struct {
		IsDefault bool   `json:"isDefault"`
		Type      string `json:"type"`
		FrameID   string `json:"frameId"`
	} `json:"auxData"`
}

// contextEvent tracks the panel world's execution context in the top frame.
func (m *Manager) contextEvent(sessionID, method string, raw json.RawMessage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[sessionID]
	if s == nil || s.typ != "page" || s.parent != "" {
		return
	}
	switch method {
	case "Runtime.executionContextCreated":
		var p struct {
			Context executionContext `json:"context"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return
		}
		c := p.Context
		if c.Name == panelWorld && c.AuxData.Type == "isolated" && !c.AuxData.IsDefault && c.AuxData.FrameID == s.targetID {
			s.panelCtx = c.ID
		}
	case "Runtime.executionContextDestroyed":
		var p struct {
			ID int `json:"executionContextId"`
		}
		if json.Unmarshal(raw, &p) == nil && p.ID == s.panelCtx {
			s.panelCtx = 0
		}
	case "Runtime.executionContextsCleared":
		s.panelCtx = 0
	}
}

// panelContext returns the session's panel context, or 0.
func (m *Manager) panelContext(sessionID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[sessionID]; s != nil {
		return s.panelCtx
	}
	return 0
}

// ---- calls from the panel ----

// panelCalled handles a bridge call. It runs on its own goroutine: replies
// need CDP round trips, which must not block the event loop.
func (m *Manager) panelCalled(ctx context.Context, sessionID string, contextID int, payload string) {
	if !m.panelOn() || contextID == 0 || contextID != m.panelContext(sessionID) {
		m.log.Debug("panel call rejected: not from the Devpeek world", "context", contextID)
		return
	}
	if len(payload) > maxPanelCall {
		return
	}
	var msg panelCallMsg
	if json.Unmarshal([]byte(payload), &msg) != nil || msg.ID <= 0 || msg.Op == "" {
		return
	}
	tab := m.tabOf(sessionID)
	if tab == "" || !m.panel.limiter.allow(tab, time.Now()) {
		return
	}
	timeout := 20 * time.Second
	switch msg.Op {
	case "send", "agent.send":
		timeout = 85 * time.Second
	case "draw", "record.start", "record.stop":
		timeout = 30 * time.Second
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := m.panelOp(c, sessionID, tab, msg)
	reply := map[string]any{"reply": msg.ID}
	if err != nil {
		reply["error"] = err.Error()
	} else {
		reply["data"] = data
	}
	m.pushTo(c, sessionID, contextID, reply)
}

func (m *Manager) panelOp(ctx context.Context, sessionID, tab string, msg panelCallMsg) (any, error) {
	h := m.opts.Panel
	switch msg.Op {
	case "open":
		m.panel.mu.Lock()
		delete(m.panel.failures, tab)
		m.panel.mu.Unlock()
		return h.PanelOpen(ctx, tab, m.attachments(tab))
	case "pick":
		return true, m.startPick(ctx, sessionID)
	case "cancelPick":
		m.stopPick(ctx, sessionID)
		return true, nil
	case "clearElement":
		m.panel.mu.Lock()
		delete(m.panel.picked, tab)
		m.panel.mu.Unlock()
		return true, nil
	case "draw":
		return m.draw(ctx, sessionID, tab, msg.Args)
	case "clearDrawing":
		m.panel.mu.Lock()
		delete(m.panel.drawing, tab)
		m.panel.mu.Unlock()
		return true, nil
	case "send":
		var in PanelSend
		if len(msg.Args) > 0 && json.Unmarshal(msg.Args, &in) != nil {
			return nil, errors.New("invalid message")
		}
		in.Attach = m.attachments(tab)
		res, err := h.PanelSend(ctx, tab, in)
		if err == nil {
			m.sent(tab, in.Attach) // the next moment starts fresh
		}
		return res, err
	}
	if op, ok := strings.CutPrefix(msg.Op, "record."); ok {
		return m.recordOp(ctx, sessionID, tab, op, msg.Args)
	}
	if op, ok := strings.CutPrefix(msg.Op, "agent."); ok {
		att := m.attachments(tab)
		res, err := h.PanelAgent(ctx, tab, op, msg.Args, att)
		if err == nil && op == "send" {
			m.sent(tab, att) // they went with the message
		}
		return res, err
	}
	return nil, fmt.Errorf("unknown panel operation %q", msg.Op)
}

// attachments is what the user attached in the tab's panel so far.
func (m *Manager) attachments(tab string) *moment.Attach {
	rec := m.finishedRecording(tab)
	m.panel.mu.Lock()
	defer m.panel.mu.Unlock()
	return &moment.Attach{Element: m.panel.picked[tab], Drawing: m.panel.drawing[tab], Recording: rec}
}

// sent drops the attachments that went with a message.
func (m *Manager) sent(tab string, att *moment.Attach) {
	m.panel.mu.Lock()
	defer m.panel.mu.Unlock()
	if att.Element != nil && m.panel.picked[tab] == att.Element {
		delete(m.panel.picked, tab)
	}
	if att.Drawing != nil && m.panel.drawing[tab] == att.Drawing {
		delete(m.panel.drawing, tab)
	}
	if r := m.panel.rec[tab]; att.Recording != nil && r != nil && !r.end.IsZero() {
		delete(m.panel.rec, tab)
	}
}

// pushTo evaluates __devpeekPanelRecv(msg) in the panel's world.
func (m *Manager) pushTo(ctx context.Context, sessionID string, contextID int, msg any) {
	b, err := json.Marshal(msg)
	if err != nil {
		return
	}
	expr := "globalThis.__devpeekPanelRecv && globalThis.__devpeekPanelRecv(" + string(b) + ")"
	if err := m.conn.Send(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression": expr, "contextId": contextID, "silent": true,
	}, nil); err != nil {
		m.log.Debug("panel push", "err", err)
	}
}

// PanelPush sends an event to a tab's panel (the agent's chat events).
func (m *Manager) PanelPush(ctx context.Context, tabID string, msg any) { m.pushTab(ctx, tabID, msg) }

// pushTab sends an event to a tab's panel, if it has one.
func (m *Manager) pushTab(ctx context.Context, tabID string, msg any) {
	sess := m.pageSession(tabID)
	if sess == nil {
		return
	}
	if c := m.panelContext(sess.id); c != 0 {
		m.pushTo(ctx, sess.id, c, msg)
	}
}

// ---- pointing at an element ----

var highlight = map[string]any{
	"showInfo": true, "showStyles": false, "showExtensionLines": false,
	"contentColor": map[string]any{"r": 111, "g": 168, "b": 220, "a": 0.45},
	"paddingColor": map[string]any{"r": 147, "g": 196, "b": 125, "a": 0.35},
	"marginColor":  map[string]any{"r": 246, "g": 178, "b": 107, "a": 0.35},
	"borderColor":  map[string]any{"r": 59, "g": 130, "b": 246, "a": 0.9},
}

// startPick turns on Chrome's own element inspector: the page can't fake the
// picked element, and it works on any element.
func (m *Manager) startPick(ctx context.Context, sessionID string) error {
	if err := m.enableDOM(ctx, sessionID); err != nil {
		return fmt.Errorf("can't start pointing: %w", err)
	}
	m.mu.Lock()
	if s := m.sessions[sessionID]; s != nil {
		s.picking = true
	}
	m.mu.Unlock()
	return m.conn.Send(ctx, sessionID, "Overlay.setInspectMode", map[string]any{"mode": "searchForNode", "highlightConfig": highlight}, nil)
}

func (m *Manager) stopPick(ctx context.Context, sessionID string) {
	m.mu.Lock()
	if s := m.sessions[sessionID]; s != nil {
		s.picking = false
	}
	m.mu.Unlock()
	_ = m.conn.Send(ctx, sessionID, "Overlay.setInspectMode", map[string]any{"mode": "none", "highlightConfig": map[string]any{}}, nil)
}

// inspected handles Overlay.inspectNodeRequested: the user clicked an element.
func (m *Manager) inspected(ctx context.Context, sessionID string, raw json.RawMessage) {
	var p struct {
		BackendNodeID int `json:"backendNodeId"`
	}
	if json.Unmarshal(raw, &p) != nil || p.BackendNodeID == 0 {
		return
	}
	m.mu.Lock()
	s := m.sessions[sessionID]
	picking := s != nil && s.picking
	m.mu.Unlock()
	if !picking {
		return
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	m.stopPick(c, sessionID)
	tab := m.tabOf(sessionID)
	el, err := m.describeNode(c, sessionID, p.BackendNodeID)
	if err != nil {
		m.log.Debug("describe picked element", "err", err)
		m.pushTo(c, sessionID, m.panelContext(sessionID), map[string]any{"type": "pickCanceled"})
		return
	}
	m.opts.Panel.ResolveElement(c, el)
	m.panel.mu.Lock()
	m.panel.picked[tab] = el
	m.panel.mu.Unlock()
	m.pushTo(c, sessionID, m.panelContext(sessionID), map[string]any{"type": "picked"})
}

// describeNode runs describeScript on a node in the page's main world. The
// main world is needed to read framework data (React fibers, Vue instances)
// that the page attached to its elements; nothing is left behind in it.
func (m *Manager) describeNode(ctx context.Context, sessionID string, backendNodeID int) (*moment.Element, error) {
	var res struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := m.conn.Send(ctx, sessionID, "DOM.resolveNode", map[string]any{"backendNodeId": backendNodeID}, &res); err != nil {
		return nil, err
	}
	return m.describeObject(ctx, sessionID, res.Object.ObjectID)
}

func (m *Manager) describeObject(ctx context.Context, sessionID, objectID string) (*moment.Element, error) {
	if objectID == "" {
		return nil, errors.New("element not found")
	}
	defer func() {
		_ = m.conn.Send(ctx, sessionID, "Runtime.releaseObject", map[string]any{"objectId": objectID}, nil)
	}()
	var out struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	err := m.conn.Send(ctx, sessionID, "Runtime.callFunctionOn", map[string]any{
		"objectId": objectID, "functionDeclaration": describeScript, "returnByValue": true, "silent": true,
	}, &out)
	if err != nil {
		return nil, err
	}
	if out.ExceptionDetails != nil {
		return nil, errors.New("describe element: " + out.ExceptionDetails.Text)
	}
	return parseElement(out.Result.Value)
}

// ElementBySelector describes the first element matching a CSS selector.
func (m *Manager) ElementBySelector(ctx context.Context, tabID, css string) (*moment.Element, error) {
	sess := m.pageForTab(tabID)
	if sess == nil {
		return nil, errors.New("no recorded page for that tab")
	}
	sel, _ := json.Marshal(css)
	var out struct {
		Result struct {
			ObjectID string `json:"objectId"`
			Subtype  string `json:"subtype"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	err := m.conn.Send(ctx, sess.id, "Runtime.evaluate", map[string]any{
		"expression": "document.querySelector(" + string(sel) + ")", "silent": true,
	}, &out)
	if err != nil {
		return nil, err
	}
	if out.ExceptionDetails != nil {
		msg := out.ExceptionDetails.Text
		if out.ExceptionDetails.Exception != nil {
			msg = out.ExceptionDetails.Exception.Description
		}
		return nil, fmt.Errorf("invalid selector: %s", firstLine(msg))
	}
	if out.Result.ObjectID == "" || out.Result.Subtype == "null" {
		return nil, fmt.Errorf("no element matches %s", css)
	}
	el, err := m.describeObject(ctx, sess.id, out.Result.ObjectID)
	if err != nil {
		return nil, err
	}
	if m.opts.Panel != nil {
		m.opts.Panel.ResolveElement(ctx, el)
	}
	return el, nil
}

func parseElement(raw json.RawMessage) (*moment.Element, error) {
	var el moment.Element
	var extra struct {
		Error     string `json:"error"`
		Component *struct {
			moment.Component
			Stack string `json:"stack"`
		} `json:"component"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &el) != nil || json.Unmarshal(raw, &extra) != nil {
		return nil, errors.New("the page returned no element description")
	}
	if extra.Error != "" && el.Tag == "" {
		return nil, errors.New("describe element: " + extra.Error)
	}
	if extra.Component != nil {
		c := extra.Component.Component
		c.Stack = extra.Component.Stack
		el.Component = &c
		if c.Framework == "" {
			el.Component = nil
		}
	}
	el.Tag = clip(el.Tag, 60)
	el.ID = clip(el.ID, 120)
	el.Selector = clip(el.Selector, 300)
	el.Text = clip(el.Text, 400)
	el.HTML = clip(el.HTML, 2000)
	el.Role = clip(el.Role, 60)
	el.Name = clip(el.Name, 200)
	el.URL = clip(el.URL, 500)
	el.Title = clip(el.Title, 200)
	if len(el.Classes) > 8 {
		el.Classes = el.Classes[:8]
	}
	for i := range el.Classes {
		el.Classes[i] = clip(el.Classes[i], 80)
	}
	if c := el.Component; c != nil {
		c.Name = clip(c.Name, 120)
		c.File = clip(c.File, 400)
		c.Props = clip(c.Props, 2000)
		c.Stack = clip(c.Stack, 8000)
		if len(c.Parents) > 3 {
			c.Parents = c.Parents[:3]
		}
		for i := range c.Parents {
			c.Parents[i].Name = clip(c.Parents[i].Name, 120)
			c.Parents[i].File = clip(c.Parents[i].File, 400)
		}
	}
	return &el, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// pageForTab is pageSession, or the most recently active page when tab is "".
func (m *Manager) pageForTab(tabID string) *session {
	if tabID != "" {
		return m.pageSession(tabID)
	}
	if t := m.ActiveTab(); t != "" {
		if s := m.pageSession(t); s != nil {
			return s
		}
	}
	return m.anyPage()
}

// ActiveTab is the tab with the newest recorded request, or "".
func (m *Manager) ActiveTab() string {
	if items, _ := m.st.Query(store.Filter{Limit: 1}); len(items) > 0 {
		if m.pageSession(items[0].TabID) != nil {
			return items[0].TabID
		}
	}
	if s := m.anyPage(); s != nil {
		return s.tabID
	}
	return ""
}

// ---- screenshots for moments ----

// MomentScreenshot takes a JPEG of the tab with the panel hidden, sensitive
// fields covered and the element outlined.
func (m *Manager) MomentScreenshot(ctx context.Context, tabID string, outline *moment.Rect) ([]byte, error) {
	sess := m.pageForTab(tabID)
	if sess == nil {
		return nil, errors.New("no recorded page for that tab")
	}
	return m.capture(ctx, sess, outline, 70)
}

// capture takes a screenshot, hiding the panel first when the page has one.
func (m *Manager) capture(ctx context.Context, sess *session, outline *moment.Rect, quality int) ([]byte, error) {
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if pc := m.panelContext(sess.id); pc != 0 {
		arg := "null"
		if outline != nil {
			if b, err := json.Marshal(outline); err == nil {
				arg = string(b)
			}
		}
		_ = m.conn.Send(c, sess.id, "Runtime.evaluate", map[string]any{
			"expression": "globalThis.__devpeekPanelCapture && globalThis.__devpeekPanelCapture(true, " + arg + ")",
			"contextId":  pc, "awaitPromise": true, "silent": true,
		}, nil)
		defer func() {
			_ = m.conn.Send(context.WithoutCancel(c), sess.id, "Runtime.evaluate", map[string]any{
				"expression": "globalThis.__devpeekPanelCapture && globalThis.__devpeekPanelCapture(false)",
				"contextId":  pc, "silent": true,
			}, nil)
		}()
	}
	var out struct {
		Data []byte `json:"data"`
	}
	err := m.conn.Send(c, sess.id, "Page.captureScreenshot", map[string]any{
		"format": "jpeg", "quality": quality, "optimizeForSpeed": true,
	}, &out)
	if err != nil {
		return nil, fmt.Errorf("screenshot: %w", err)
	}
	return out.Data, nil
}

// ---- failure badge ----

// panelBadges counts failed requests and uncaught exceptions per tab and
// shows the count on the panel's launcher.
func (m *Manager) panelBadges(ctx context.Context) {
	sub := m.st.Subscribe(256)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.C():
			if !ok {
				return
			}
			tab, n, text, ok := m.countFailure(ev)
			if !ok {
				continue
			}
			go func() {
				c, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				m.pushTab(c, tab, map[string]any{"type": "failures", "count": n.Requests + n.Errors,
					"requests": n.Requests, "errors": n.Errors, "last": text})
			}()
		}
	}
}

// countFailure counts a failed request or uncaught page error towards its
// tab's launcher badge. A request is counted once, although it emits several
// events after it finishes.
func (m *Manager) countFailure(ev store.Event) (tab string, n failCount, text string, ok bool) {
	tab, text = badgeOf(ev)
	if tab == "" {
		return "", n, "", false
	}
	m.panel.mu.Lock()
	defer m.panel.mu.Unlock()
	if ev.Request != nil {
		if m.panel.counted[ev.Request.ID] {
			return "", n, "", false
		}
		if len(m.panel.counted) > 4096 {
			clear(m.panel.counted)
		}
		m.panel.counted[ev.Request.ID] = true
	}
	n = m.panel.failures[tab]
	if ev.Request != nil {
		n.Requests++
	} else {
		n.Errors++
	}
	m.panel.failures[tab] = n
	return tab, n, text, true
}

// failCount counts failed requests and uncaught page errors separately.
type failCount struct{ Requests, Errors int }

func badgeOf(ev store.Event) (tab, text string) {
	t, reason := failureOf(ev)
	if t == "" {
		return "", ""
	}
	if ev.Request != nil {
		r := ev.Request
		out := r.Method + " " + clip(r.Path, 60)
		if r.Status > 0 {
			return t, fmt.Sprintf("%s → %d", out, r.Status)
		}
		return t, out + " failed"
	}
	return t, clip(reason, 80)
}
