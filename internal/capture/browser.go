package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/store"
)

// Browser control for agents (Agent Mode). Everything runs in the panel's
// isolated world: the element refs live in a Map the page can't reach, and
// input goes through Input.dispatch*, so the app sees ordinary trusted
// events. The API layer decides who may call these and asks the user.

// ErrNoPanel means the tab has no Devpeek world to work through.
var ErrNoPanel = errors.New("browser control needs the Devpeek panel, which only exists in the browser Devpeek launched")

// browserScript defines __dpB in the isolated world. It never changes the
// page's DOM.
const browserScript = `(() => {
  if (globalThis.__dpB) return true;
  const refs = new Map(), byEl = new WeakMap();
  let next = 1;
  const clip = (s, n) => { s = String(s == null ? "" : s).replace(/\s+/g, " ").trim(); return s.length > n ? s.slice(0, n - 1) + "…" : s; };
  const q = (s) => JSON.stringify(s);
  const refOf = (el) => { let r = byEl.get(el); if (!r) { r = "e" + next++; byEl.set(el, r); } refs.set(r, el); return r; };
  const inputRole = (el) => {
    const t = (el.type || "text").toLowerCase();
    const m = { checkbox: "checkbox", radio: "radio", button: "button", submit: "button", reset: "button", image: "button", range: "slider", file: "file", hidden: "", number: "spinbutton", search: "searchbox" };
    return t in m ? m[t] : "textbox";
  };
  const roleOf = (el) => {
    const r = el.getAttribute("role");
    if (r) return r.split(" ")[0];
    switch (el.tagName) {
      case "INPUT": return inputRole(el);
      case "A": return el.hasAttribute("href") ? "link" : "";
      case "BUTTON": case "SUMMARY": return "button";
      case "SELECT": return el.multiple ? "listbox" : "combobox";
      case "TEXTAREA": return "textbox";
    }
    return el.isContentEditable && el.getAttribute("contenteditable") !== null ? "textbox" : "";
  };
  const interactive = new Set(["link", "button", "checkbox", "radio", "textbox", "searchbox", "combobox", "listbox", "option", "menuitem",
    "menuitemcheckbox", "menuitemradio", "tab", "switch", "slider", "spinbutton", "file", "treeitem"]);
  const landmarks = { NAV: "navigation", MAIN: "main", FORM: "form", DIALOG: "dialog", HEADER: "banner", FOOTER: "contentinfo", ASIDE: "complementary", TABLE: "table", UL: "list", OL: "list" };
  const nameOf = (el) => {
    const by = el.getAttribute("aria-labelledby");
    if (by) { const t = by.split(/\s+/).map((id) => { const n = document.getElementById(id); return n ? n.innerText : ""; }).join(" "); if (t.trim()) return clip(t, 80); }
    const a = el.getAttribute("aria-label") || el.getAttribute("title");
    if (a) return clip(a, 80);
    if (el.labels && el.labels.length) return clip(el.labels[0].innerText, 80);
    if (el.tagName === "INPUT" && /^(submit|button|reset)$/i.test(el.type)) return clip(el.value, 80);
    if (el.placeholder) return clip(el.placeholder, 80);
    if (el.tagName === "IMG") return clip(el.alt, 80);
    if (/^(INPUT|SELECT|TEXTAREA)$/.test(el.tagName)) return clip(el.name || el.id, 80);
    return clip(el.innerText || el.textContent, 80);
  };
  const secret = (el) => el.tagName === "INPUT" && (/^password$/i.test(el.type) || /cc-|one-time-code/i.test(el.autocomplete || ""));
  const describe = (el) => { const r = roleOf(el) || el.tagName.toLowerCase(), n = nameOf(el); return n ? r + " " + q(n) : r; };
  const hidden = (el) => {
    if (el.hidden) return true;
    const cs = getComputedStyle(el);
    return cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse";
  };
  const state = (el, role) => {
    const out = [];
    if (role === "textbox" || role === "searchbox" || role === "spinbutton" || role === "slider") {
      const v = "value" in el ? el.value : el.innerText;
      if (secret(el)) out.push(v ? "value hidden" : "empty");
      else if (v) out.push("value=" + q(clip(v, 80)));
    }
    if (role === "checkbox" || role === "radio" || role === "switch") out.push(el.checked || el.getAttribute("aria-checked") === "true" ? "checked" : "unchecked");
    if (el.tagName === "SELECT") {
      const opts = Array.from(el.options);
      const sel = opts.filter((o) => o.selected).map((o) => q(clip(o.text, 40)));
      if (sel.length) out.push("selected " + sel.join(", "));
      out.push("options " + opts.slice(0, 15).map((o) => q(clip(o.text, 30))).join(" ") + (opts.length > 15 ? " …" : ""));
    }
    if (role === "link") { const h = el.getAttribute("href"); if (h && !/^javascript:/i.test(h)) out.push("→ " + clip(h, 80)); }
    if (el.disabled || el.getAttribute("aria-disabled") === "true") out.push("disabled");
    if (el.getAttribute("aria-expanded")) out.push(el.getAttribute("aria-expanded") === "true" ? "expanded" : "collapsed");
    if (el.required) out.push("required");
    if (el.getAttribute("aria-invalid") === "true") out.push("invalid");
    return out.length ? " (" + out.join(", ") + ")" : "";
  };
  const skip = new Set(["SCRIPT", "STYLE", "NOSCRIPT", "TEMPLATE", "HEAD", "META", "LINK", "svg", "SVG"]);
  const ownText = (el) => { let t = ""; for (const n of el.childNodes) if (n.nodeType === 3) t += n.nodeValue + " "; return clip(t, 200); };
  const snapshot = (max) => {
    for (const [r, el] of refs) if (!el.isConnected) refs.delete(r);
    const lines = [];
    let chars = 0, cut = false, seen = 0;
    const push = (d, s) => {
      if (cut) return;
      const line = "  ".repeat(Math.min(d, 10)) + "- " + s;
      if (chars + line.length > max) { cut = true; return; }
      lines.push(line); chars += line.length + 1;
    };
    const walk = (el, d) => {
      for (const c of el.children) {
        if (cut || ++seen > 6000) { cut = true; return; }
        if (skip.has(c.tagName) || c.localName === "devpeek-panel") continue;
        if (hidden(c)) continue;
        const role = roleOf(c);
        if (/^H[1-6]$/.test(c.tagName) || role === "heading") { push(d, "heading " + q(clip(c.innerText, 120))); continue; }
        if (interactive.has(role)) { push(d, role + " " + q(nameOf(c)) + " [" + refOf(c) + "]" + state(c, role)); continue; }
        if (c.tagName === "IMG") { if (c.alt) push(d, "img " + q(clip(c.alt, 80))); continue; }
        if (c.tagName === "IFRAME") { push(d, "iframe " + q(clip(c.src, 80)) + " (not entered)"); continue; }
        const lm = landmarks[c.tagName] || (["navigation", "main", "form", "dialog", "alert", "status", "region", "table", "list", "alertdialog"].includes(role) ? role : "");
        const t = ownText(c);
        if (lm) {
          const n = c.getAttribute("aria-label") || (c.tagName === "FORM" ? c.getAttribute("name") || c.id : "");
          push(d, lm + (n ? " " + q(clip(n, 60)) : "") + (role === "alert" || role === "status" ? ": " + q(clip(c.innerText, 160)) : ""));
          if (role === "alert" || role === "status") continue;
          if (t) push(d + 1, "text " + q(t));
          walk(c, d + 1);
          continue;
        }
        if (t) push(d, "text " + q(t));
        walk(c, d);
      }
    };
    if (document.body) walk(document.body, 0);
    return { url: location.href, title: document.title, text: lines.join("\n"), cut };
  };
  const target = (ref, sel) => {
    let el = null;
    if (ref) {
      el = refs.get(ref);
      if (!el || !el.isConnected) return { error: "No element " + ref + " on the page now; call browser_snapshot for fresh refs." };
    } else {
      try { el = document.querySelector(sel); } catch (e) { return { error: "invalid selector " + sel }; }
      if (!el) return { error: "nothing on the page matches " + sel };
    }
    return { el };
  };
  const point = (ref, sel) => {
    const t = target(ref, sel);
    if (t.error) return t;
    const el = t.el, desc = describe(el);
    el.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
    const r = el.getBoundingClientRect();
    if (r.width < 1 || r.height < 1 || hidden(el)) return { error: desc + " isn't visible" };
    const x = r.left + r.width / 2, y = r.top + r.height / 2;
    if (x < 0 || y < 0 || x > innerWidth || y > innerHeight) return { error: desc + " is outside the window" };
    const top = document.elementFromPoint(x, y);
    const underPanel = !!top && top.localName === "devpeek-panel";
    if (top && !underPanel && top !== el && !el.contains(top) && top.control !== el && !(top.contains(el) && getComputedStyle(el).pointerEvents === "none")) {
      return { error: desc + " is covered by " + describe(top) };
    }
    return { x, y, desc, underPanel, disabled: !!el.disabled };
  };
  const info = (ref, sel) => { const t = target(ref, sel); if (t.error) return t; return { desc: describe(t.el), secret: secret(t.el), tag: t.el.tagName.toLowerCase(), type: (t.el.type || "").toLowerCase() }; };
  const nativeSet = (el, v) => {
    const proto = el.tagName === "SELECT" ? HTMLSelectElement.prototype : el.tagName === "TEXTAREA" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value").set.call(el, v);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  };
  const prepType = (ref, clear) => {
    const t = target(ref, "");
    if (t.error) return t;
    const el = t.el;
    el.focus();
    if (el.tagName === "INPUT" && /^(date|time|datetime-local|month|week|color|range)$/i.test(el.type)) return { direct: true };
    if (clear) {
      if (typeof el.select === "function") el.select();
      else if (el.isContentEditable) { const s = getSelection(), rg = document.createRange(); rg.selectNodeContents(el); s.removeAllRanges(); s.addRange(rg); }
    }
    return { direct: false };
  };
  const setDirect = (ref, v) => { const t = target(ref, ""); if (t.error) return t; nativeSet(t.el, v); return { value: t.el.value }; };
  const choose = (ref, sel, option) => {
    const t = target(ref, sel);
    if (t.error) return t;
    const el = t.el;
    if (el.tagName !== "SELECT") return { error: describe(el) + " isn't a dropdown; click it and pick the option instead" };
    const want = String(option).trim().toLowerCase();
    const o = Array.from(el.options).find((o) => o.value.toLowerCase() === want || o.text.trim().toLowerCase() === want);
    if (!o) return { error: "no option " + q(option) + " in " + describe(el) };
    nativeSet(el, o.value);
    return { chosen: o.text.trim() };
  };
  const checked = (sel) => { const t = target("", sel); if (t.error) return t; return { checked: !!t.el.checked }; };
  const focus = (sel) => { const t = target("", sel); if (t.error) return t; t.el.focus(); return { desc: describe(t.el) }; };
  const submit = (sel) => {
    const t = target("", sel);
    if (t.error) return t;
    const f = t.el.tagName === "FORM" ? t.el : t.el.form || t.el.closest("form");
    if (!f) return { error: "no form at " + sel };
    if (typeof f.requestSubmit === "function") f.requestSubmit(); else f.submit();
    return { desc: describe(f) };
  };
  globalThis.__dpB = { snapshot, point, info, prepType, setDirect, choose, checked, focus, submit };
  return true;
})()`

// BrowserPage is a text snapshot of a page.
type BrowserPage struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Cut   bool   `json:"cut,omitempty"`
}

// BrowserTarget is where an action lands.
type BrowserTarget struct {
	Desc string  `json:"desc"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
}

// evalB runs one __dpB call in the panel world and decodes its result. A
// result with an "error" field becomes an error.
func (m *Manager) evalB(ctx context.Context, sess *session, call string, out any) error {
	pc := m.panelContext(sess.id)
	if pc == 0 {
		return ErrNoPanel
	}
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	err := m.conn.Send(ctx, sess.id, "Runtime.evaluate", map[string]any{
		"expression": browserScript + " && globalThis.__dpB." + call,
		"contextId":  pc, "returnByValue": true, "awaitPromise": true, "silent": true,
	}, &res)
	if err != nil {
		return err
	}
	if d := res.ExceptionDetails; d != nil {
		msg := d.Text
		if d.Exception != nil {
			msg = d.Exception.Description
		}
		return fmt.Errorf("page script failed: %s", firstLine(msg))
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(res.Result.Value, &e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	if out != nil {
		return json.Unmarshal(res.Result.Value, out)
	}
	return nil
}

func jsArgs(args ...any) string {
	parts := make([]string, len(args))
	for i, a := range args {
		b, _ := json.Marshal(a)
		parts[i] = string(b)
	}
	return strings.Join(parts, ", ")
}

func (m *Manager) browserSession(tabID string) (*session, error) {
	sess := m.pageForTab(tabID)
	if sess == nil {
		return nil, errors.New("no recorded page for that tab")
	}
	if !m.panelOn() {
		return nil, ErrNoPanel
	}
	return sess, nil
}

// BrowserSnapshot returns the page as text with refs ([e12]) for the
// elements an agent can act on.
func (m *Manager) BrowserSnapshot(ctx context.Context, tabID string, maxChars int) (BrowserPage, error) {
	var p BrowserPage
	sess, err := m.browserSession(tabID)
	if err != nil {
		return p, err
	}
	if maxChars <= 0 {
		maxChars = 12000
	}
	err = m.evalB(ctx, sess, "snapshot("+jsArgs(maxChars)+")", &p)
	return p, err
}

// BrowserDescribe names the element behind a ref or selector, for approval
// questions, and says whether it holds a secret.
func (m *Manager) BrowserDescribe(ctx context.Context, tabID, ref, css string) (desc string, secret bool, err error) {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return "", false, err
	}
	var out struct {
		Desc   string `json:"desc"`
		Secret bool   `json:"secret"`
	}
	err = m.evalB(ctx, sess, "info("+jsArgs(ref, css)+")", &out)
	return out.Desc, out.Secret, err
}

// BrowserClick clicks an element (by ref, or by CSS selector when ref is
// empty) with real mouse events at its centre.
func (m *Manager) BrowserClick(ctx context.Context, tabID, ref, css string) (BrowserTarget, error) {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return BrowserTarget{}, err
	}
	return m.click(ctx, sess, ref, css)
}

func (m *Manager) click(ctx context.Context, sess *session, ref, css string) (BrowserTarget, error) {
	var pt struct {
		BrowserTarget
		UnderPanel bool `json:"underPanel"`
		Disabled   bool `json:"disabled"`
	}
	if err := m.evalB(ctx, sess, "point("+jsArgs(ref, css)+")", &pt); err != nil {
		return BrowserTarget{}, err
	}
	if pt.Disabled {
		return pt.BrowserTarget, fmt.Errorf("%s is disabled", pt.Desc)
	}
	if pt.UnderPanel {
		// The panel sits over the element: hide it for the click.
		pc := m.panelContext(sess.id)
		_ = m.conn.Send(ctx, sess.id, "Runtime.evaluate", map[string]any{
			"expression": "globalThis.__devpeekPanelCapture && globalThis.__devpeekPanelCapture(true, null, true)",
			"contextId":  pc, "awaitPromise": true, "silent": true}, nil)
		defer func() {
			_ = m.conn.Send(context.WithoutCancel(ctx), sess.id, "Runtime.evaluate", map[string]any{
				"expression": "globalThis.__devpeekPanelCapture && globalThis.__devpeekPanelCapture(false)",
				"contextId":  pc, "silent": true}, nil)
		}()
	}
	m.markAgent(sess, "click")
	for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		p := map[string]any{"type": typ, "x": pt.X, "y": pt.Y, "button": "left", "clickCount": 1}
		if typ == "mouseMoved" {
			p = map[string]any{"type": typ, "x": pt.X, "y": pt.Y}
		}
		if err := m.conn.Send(ctx, sess.id, "Input.dispatchMouseEvent", p, nil); err != nil {
			return pt.BrowserTarget, err
		}
	}
	m.markAgent(sess)
	return pt.BrowserTarget, nil
}

// BrowserType types text into a field: it clicks the field, selects what's
// in it (clear), and inserts the text as the keyboard would. Date, time,
// colour and range inputs get their value set directly, with input and
// change events, because they don't take typed text.
func (m *Manager) BrowserType(ctx context.Context, tabID, ref, text string, clear, submit bool) (BrowserTarget, error) {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return BrowserTarget{}, err
	}
	t, err := m.click(ctx, sess, ref, "")
	if err != nil {
		return t, err
	}
	var prep struct {
		Direct bool `json:"direct"`
	}
	if err := m.evalB(ctx, sess, "prepType("+jsArgs(ref, clear)+")", &prep); err != nil {
		return t, err
	}
	if prep.Direct {
		m.markAgent(sess, "change")
	} else {
		m.markAgent(sess)
	}
	if prep.Direct {
		if err := m.evalB(ctx, sess, "setDirect("+jsArgs(ref, text)+")", nil); err != nil {
			return t, err
		}
	} else {
		if clear {
			_ = m.key(ctx, sess, "Delete")
		}
		if text != "" {
			if err := m.conn.Send(ctx, sess.id, "Input.insertText", map[string]any{"text": text}, nil); err != nil {
				return t, err
			}
		}
	}
	if submit {
		if err := m.key(ctx, sess, "Enter"); err != nil {
			return t, err
		}
	}
	m.markAgent(sess)
	return t, nil
}

// BrowserSelect picks an option (by value or visible text) in a <select>.
func (m *Manager) BrowserSelect(ctx context.Context, tabID, ref, option string) (string, error) {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return "", err
	}
	if _, err := m.click(ctx, sess, ref, ""); err != nil {
		return "", err
	}
	// Close the native dropdown the click may have opened.
	_ = m.key(ctx, sess, "Escape")
	var out struct {
		Chosen string `json:"chosen"`
	}
	m.markAgent(sess, "change")
	err = m.evalB(ctx, sess, "choose("+jsArgs(ref, "", option)+")", &out)
	return out.Chosen, err
}

type keyDef struct {
	code string
	vk   int
	text string
}

var keys = map[string]keyDef{
	"Enter": {"Enter", 13, "\r"}, "Tab": {"Tab", 9, ""}, "Escape": {"Escape", 27, ""}, "Backspace": {"Backspace", 8, ""},
	"Delete": {"Delete", 46, ""}, "ArrowUp": {"ArrowUp", 38, ""}, "ArrowDown": {"ArrowDown", 40, ""},
	"ArrowLeft": {"ArrowLeft", 37, ""}, "ArrowRight": {"ArrowRight", 39, ""}, "Home": {"Home", 36, ""},
	"End": {"End", 35, ""}, "PageUp": {"PageUp", 33, ""}, "PageDown": {"PageDown", 34, ""}, " ": {"Space", 32, " "},
}

// KeyName normalises a key name ("enter", "esc", "space"), or returns "".
func KeyName(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "esc":
		return "Escape"
	case "space", "spacebar":
		return " "
	case "up":
		return "ArrowUp"
	case "down":
		return "ArrowDown"
	case "left":
		return "ArrowLeft"
	case "right":
		return "ArrowRight"
	case "del":
		return "Delete"
	case "return":
		return "Enter"
	}
	for name := range keys {
		if strings.EqualFold(name, strings.TrimSpace(k)) {
			return name
		}
	}
	return ""
}

// BrowserPress presses one key in the focused element.
func (m *Manager) BrowserPress(ctx context.Context, tabID, key string) error {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return err
	}
	name := KeyName(key)
	if name == "" {
		return fmt.Errorf("unknown key %q", key)
	}
	m.markAgent(sess)
	err = m.key(ctx, sess, name)
	m.markAgent(sess)
	return err
}

func (m *Manager) key(ctx context.Context, sess *session, name string) error {
	k, ok := keys[name]
	if !ok {
		return fmt.Errorf("unknown key %q", name)
	}
	if name == "Enter" || name == "Escape" {
		m.markAgent(sess, "key") // the page records these two keys
	} else {
		m.markAgent(sess)
	}
	down := map[string]any{"type": "rawKeyDown", "key": name, "code": k.code, "windowsVirtualKeyCode": k.vk, "nativeVirtualKeyCode": k.vk}
	if k.text != "" {
		down["type"] = "keyDown"
		down["text"] = k.text
		down["unmodifiedText"] = k.text
	}
	if err := m.conn.Send(ctx, sess.id, "Input.dispatchKeyEvent", down, nil); err != nil {
		return err
	}
	return m.conn.Send(ctx, sess.id, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": name, "code": k.code, "windowsVirtualKeyCode": k.vk, "nativeVirtualKeyCode": k.vk}, nil)
}

// BrowserNavigate opens a URL in the tab (or reloads it when url is "") and
// waits for the load event (15 seconds at most).
func (m *Manager) BrowserNavigate(ctx context.Context, tabID, url string) error {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return err
	}
	start := time.Now()
	m.markAgent(sess)
	m.mu.Lock()
	sess.agentNav = true
	m.mu.Unlock()
	if url == "" {
		err = m.conn.Send(ctx, sess.id, "Page.reload", map[string]any{}, nil)
	} else {
		var out struct {
			ErrorText string `json:"errorText"`
		}
		err = m.conn.Send(ctx, sess.id, "Page.navigate", map[string]any{"url": url}, &out)
		if err == nil && out.ErrorText != "" {
			err = fmt.Errorf("couldn't open %s: %s", url, out.ErrorText)
		}
	}
	if err != nil {
		return err
	}
	if !m.waitLoad(ctx, sess, start, 15*time.Second) {
		return errors.New("the page didn't finish loading within 15 seconds")
	}
	m.settle(ctx, sess.tabID, 3*time.Second)
	return nil
}

// BrowserCurrentURL is the URL of the tab's page.
func (m *Manager) BrowserCurrentURL(tabID string) string {
	if t, ok := m.st.Tab(tabID); ok {
		return t.URL
	}
	return ""
}

// waitLoad waits until the page fires its load event after start.
func (m *Manager) waitLoad(ctx context.Context, sess *session, start time.Time, max time.Duration) bool {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		loaded := sess.lastLoad.After(start)
		m.mu.Unlock()
		if loaded {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return false
}

// settle waits until the tab has no request in flight and none started in
// the last 300 ms, or max has passed.
func (m *Manager) settle(ctx context.Context, tabID string, max time.Duration) {
	start := time.Now()
	deadline := start.Add(max)
	time.Sleep(150 * time.Millisecond)
	for time.Now().Before(deadline) {
		items, _ := m.st.Query(store.Filter{Tab: tabID, Since: start.Add(-2 * time.Second), IncludeCanceled: true, Limit: 200})
		busy := false
		for _, r := range items {
			if r.State == model.StatePending && r.ResourceType != "websocket" && r.ResourceType != "eventsource" {
				busy = true
				break
			}
			if time.Since(r.StartedAt) < 300*time.Millisecond {
				busy = true
				break
			}
		}
		if !busy {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// BrowserScreenshot is a viewport JPEG with the panel hidden and sensitive
// fields covered.
func (m *Manager) BrowserScreenshot(ctx context.Context, tabID string) ([]byte, error) {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return nil, err
	}
	return m.capture(ctx, sess, nil, 70)
}

// WaitReload waits for the page to pick up a code change made after since:
// a full reload, or a hot update (modules fetched again). It then waits for
// the network to go quiet. It returns "" when nothing happened in time.
func (m *Manager) WaitReload(ctx context.Context, tabID string, since time.Time, max time.Duration) (string, error) {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return "", err
	}
	deadline := time.Now().Add(max)
	for {
		m.mu.Lock()
		loaded := sess.lastLoad.After(since)
		m.mu.Unlock()
		if loaded {
			m.settle(ctx, sess.tabID, 5*time.Second)
			return "the page reloaded", nil
		}
		if items, _ := m.st.Query(store.Filter{Tab: sess.tabID, Since: since, Type: "script", Limit: 50}); len(items) > 0 {
			m.settle(ctx, sess.tabID, 5*time.Second)
			return fmt.Sprintf("hot update: %d module(s) loaded again", len(items)), nil
		}
		if time.Now().After(deadline) {
			return "", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// ---- agent and user input ----

// agentWindow is how long after an agent's input the page's reports of
// clicks and keys are counted as the agent's.
const agentWindow = 1500 * time.Millisecond

func (m *Manager) markAgent(sess *session, expect ...string) {
	m.mu.Lock()
	now := time.Now()
	if now.After(sess.agentUntil) || sess.agentExpect == nil {
		sess.agentExpect = map[string]int{}
	}
	for _, t := range expect {
		sess.agentExpect[t]++
	}
	sess.agentUntil = now.Add(agentWindow)
	sess.agentAt = now
	m.mu.Unlock()
}

// agentLoad reports whether a page load in the tab is the agent's: it
// navigated, or its click or key press came just before.
func (m *Manager) agentLoad(tabID string) bool {
	sess := m.pageSession(tabID)
	if sess == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess.agentNav {
		sess.agentNav = false
		return true
	}
	return sess.lastAgent && time.Now().Before(sess.agentUntil)
}

// noteInput classifies an action from the page as the agent's or the
// user's. Each click, key press or direct value change the agent sends owes
// one report of that type; only those are the agent's, so a user who clicks
// while the agent works keeps their step. A submit, change or navigation
// without its own entry follows from the click or key press before it.
func (m *Manager) noteInput(sessionID string, a *model.Action) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[sessionID]
	if s == nil {
		return
	}
	inWindow := time.Now().Before(s.agentUntil)
	agent := false
	if inWindow && s.agentExpect[a.Type] > 0 {
		s.agentExpect[a.Type]--
		agent = true
	} else if a.Type != "click" && a.Type != "key" {
		agent = inWindow && s.lastAgent
	}
	if a.Type == "click" || a.Type == "key" {
		s.lastAgent = agent
	}
	if agent {
		a.By = "agent"
		return
	}
	if a.Type != "navigate" {
		s.userAt = time.Now()
		s.userWhat = a.Target
	}
}

// UserBusy reports a click or key press by the user in the tab within the
// last few seconds, after the agent's last action.
func (m *Manager) UserBusy(tabID string) (string, bool) {
	sess := m.pageSession(tabID)
	if sess == nil {
		return "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !sess.userAt.IsZero() && time.Since(sess.userAt) < 4*time.Second && !sess.userAt.Before(sess.agentAt) {
		return sess.userWhat, true
	}
	return "", false
}

// ---- replaying the user's steps ----

// ReplayStep is one replayed action.
type ReplayStep struct {
	Step string `json:"step"`
	OK   bool   `json:"ok"`
	Note string `json:"note,omitempty"`
}

// Replay repeats recorded user actions in the tab. allowURL decides which
// page loads it may repeat. Typed values aren't recorded, so field edits
// are skipped: the fields keep what they hold now.
func (m *Manager) Replay(ctx context.Context, tabID string, actions []model.Action, allowURL func(string) bool) ([]ReplayStep, error) {
	sess, err := m.browserSession(tabID)
	if err != nil {
		return nil, err
	}
	var out []ReplayStep
	prevSubmitter := false
	for i, a := range actions {
		if ctx.Err() != nil {
			break
		}
		label := a.Type
		if a.Target != "" {
			label += " " + a.Target
		}
		if a.Detail != "" && a.Type != "click" {
			label += " (" + a.Detail + ")"
		}
		st := ReplayStep{Step: label, OK: true}
		switch a.Type {
		case "navigate":
			if !strings.HasPrefix(a.Detail, "load ") {
				st.Note = "follows from the step before"
				break
			}
			if i > 0 && actions[i-1].Type != "navigate" {
				st.Note = "follows from the step before"
				break
			}
			if !allowURL(a.URL) {
				st.OK, st.Note = false, "skipped: not an allowed address"
				break
			}
			if err := m.BrowserNavigate(ctx, tabID, a.URL); err != nil {
				st.OK, st.Note = false, err.Error()
			}
		case "click":
			if a.Selector == "" {
				st.OK, st.Note = false, "no selector was recorded"
				break
			}
			if _, err := m.click(ctx, sess, "", a.Selector); err != nil {
				st.OK, st.Note = false, err.Error()
			}
		case "change":
			switch {
			case strings.HasPrefix(a.Detail, "chose "):
				opt := strings.Trim(strings.TrimPrefix(a.Detail, "chose "), `"`)
				m.markAgent(sess, "change")
				if err := m.evalB(ctx, sess, "choose("+jsArgs("", a.Selector, opt)+")", nil); err != nil {
					st.OK, st.Note = false, err.Error()
				}
			case a.Detail == "checked" || a.Detail == "unchecked":
				var c struct {
					Checked bool `json:"checked"`
				}
				if err := m.evalB(ctx, sess, "checked("+jsArgs(a.Selector)+")", &c); err != nil {
					st.OK, st.Note = false, err.Error()
				} else if c.Checked != (a.Detail == "checked") {
					if _, err := m.click(ctx, sess, "", a.Selector); err != nil {
						st.OK, st.Note = false, err.Error()
					}
				} else {
					st.Note = "already " + a.Detail
				}
			default:
				st.Note = "skipped: typed values aren't recorded; the field keeps what it holds now"
			}
		case "key":
			if a.Selector != "" {
				_ = m.evalB(ctx, sess, "focus("+jsArgs(a.Selector)+")", nil)
			}
			m.markAgent(sess)
			if err := m.key(ctx, sess, a.Detail); err != nil {
				st.OK, st.Note = false, err.Error()
			}
		case "submit":
			if prevSubmitter {
				st.Note = "follows from the step before"
				break
			}
			m.markAgent(sess, "submit")
			if err := m.evalB(ctx, sess, "submit("+jsArgs(a.Selector)+")", nil); err != nil {
				st.OK, st.Note = false, err.Error()
			}
		default:
			st.Note = "skipped"
		}
		prevSubmitter = (a.Type == "click" && (strings.HasPrefix(a.Target, "button") || strings.Contains(a.Target, "submit"))) ||
			(a.Type == "key" && a.Detail == "Enter")
		out = append(out, st)
		m.settle(ctx, tabID, 3*time.Second)
	}
	return out, nil
}
