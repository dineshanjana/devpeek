// Devpeek Agent Mode panel.
//
// Runs in an isolated JavaScript world named "devpeek" that Devpeek creates
// in each page of its own browser window. The page's scripts run in the main
// world and can't see anything defined here: not the bridge function, not the
// receive function, not the panel's elements (they live in a closed shadow
// root). The DOM is built with createElement/textContent only, so pages with
// Trusted Types or strict CSP don't break it.
(() => {
  "use strict";
  if (globalThis.__devpeekPanelLoaded) return;
  globalThis.__devpeekPanelLoaded = true;
  if (window.top !== window) return; // top frame only
  const bridge = globalThis.__devpeekPanel;
  if (typeof bridge !== "function") return;

  // ---- bridge ----
  let seq = 0;
  const pending = new Map();
  const call = (op, args) => new Promise((resolve, reject) => {
    const id = ++seq;
    const timer = setTimeout(() => {
      if (pending.delete(id)) reject(new Error("Devpeek didn't answer. Is it still running?"));
    }, op === "send" ? 90000 : 20000);
    pending.set(id, { resolve, reject, timer });
    try { bridge(JSON.stringify({ id, op, args: args || {} })); }
    catch (e) { clearTimeout(timer); pending.delete(id); reject(e); }
  });
  globalThis.__devpeekPanelRecv = (msg) => {
    if (!msg || typeof msg !== "object") return;
    if (msg.reply) {
      const p = pending.get(msg.reply);
      if (!p) return;
      pending.delete(msg.reply);
      clearTimeout(p.timer);
      if (msg.error) p.reject(new Error(msg.error)); else p.resolve(msg.data);
      return;
    }
    onEvent(msg);
  };

  // ---- tiny DOM helper (no innerHTML) ----
  const h = (tag, attrs, ...kids) => {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k === "class") el.className = v;
      // CSSOM, not the style attribute: a strict style-src CSP blocks the attribute.
      else if (k === "style") for (const [p, pv] of Object.entries(v)) el.style.setProperty(p, String(pv));
      else if (k.startsWith("on")) el.addEventListener(k.slice(2), (e) => { if (e.isTrusted) v(e); });
      else el.setAttribute(k, v === true ? "" : String(v));
    }
    for (const k of kids.flat()) {
      if (k == null || k === false) continue;
      el.append(k instanceof Node ? k : document.createTextNode(String(k)));
    }
    return el;
  };
  const clear = (el) => { while (el.firstChild) el.firstChild.remove(); };

  // ---- styles ----
  const css = `
:host { all: initial; }
* { box-sizing: border-box; }
.root { font: 13px/1.45 system-ui, -apple-system, "Segoe UI", Roboto, sans-serif; color: #e6edf3; }
.launcher { position: fixed; left: 0; top: 42%; width: 40px; height: 46px; background: #161b22; border: 1px solid #30363d;
  border-left: none; border-radius: 0 11px 11px 0; display: flex; align-items: center; justify-content: center; cursor: pointer;
  box-shadow: 0 6px 20px rgba(0,0,0,.3); pointer-events: auto; }
.launcher:hover { background: #1c2330; }
.logo { width: 20px; height: 20px; border-radius: 50%; border: 3px solid #58a6ff; position: relative; }
.logo::after { content: ""; position: absolute; inset: 3px; border-radius: 50%; background: #58a6ff; }
.badge { position: absolute; top: -7px; right: -7px; min-width: 19px; height: 19px; padding: 0 5px; border-radius: 10px; background: #f85149;
  color: #fff; font: 700 11px/19px system-ui, sans-serif; text-align: center; border: 2px solid #0d1117; }
.tip { position: fixed; left: 48px; top: calc(42% + 9px); background: #161b22; border: 1px solid #30363d; border-radius: 8px; padding: 5px 10px;
  font-size: 12px; white-space: nowrap; display: none; pointer-events: none; }
.launcher:hover + .tip { display: block; }
.panel { position: fixed; top: 0; right: 0; bottom: 0; width: 380px; background: #0d1117; border-left: 1px solid #30363d;
  display: flex; flex-direction: column; box-shadow: -10px 0 30px rgba(0,0,0,.3); pointer-events: auto; }
.head { display: flex; align-items: center; gap: 9px; padding: 11px 14px; background: #161b22; border-bottom: 1px solid #30363d; }
.head .title { font-weight: 700; font-size: 14px; }
.head .x { margin-left: auto; cursor: pointer; color: #8b949e; font-size: 16px; padding: 0 4px; background: none; border: none; }
.head .x:hover { color: #e6edf3; }
.sub { font-size: 11.5px; color: #8b949e; padding: 6px 14px; border-bottom: 1px solid #30363d; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.body { flex: 1; overflow-y: auto; padding: 12px 14px; display: flex; flex-direction: column; gap: 9px; }
.sect { font: 700 10.5px system-ui, sans-serif; color: #8b949e; text-transform: uppercase; letter-spacing: .06em; margin-top: 2px; }
.chip { display: flex; gap: 9px; align-items: flex-start; background: #161b22; border: 1px solid #30363d; border-radius: 9px; padding: 7px 9px; }
.chip.off { opacity: .45; }
.chip .ic { width: 18px; text-align: center; flex: none; }
.chip .main { flex: 1; min-width: 0; }
.chip .l1 { font-weight: 600; overflow-wrap: anywhere; }
.chip .l2 { color: #8b949e; font-size: 11.5px; overflow-wrap: anywhere; }
.chip .rm { flex: none; cursor: pointer; color: #8b949e; background: none; border: none; font-size: 13px; padding: 0 2px; }
.chip .rm:hover { color: #e6edf3; }
.mono { font-family: ui-monospace, "Cascadia Code", Consolas, monospace; font-size: 11.5px; }
.ok { color: #3fb950; } .bad { color: #f85149; } .warn { color: #d29922; } .link { color: #58a6ff; }
.btn { background: #21262d; color: #e6edf3; border: 1px solid #30363d; border-radius: 8px; padding: 6px 11px; font: 600 12.5px system-ui, sans-serif; cursor: pointer; }
.btn:hover { border-color: #8b949e; }
.btn.primary { background: #58a6ff; color: #0d1117; border-color: #58a6ff; }
.btn.primary:disabled { opacity: .5; cursor: default; }
.row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.foot { border-top: 1px solid #30363d; padding: 10px 14px; background: #161b22; display: flex; flex-direction: column; gap: 8px; }
textarea { width: 100%; min-height: 64px; max-height: 180px; resize: vertical; background: #0d1117; color: #e6edf3; border: 1px solid #30363d;
  border-radius: 9px; padding: 8px 10px; font: 13px/1.45 system-ui, sans-serif; outline: none; }
textarea:focus { border-color: #58a6ff; box-shadow: 0 0 0 3px rgba(88,166,255,.15); }
label.dest { display: inline-flex; gap: 5px; align-items: center; font-size: 12px; color: #c9d1d9; cursor: pointer; }
.note { font-size: 11px; color: #8b949e; }
.err { color: #ff8a84; font-size: 12px; }
.result { border: 1px solid #238636; background: #0f1f14; border-radius: 10px; padding: 10px 12px; display: flex; flex-direction: column; gap: 7px; }
.result .t { font-weight: 700; color: #7ee787; }
pre.copy { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; background: #0d1117; border: 1px solid #30363d; border-radius: 7px;
  padding: 7px 9px; max-height: 160px; overflow-y: auto; }
.pickbar { position: fixed; top: 12px; left: 50%; transform: translateX(-50%); background: #161b22; border: 1px solid #30363d; border-radius: 999px;
  padding: 7px 14px; font-size: 12.5px; box-shadow: 0 6px 20px rgba(0,0,0,.3); pointer-events: auto; display: flex; gap: 10px; align-items: center; }
.mask { position: fixed; inset: 0; pointer-events: none; }
.mask .box { position: fixed; background: #000; }
.mask .outline { position: fixed; border: 3px solid #f85149; border-radius: 3px; }
.hidden { display: none !important; }
`;

  // ---- shadow host ----
  const host = document.createElement("devpeek-panel");
  const shadow = host.attachShadow({ mode: "closed" });
  try {
    const sheet = new CSSStyleSheet();
    sheet.replaceSync(css);
    shadow.adoptedStyleSheets = [sheet];
  } catch (e) {
    shadow.append(h("style", {}, css)); // older browsers; may be blocked by a strict CSP
  }
  const hostStyle = () => {
    for (const [k, v] of [["all", "initial"], ["position", "fixed"], ["top", "0"], ["left", "0"], ["width", "0"], ["height", "0"],
      ["z-index", "2147483647"], ["display", "block"], ["visibility", "visible"], ["opacity", "1"], ["pointer-events", "none"]]) {
      host.style.setProperty(k, v, "important");
    }
  };
  // Keep the page's own listeners (shortcuts, analytics, Devpeek's action
  // recorder) from seeing panel input. Capture listeners on window still see
  // the event retargeted to the host; Devpeek's recorder ignores the host.
  for (const t of ["click", "dblclick", "mousedown", "mouseup", "pointerdown", "pointerup", "keydown", "keyup", "keypress",
    "input", "change", "focusin", "focusout", "wheel", "contextmenu", "submit", "paste", "copy", "cut"]) {
    host.addEventListener(t, (e) => e.stopPropagation());
  }

  const root = h("div", { class: "root" });
  shadow.append(root);

  // ---- state ----
  const state = {
    open: false, hiddenLauncher: false, picking: false, busy: false,
    failures: 0, failedRequests: 0, pageErrors: 0, lastFailure: "", preview: null, exclude: new Set(), shot: false,
    dest: "terminal", note: "", result: null, error: "",
  };

  // ---- launcher ----
  const badge = h("span", { class: "badge hidden" });
  const launcher = h("div", { class: "launcher", title: "", onclick: () => openPanel() }, h("div", { class: "logo" }), badge);
  const tip = h("div", { class: "tip" }, "Devpeek: ask your agent about this page");
  const renderLauncher = () => {
    launcher.classList.toggle("hidden", state.open || state.hiddenLauncher || state.picking);
    tip.classList.toggle("hidden", state.open || state.hiddenLauncher || state.picking);
    badge.classList.toggle("hidden", !state.failures);
    badge.textContent = state.failures > 99 ? "99+" : String(state.failures);
    clear(tip);
    if (state.failures) {
      const parts = [];
      if (state.failedRequests) parts.push(state.failedRequests + (state.failedRequests === 1 ? " failed request" : " failed requests"));
      if (state.pageErrors) parts.push(state.pageErrors + (state.pageErrors === 1 ? " page error" : " page errors"));
      tip.append(h("b", { class: "bad" }, parts.join(", ")), " · latest: " + state.lastFailure + " · click to ask your agent");
    } else {
      tip.append("Devpeek: ask your agent about this page");
    }
  };

  // ---- pick bar ----
  const pickbar = h("div", { class: "pickbar hidden" },
    "⌖ Click the element you mean",
    h("button", { class: "btn", onclick: () => cancelPick() }, "Cancel (Esc)"));

  // ---- mask layer (only visible while Devpeek takes a screenshot) ----
  const mask = h("div", { class: "mask hidden" });

  // ---- panel ----
  const panel = h("div", { class: "panel hidden" });
  root.append(launcher, tip, pickbar, panel, mask);

  const chip = (key, icon, l1, l2, cls) => {
    const off = key && state.exclude.has(key);
    return h("div", { class: "chip" + (off ? " off" : "") },
      h("span", { class: "ic " + (cls || "") }, icon),
      h("div", { class: "main" }, h("div", { class: "l1" }, l1), l2 ? h("div", { class: "l2" }, l2) : null),
      key ? h("button", {
        class: "rm", title: off ? "Include" : "Leave out",
        onclick: () => { off ? state.exclude.delete(key) : state.exclude.add(key); render(); },
      }, off ? "＋" : "✕") : null);
  };

  const render = () => {
    renderLauncher();
    panel.classList.toggle("hidden", !state.open || state.picking);
    pickbar.classList.toggle("hidden", !state.picking);
    if (!state.open) return;
    clear(panel);
    const p = state.preview || {};
    panel.append(h("div", { class: "head" },
      h("span", { class: "logo" }), h("span", { class: "title" }, "Devpeek"),
      h("span", { class: "note" }, "Agent Mode"),
      h("button", { class: "x", title: "Close", onclick: () => closePanel() }, "✕")));
    panel.append(h("div", { class: "sub", title: p.url || "" }, p.url || location.href));

    const body = h("div", { class: "body" });
    panel.append(body);

    if (state.result) {
      renderResult(body);
      return;
    }

    body.append(h("div", { class: "row" },
      h("button", { class: "btn", onclick: () => startPick() }, p.element ? "⌖ Point again" : "⌖ Point at an element"),
      p.element ? h("button", { class: "btn", onclick: () => clearElement() }, "Clear element") : null));
    if (state.error) body.append(h("div", { class: "err" }, state.error));
    body.append(h("div", { class: "sect" }, "Attached · sent with your message"));
    if (p.screenshots !== "never") {
      const on = state.shot;
      body.append(h("div", { class: "chip" + (on ? "" : " off") },
        h("span", { class: "ic" }, "▣"),
        h("div", { class: "main" },
          h("div", { class: "l1" }, on ? "Screenshot" : "Screenshot (not included)"),
          h("div", { class: "l2" }, on
            ? "This tab, with the picked element outlined. The panel and password fields are hidden."
            : "Screenshots go to your agent's AI provider and can show personal data.")),
        h("button", { class: "rm", title: on ? "Leave out" : "Include", onclick: () => { state.shot = !state.shot; state.touchedShot = true; render(); } }, on ? "✕" : "＋")));
    }
    if (p.element) {
      body.append(chip("element", "⌖", p.element.label, p.element.detail, "link"));
    } else {
      body.append(h("div", { class: "chip" },
        h("span", { class: "ic" }, "⌖"),
        h("div", { class: "main" }, h("div", { class: "l1" }, "No element picked"),
          h("div", { class: "l2" }, "Point at what looks wrong to attach it with the component and source line that drew it."))));
    }
    const failed = p.failed || [];
    if (failed.length) {
      const more = (p.failed_total || failed.length) - failed.length;
      body.append(chip("requests", "⇅",
        failed.map((f) => f.line).join("\n") + (more > 0 ? "\n+ " + more + " more" : ""),
        "Failed in the last 2 minutes · plus requests that fed the picked element", "bad"));
    } else {
      body.append(chip("requests", "⇅", "Recent requests", "No failures in the last 2 minutes · requests that fed the picked element are added", "ok"));
    }
    if (p.console && p.console.count) {
      body.append(chip("console", "⚠", p.console.count + " console " + (p.console.count === 1 ? "error" : "errors"), p.console.newest, "warn"));
    }
    if (p.actions) {
      body.append(chip("actions", "☰", "Your last " + p.actions + " " + (p.actions === 1 ? "action" : "actions"), p.actions_detail || ""));
    }

    const ta = h("textarea", { placeholder: "What's wrong, or what do you want to know?", maxlength: "4000" });
    ta.value = state.note;
    ta.addEventListener("input", () => { state.note = ta.value; });
    ta.addEventListener("keydown", (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey) && e.isTrusted) send(); });
    const dest = (value, text) => {
      const r = h("input", { type: "radio", name: "dp-dest", value });
      r.checked = state.dest === value;
      r.addEventListener("change", (e) => { if (e.isTrusted) state.dest = value; });
      return h("label", { class: "dest" }, r, text);
    };
    const sendBtn = h("button", { class: "btn primary", onclick: () => send() }, state.busy ? "Sending…" : "Send");
    if (state.busy) sendBtn.disabled = true;
    panel.append(h("div", { class: "foot" },
      ta,
      h("div", { class: "row" }, h("span", { class: "note" }, "Send to"), dest("terminal", "My terminal agent"), dest("report", "Bug report"),
        h("span", { style: { flex: "1" } }), sendBtn),
      h("div", { class: "note" }, state.dest === "terminal"
        ? "Your agent reads this and sends it to its AI provider. Passwords and tokens are hidden."
        : "Saved as a redacted bug-report file on this computer. Nothing is uploaded.")));
    if (!state.busy) setTimeout(() => ta.focus(), 0);
  };

  const renderResult = (body) => {
    const r = state.result;
    const box = h("div", { class: "result" });
    if (r.dest === "report") {
      box.append(h("div", { class: "t" }, "✓ Bug report saved"),
        h("div", { class: "mono" }, r.path || ""),
        h("div", {}, r.copied ? "The Markdown summary is copied. Paste it into a GitHub issue and attach the file." : "Copy the Markdown summary below into a GitHub issue and attach the file."),
        h("pre", { class: "copy mono" }, r.markdown || ""));
    } else {
      box.append(h("div", { class: "t" }, "✓ Moment " + r.id + " is ready for your agent"),
        h("div", {}, "In Claude Code with the Devpeek hook, just send your next message (for example: “look at my Devpeek moment”). The hook hands it over."),
        h("div", {}, r.copied ? "For other agents, this prompt is copied. Paste it:" : "For other agents, paste this prompt:"),
        h("pre", { class: "copy mono" }, r.prompt || ""));
    }
    box.append(h("div", { class: "row" },
      h("button", { class: "btn", onclick: () => copy(r.dest === "report" ? r.markdown : r.prompt).then((ok) => { r.copied = ok; render(); }) }, "Copy"),
      h("button", { class: "btn primary", onclick: () => { state.result = null; state.note = ""; state.exclude.clear(); refresh(); } }, "New moment")));
    body.append(box);
  };

  // ---- actions ----
  const copy = async (text) => {
    if (!text) return false;
    try { await navigator.clipboard.writeText(text); return true; } catch (e) {}
    try {
      const ta = h("textarea", { style: { position: "fixed", left: "-9999px", top: "0" } });
      ta.value = text;
      shadow.append(ta);
      ta.select();
      const ok = document.execCommand("copy");
      ta.remove();
      return ok;
    } catch (e) { return false; }
  };

  const refresh = async () => {
    try {
      state.preview = await call("open");
      if (state.preview && !state.touchedShot) state.shot = !!state.preview.screenshot_on;
      state.error = "";
    } catch (e) {
      state.error = e.message;
    }
    state.failures = state.failedRequests = state.pageErrors = 0;
    render();
  };

  const openPanel = () => {
    state.open = true;
    render();
    refresh();
  };
  const closePanel = () => { state.open = false; state.result = null; render(); };

  const startPick = async () => {
    state.picking = true;
    state.error = "";
    render();
    try { await call("pick"); } catch (e) { state.picking = false; state.error = e.message; render(); }
  };
  const cancelPick = () => {
    if (!state.picking) return;
    state.picking = false;
    render();
    call("cancelPick").catch(() => {});
  };
  const clearElement = async () => {
    try { await call("clearElement"); } catch (e) {}
    refresh();
  };

  const send = async () => {
    if (state.busy) return;
    state.busy = true;
    state.error = "";
    render();
    try {
      const r = await call("send", {
        note: state.note, dest: state.dest, screenshot: state.shot && (state.preview || {}).screenshots !== "never",
        exclude: Array.from(state.exclude),
      });
      r.copied = await copy(r.dest === "report" ? r.markdown : r.prompt);
      state.result = r;
    } catch (e) {
      state.error = e.message;
    }
    state.busy = false;
    render();
  };

  // ---- events from Devpeek ----
  const onEvent = (msg) => {
    switch (msg.type) {
      case "failures":
        state.failures = msg.count || 0;
        state.failedRequests = msg.requests || 0;
        state.pageErrors = msg.errors || 0;
        state.lastFailure = msg.last || "";
        renderLauncher();
        break;
      case "picked":
        state.picking = false;
        state.open = true;
        render();
        refresh();
        break;
      case "pickCanceled":
        state.picking = false;
        render();
        break;
    }
  };

  // Screenshots: hide the panel, cover sensitive fields, outline the element.
  globalThis.__devpeekPanelCapture = (on, outline) => {
    clear(mask);
    if (on) {
      root.classList.add("capturing");
      for (const el of [launcher, tip, pickbar, panel]) el.style.setProperty("visibility", "hidden", "important");
      const sensitive = 'input[type="password" i], input[autocomplete^="cc-" i], input[autocomplete="one-time-code" i], [data-devpeek-mask]';
      let n = 0;
      for (const el of document.querySelectorAll(sensitive)) {
        const r = el.getBoundingClientRect();
        if (r.width < 1 || r.height < 1 || r.bottom < 0 || r.top > innerHeight || ++n > 200) continue;
        mask.append(h("div", { class: "box", style: { left: r.left + "px", top: r.top + "px", width: r.width + "px", height: r.height + "px" } }));
      }
      if (outline && outline.w > 0 && outline.h > 0) {
        mask.append(h("div", { class: "outline", style: { left: (outline.x - 4) + "px", top: (outline.y - 4) + "px", width: (outline.w + 8) + "px", height: (outline.h + 8) + "px" } }));
      }
      mask.classList.remove("hidden");
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))));
    }
    mask.classList.add("hidden");
    for (const el of [launcher, tip, pickbar, panel]) el.style.removeProperty("visibility");
    return true;
  };

  addEventListener("keydown", (e) => {
    if (!e.isTrusted) return;
    if (e.key === "Escape" && state.picking) { cancelPick(); return; }
    if (e.code === "Period" && e.ctrlKey && e.shiftKey) {
      state.hiddenLauncher = !state.hiddenLauncher;
      renderLauncher();
    }
  }, true);

  // Attach once the page has started rendering, and put the host back if the
  // page removes it (single-page apps sometimes replace <html> children).
  const attach = () => {
    if (!host.isConnected && document.documentElement) document.documentElement.append(host);
    hostStyle();
  };
  const start = () => {
    setTimeout(attach, 300);
    setInterval(attach, 2000);
    render();
  };
  if (document.readyState === "loading") addEventListener("DOMContentLoaded", start, { once: true }); else start();
})();
