package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/store"
)

// bindingName is the CDP binding the page script reports actions through.
// The script keeps a private reference and deletes the global, so page code
// can't easily see or call it.
const bindingName = "__devpeekAction"

// actionScript runs in every recorded page before its own scripts. It
// reports clicks, field edits (never the value), submits, Enter/Escape and
// in-app navigations. It never reads input values, except which option of a
// <select> and whether a checkbox is checked.
const actionScript = `(() => {
  try {
    if (window.__devpeekActions) return;
    const send = window.` + bindingName + `;
    if (typeof send !== "function") return;
    Object.defineProperty(window, "__devpeekActions", { value: true });
    try { delete window.` + bindingName + `; } catch (e) {}
    let budget = 30, last = Date.now();
    const emit = (t, el, d) => {
      const now = Date.now();
      budget = Math.min(30, budget + (now - last) * 0.03); last = now;
      if (budget < 1) return;
      budget--;
      try { send(JSON.stringify({ t, target: el ? describe(el) : "", sel: el ? selector(el) : "", url: location.href, d: d || "", ts: now })); } catch (e) {}
    };
    const clip = (s, n) => { s = (s || "").replace(/\s+/g, " ").trim(); return s.length > n ? s.slice(0, n - 1) + "…" : s; };
    const labelOf = (el) => {
      const a = el.getAttribute && (el.getAttribute("aria-label") || el.getAttribute("title"));
      if (a) return a;
      if (el.labels && el.labels[0]) return el.labels[0].innerText;
      if (el.placeholder) return el.placeholder;
      if (el.tagName === "INPUT" && /^(submit|button|reset)$/i.test(el.type)) return el.value;
      if (/^(INPUT|SELECT|TEXTAREA)$/.test(el.tagName)) return el.name || el.id || "";
      if (el.tagName === "IMG") return el.alt || "";
      return el.innerText || el.textContent || "";
    };
    const kindOf = (el) => {
      const tag = el.tagName.toLowerCase(), role = el.getAttribute("role");
      if (tag === "a") return "link";
      if (tag === "button" || role === "button") return "button";
      if (tag === "input") return (el.type || "text").toLowerCase() === "text" ? "field" : el.type.toLowerCase() + " field";
      if (tag === "textarea") return "text area";
      if (tag === "select") return "dropdown";
      if (role) return role;
      return tag;
    };
    const describe = (el) => { const l = clip(labelOf(el), 60); return l ? kindOf(el) + " \"" + l + "\"" : kindOf(el); };
    const esc = (s) => (window.CSS && CSS.escape) ? CSS.escape(s) : s.replace(/[^\w-]/g, "\\$&");
    const selector = (el) => {
      try {
        if (el.id && document.querySelectorAll("#" + esc(el.id)).length === 1) return "#" + esc(el.id);
        for (const a of ["data-testid", "data-test", "data-cy", "name"]) {
          const v = el.getAttribute(a);
          if (v) { const s = el.tagName.toLowerCase() + "[" + a + "=\"" + v.replace(/"/g, "\\\"") + "\"]"; if (document.querySelectorAll(s).length === 1) return s; }
        }
        const parts = [];
        for (let n = el; n && n.nodeType === 1 && parts.length < 4; n = n.parentElement) {
          let p = n.tagName.toLowerCase();
          if (n.id) { parts.unshift(p + "#" + esc(n.id)); break; }
          const sib = n.parentElement ? Array.from(n.parentElement.children).filter((c) => c.tagName === n.tagName) : [];
          if (sib.length > 1) p += ":nth-of-type(" + (sib.indexOf(n) + 1) + ")";
          parts.unshift(p);
        }
        return parts.join(" > ");
      } catch (e) { return ""; }
    };
    const clickable = "a,button,input,select,textarea,label,summary,[role=button],[role=link],[role=tab],[role=menuitem],[role=checkbox],[role=option],[onclick]";
    addEventListener("click", (e) => {
      if (e.button !== 0 || !(e.target instanceof Element)) return;
      emit("click", e.target.closest(clickable) || e.target);
    }, true);
    addEventListener("change", (e) => {
      const el = e.target;
      if (!(el instanceof Element)) return;
      let d = "";
      if (el.tagName === "SELECT") d = "chose \"" + clip(el.selectedOptions && el.selectedOptions[0] ? el.selectedOptions[0].text : "", 40) + "\"";
      else if (/^(checkbox|radio)$/i.test(el.type)) d = el.checked ? "checked" : "unchecked";
      else if (/^password$/i.test(el.type)) d = "typed a password";
      else if (/^file$/i.test(el.type)) d = (el.files ? el.files.length : 0) + " file(s)";
      else if ("value" in el) d = "typed " + String(el.value).length + " characters";
      emit("change", el, d);
    }, true);
    addEventListener("submit", (e) => { if (e.target instanceof Element) emit("submit", e.target); }, true);
    addEventListener("keydown", (e) => {
      if ((e.key === "Enter" || e.key === "Escape") && e.target instanceof Element && !e.isComposing) emit("key", e.target, e.key);
    }, true);
    const nav = (how) => emit("navigate", null, how + " " + location.pathname + location.search + location.hash);
    for (const m of ["pushState", "replaceState"]) {
      const orig = history[m];
      history[m] = function () { const before = location.href; const r = orig.apply(this, arguments); if (location.href !== before) nav(m === "pushState" ? "→" : "⟳"); return r; };
    }
    addEventListener("popstate", () => nav("←"));
    addEventListener("hashchange", () => nav("#"));
  } catch (e) {}
})();`

var actionTypes = map[string]bool{"click": true, "change": true, "submit": true, "key": true, "navigate": true}

type actionPayload struct {
	T      string  `json:"t"`
	Target string  `json:"target"`
	Sel    string  `json:"sel"`
	URL    string  `json:"url"`
	D      string  `json:"d"`
	TS     float64 `json:"ts"` // page time (ms since epoch) of the event
}

// actionLimiter caps actions per tab so a hostile page can't flood the store
// through the binding (the page script has its own limit too).
type actionLimiter struct {
	mu   sync.Mutex
	tabs map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func (l *actionLimiter) allow(tab string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tabs == nil {
		l.tabs = map[string]*bucket{}
	}
	b := l.tabs[tab]
	if b == nil {
		b = &bucket{tokens: 30, last: now}
		l.tabs[tab] = b
	}
	b.tokens = min(30, b.tokens+now.Sub(b.last).Seconds()*20)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// parseAction validates a binding payload from the page.
func parseAction(payload string) (model.Action, bool) {
	if len(payload) > 4096 {
		return model.Action{}, false
	}
	var p actionPayload
	if json.Unmarshal([]byte(payload), &p) != nil || !actionTypes[p.T] {
		return model.Action{}, false
	}
	a := model.Action{Type: p.T, Target: clip(p.Target, 120), Selector: clip(p.Sel, 200), Detail: clip(p.D, 160)}
	if u, err := url.Parse(p.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "file") {
		a.URL = clip(p.URL, 500)
	}
	return a, true
}

func (m *Manager) bindingCalled(sessionID string, raw json.RawMessage) {
	var p struct {
		Name    string `json:"name"`
		Payload string `json:"payload"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Name != bindingName || !m.recording(sessionID) {
		return
	}
	a, ok := parseAction(p.Payload)
	if !ok {
		return
	}
	a.TabID = m.tabOf(sessionID)
	a.Time = actionTime(p.Payload, time.Now())
	if a.TabID == "" || !m.limiter.allow(a.TabID, a.Time) {
		return
	}
	m.st.AddAction(a)
}

// actionTime uses the page's own event time when it is plausible: it uses
// the same clock as Chrome's request timestamps, while the binding message
// arrives a little later. Implausible values (a page lying, or a skewed
// clock) fall back to the arrival time.
func actionTime(payload string, arrived time.Time) time.Time {
	var p struct {
		TS float64 `json:"ts"`
	}
	if json.Unmarshal([]byte(payload), &p) != nil || p.TS <= 0 {
		return arrived
	}
	t := time.UnixMilli(int64(p.TS))
	if d := arrived.Sub(t); d < -time.Second || d > 5*time.Second {
		return arrived
	}
	return t
}

// navigated records a full page load as an action.
func (m *Manager) navigated(tabID, rawURL string) {
	if tabID == "" || isBlank(rawURL) || isInternalURL(rawURL) {
		return
	}
	d := rawURL
	if u, err := url.Parse(rawURL); err == nil {
		d = u.Path
		if u.RawQuery != "" {
			d += "?" + u.RawQuery
		}
	}
	m.st.AddAction(model.Action{TabID: tabID, Time: time.Now(), Type: "navigate", URL: clip(rawURL, 500), Detail: "load " + clip(d, 150)})
}

// actionsEnabled reports whether the page script is injected.
func (m *Manager) actionsEnabled() bool {
	return m.cfg.Capture.Actions == nil || *m.cfg.Capture.Actions
}

// installActions adds the binding and page script to a page session. Must
// run before the target resumes, so the script sees the first page load.
func (m *Manager) installActions(ctx context.Context, sessionID string) {
	send := func(method string, params any) {
		if err := m.conn.Send(ctx, sessionID, method, params, nil); err != nil {
			m.log.Debug("actions setup", "method", method, "err", err)
		}
	}
	send("Runtime.addBinding", map[string]any{"name": bindingName})
	send("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": actionScript, "runImmediately": true})
	// Pages that were already loaded (attach mode) get it now too; the script
	// guards against running twice.
	send("Runtime.evaluate", map[string]any{"expression": actionScript, "silent": true})
}

// ---- screenshots ----

// Screenshot takes a JPEG of a tab's page ("" = any recorded page).
func (m *Manager) Screenshot(ctx context.Context, tabID string) ([]byte, string, error) {
	sess := m.anyPage()
	if tabID != "" {
		sess = m.pageSession(tabID)
	}
	if sess == nil {
		return nil, "", errors.New("no recorded page for that tab")
	}
	c, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var out struct {
		Data []byte `json:"data"`
	}
	err := m.conn.Send(c, sess.id, "Page.captureScreenshot", map[string]any{
		"format": "jpeg", "quality": 55, "optimizeForSpeed": true,
	}, &out)
	if err != nil {
		return nil, "", fmt.Errorf("screenshot: %w", err)
	}
	u := ""
	if t, ok := m.st.Tab(sess.tabID); ok {
		u = t.URL
	}
	return out.Data, u, nil
}

// pageSession finds a tab's page session by ID or by a unique ID prefix
// (the CLI shows short IDs), case-insensitively.
func (m *Manager) pageSession(tabID string) *session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var hit *session
	for _, s := range m.sessions {
		if s.parent != "" || s.typ != "page" || s.leaving {
			continue
		}
		if strings.EqualFold(s.tabID, tabID) {
			return s
		}
		if len(tabID) >= 4 && len(s.tabID) >= len(tabID) && strings.EqualFold(s.tabID[:len(tabID)], tabID) {
			if hit != nil && hit.tabID != s.tabID {
				return nil // ambiguous
			}
			hit = s
		}
	}
	return hit
}

// ScreenshotTab takes a screenshot and keeps it in the store.
func (m *Manager) ScreenshotTab(ctx context.Context, tabID, reason string) (model.Screenshot, error) {
	if tabID == "" {
		if items, _ := m.st.Query(store.Filter{Limit: 1}); len(items) > 0 {
			tabID = items[0].TabID
		}
	}
	sess := m.anyPage()
	if tabID != "" {
		sess = m.pageSession(tabID)
	}
	if sess == nil {
		return model.Screenshot{}, errors.New("no recorded page for that tab")
	}
	tabID = sess.tabID
	data, u, err := m.Screenshot(ctx, tabID)
	if err != nil {
		return model.Screenshot{}, err
	}
	return m.st.AddScreenshot(model.Screenshot{TabID: tabID, Time: time.Now(), Reason: reason, URL: u, Format: "jpeg", Data: data}), nil
}

func (m *Manager) anyPage() *session {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.parent == "" && s.typ == "page" && !s.leaving {
			return s
		}
	}
	return nil
}

// screenshotsOnFailure takes a screenshot shortly after an API call or page
// load fails, or an uncaught exception, so a capsule can show what the user
// saw. At most one per tab every 5 seconds.
func (m *Manager) screenshotsOnFailure(ctx context.Context) {
	if m.cfg.Capture.Screenshots != nil && !*m.cfg.Capture.Screenshots {
		return
	}
	sub := m.st.Subscribe(256)
	defer sub.Close()
	lastShot := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.C():
			if !ok {
				return // lagged: failure screenshots are best effort
			}
			tab, reason := failureOf(ev)
			if tab == "" || time.Since(lastShot[tab]) < 5*time.Second {
				continue
			}
			lastShot[tab] = time.Now()
			go func() {
				// Give the page a moment to render its error state.
				select {
				case <-ctx.Done():
					return
				case <-time.After(400 * time.Millisecond):
				}
				if _, err := m.ScreenshotTab(ctx, tab, reason); err != nil {
					m.log.Debug("failure screenshot", "err", err)
				}
			}()
		}
	}
}

func failureOf(ev store.Event) (tab, reason string) {
	switch {
	case ev.Kind == store.KindRequest && ev.Request != nil:
		r := ev.Request
		if !r.State.Terminal() || r.IsCanceled() || !r.IsError() {
			return "", ""
		}
		switch r.ResourceType {
		case "fetch", "xhr", "document":
		default:
			return "", ""
		}
		what := "failed"
		if r.Status > 0 {
			what = fmt.Sprintf("failed (%d)", r.Status)
		}
		return r.TabID, fmt.Sprintf("request #%d %s %s %s", r.ID, r.Method, r.Path, what)
	case ev.Kind == store.KindConsole && ev.Console != nil && ev.Console.Source == "exception":
		return ev.Console.TabID, "uncaught exception: " + clip(ev.Console.Text, 80)
	}
	return "", ""
}

// BrowserVersion returns the browser product ("Chrome/158.0…") and user agent.
func (m *Manager) BrowserVersion(ctx context.Context) (product, userAgent string) {
	var out struct {
		Product   string `json:"product"`
		UserAgent string `json:"userAgent"`
	}
	if err := m.conn.Send(ctx, "", "Browser.getVersion", nil, &out); err != nil {
		return "", ""
	}
	return out.Product, out.UserAgent
}
