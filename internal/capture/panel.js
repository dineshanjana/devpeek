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
  const slowOps = new Set(["send", "agent.send"]);
  const call = (op, args) => new Promise((resolve, reject) => {
    const id = ++seq;
    const timer = setTimeout(() => {
      if (pending.delete(id)) reject(new Error("Devpeek didn't answer. Is it still running?"));
    }, slowOps.has(op) ? 90000 : 20000);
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
.logo { width: 20px; height: 20px; border-radius: 50%; border: 3px solid #58a6ff; position: relative; flex: none; }
.logo::after { content: ""; position: absolute; inset: 3px; border-radius: 50%; background: #58a6ff; }
.badge { position: absolute; top: -7px; right: -7px; min-width: 19px; height: 19px; padding: 0 5px; border-radius: 10px; background: #f85149;
  color: #fff; font: 700 11px/19px system-ui, sans-serif; text-align: center; border: 2px solid #0d1117; }
.tip { position: fixed; left: 48px; top: calc(42% + 9px); background: #161b22; border: 1px solid #30363d; border-radius: 8px; padding: 5px 10px;
  font-size: 12px; white-space: nowrap; display: none; pointer-events: none; }
.launcher:hover + .tip { display: block; }
.panel { position: fixed; top: 0; right: 0; bottom: 0; width: 400px; max-width: 100vw; background: #0d1117; border-left: 1px solid #30363d;
  display: flex; flex-direction: column; box-shadow: -10px 0 30px rgba(0,0,0,.3); pointer-events: auto; }
.head { display: flex; align-items: center; gap: 9px; padding: 11px 14px; background: #161b22; border-bottom: 1px solid #30363d; }
.head .title { font-weight: 700; font-size: 14px; }
.head .x { cursor: pointer; color: #8b949e; font-size: 16px; padding: 0 4px; background: none; border: none; }
.head .x:hover { color: #e6edf3; }
.head .grow { flex: 1; }
.sub { font-size: 11.5px; color: #8b949e; padding: 6px 14px; border-bottom: 1px solid #30363d; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.body { flex: 1; overflow-y: auto; padding: 12px 14px; display: flex; flex-direction: column; gap: 9px; }
.sect { font: 700 10.5px system-ui, sans-serif; color: #8b949e; text-transform: uppercase; letter-spacing: .06em; margin-top: 2px; }
.chip { display: flex; gap: 9px; align-items: flex-start; background: #161b22; border: 1px solid #30363d; border-radius: 9px; padding: 7px 9px; }
.chip.off { opacity: .45; }
.chip .ic { width: 18px; text-align: center; flex: none; }
.chip .main { flex: 1; min-width: 0; }
.chip .l1 { font-weight: 600; overflow-wrap: anywhere; white-space: pre-wrap; }
.chip .l2 { color: #8b949e; font-size: 11.5px; overflow-wrap: anywhere; }
.chip .rm { flex: none; cursor: pointer; color: #8b949e; background: none; border: none; font-size: 13px; padding: 0 2px; }
.chip .rm:hover { color: #e6edf3; }
.mono { font-family: ui-monospace, "Cascadia Code", Consolas, monospace; font-size: 11.5px; }
.ok { color: #3fb950; } .bad { color: #f85149; } .warn { color: #d29922; } .link { color: #58a6ff; }
.btn { background: #21262d; color: #e6edf3; border: 1px solid #30363d; border-radius: 8px; padding: 6px 11px; font: 600 12.5px system-ui, sans-serif; cursor: pointer; }
.btn:hover { border-color: #8b949e; }
.btn.small { padding: 3px 8px; font-size: 11.5px; }
.btn.primary { background: #58a6ff; color: #0d1117; border-color: #58a6ff; }
.btn.danger { background: #3d1418; border-color: #f85149; color: #ffb3ad; }
.btn:disabled { opacity: .5; cursor: default; }
.linkbtn { background: none; border: none; color: #58a6ff; cursor: pointer; font: 11.5px system-ui, sans-serif; padding: 0; }
.row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.foot { border-top: 1px solid #30363d; padding: 10px 14px; background: #161b22; display: flex; flex-direction: column; gap: 8px; }
textarea { width: 100%; min-height: 64px; max-height: 180px; resize: vertical; background: #0d1117; color: #e6edf3; border: 1px solid #30363d;
  border-radius: 9px; padding: 8px 10px; font: 13px/1.45 system-ui, sans-serif; outline: none; }
textarea.short { min-height: 44px; }
textarea:focus, input.path:focus { border-color: #58a6ff; box-shadow: 0 0 0 3px rgba(88,166,255,.15); }
input.path { flex: 1; min-width: 0; background: #0d1117; color: #e6edf3; border: 1px solid #30363d; border-radius: 7px; padding: 5px 8px; outline: none;
  font: 12px ui-monospace, Consolas, monospace; }
select { background: #0d1117; color: #e6edf3; border: 1px solid #30363d; border-radius: 7px; padding: 3px 6px; font: 12px system-ui, sans-serif; }
label.dest { display: inline-flex; gap: 5px; align-items: center; font-size: 12px; color: #c9d1d9; cursor: pointer; }
label.dest.disabled { opacity: .45; cursor: default; }
.note { font-size: 11px; color: #8b949e; }
.err { color: #ff8a84; font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; }
.result { border: 1px solid #238636; background: #0f1f14; border-radius: 10px; padding: 10px 12px; display: flex; flex-direction: column; gap: 7px; }
.result .t { font-weight: 700; color: #7ee787; }
pre.copy { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; background: #0d1117; border: 1px solid #30363d; border-radius: 7px;
  padding: 7px 9px; max-height: 160px; overflow-y: auto; }
.proj { display: flex; gap: 6px; align-items: center; font-size: 11.5px; color: #8b949e; min-width: 0; }
.proj .p { color: #c9d1d9; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
/* chat */
.msgs { gap: 10px; }
.msg.user { align-self: flex-end; background: #1f3a5f; border-radius: 11px 11px 3px 11px; padding: 7px 10px; max-width: 92%;
  white-space: pre-wrap; overflow-wrap: anywhere; }
.att { display: inline-block; font-size: 10.5px; background: #0d1117; border: 1px solid #30363d; border-radius: 999px; padding: 0 7px;
  margin: 5px 4px 0 0; color: #c9d1d9; white-space: nowrap; }
.msg.agent { white-space: pre-wrap; overflow-wrap: anywhere; }
.msg.agent pre { background: #161b22; border: 1px solid #30363d; border-radius: 7px; padding: 7px 9px; overflow-x: auto; white-space: pre;
  margin: 4px 0; font: 11.5px/1.4 ui-monospace, Consolas, monospace; }
code.inl { background: #21262d; padding: 0 4px; border-radius: 4px; font: 11.5px ui-monospace, Consolas, monospace; }
.tool { font-size: 12px; color: #8b949e; display: flex; gap: 6px; align-items: baseline; min-width: 0; }
.tool .s { flex: none; width: 12px; text-align: center; }
.tool .n { color: #c9d1d9; flex: none; }
.tool .d { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
.card { border: 1px solid #d29922; background: #1f1a0e; border-radius: 10px; padding: 9px 11px; display: flex; flex-direction: column; gap: 7px; }
.card.done { border-color: #30363d; background: #161b22; }
.card .t { font-weight: 650; overflow-wrap: anywhere; }
pre.diff { margin: 0; max-height: 240px; overflow: auto; white-space: pre; background: #0d1117; border: 1px solid #30363d; border-radius: 7px;
  padding: 6px 8px; font: 11.5px/1.4 ui-monospace, Consolas, monospace; }
pre.diff.wrap { white-space: pre-wrap; overflow-wrap: anywhere; }
.diff .add { color: #7ee787; } .diff .del { color: #ff8a84; } .diff .gap { color: #8b949e; }
.working { display: flex; gap: 8px; align-items: center; font-size: 12px; color: #d29922; }
.dot { width: 8px; height: 8px; border-radius: 50%; background: #d29922; animation: dp-pulse 1.1s ease-in-out infinite; }
@keyframes dp-pulse { 50% { opacity: .25; } }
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
    dest: "", note: "", result: null, error: "",
    agent: null,        // chat state from Devpeek: agents, agent, project, chat
    agentError: "",     // why chatting isn't available
    view: "compose",    // compose | chat
    chatText: "", chatShot: false, editingProject: false,
  };
  const chat = () => state.agent && state.agent.chat;
  const curDest = () => {
    if (state.dest === "panel" && !canChat()) return "terminal";
    return state.dest || (canChat() ? "panel" : "terminal");
  };
  const canChat = () => !!(state.agent && state.agent.agents && state.agent.agents.length);
  const agentName = (id) => {
    const a = state.agent && (state.agent.agents || []).find((x) => x.id === id);
    return a ? a.name : (id === "codex" ? "Codex" : "Claude Code");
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

  // ui holds the live chat elements, so streamed text updates one message
  // instead of redrawing the panel (and the text box you're typing in).
  const ui = { msgs: null, nodes: new Map(), action: null, chatId: "" };

  const render = () => {
    renderLauncher();
    panel.classList.toggle("hidden", !state.open || state.picking);
    pickbar.classList.toggle("hidden", !state.picking);
    ui.msgs = null;
    if (!state.open) return;
    clear(panel);
    const p = state.preview || {};
    const inChat = state.view === "chat" && chat();
    panel.append(h("div", { class: "head" },
      h("span", { class: "logo" }), h("span", { class: "title" }, "Devpeek"),
      h("span", { class: "note" }, inChat ? agentName(chat().agent) : "Agent Mode"),
      h("span", { class: "grow" }),
      inChat ? h("button", { class: "btn small", title: "Start a new chat", onclick: () => newChat() }, "New chat") : null,
      !inChat && chat() ? h("button", { class: "btn small", onclick: () => { state.view = "chat"; render(); } }, "Back to chat") : null,
      h("button", { class: "x", title: "Close", onclick: () => closePanel() }, "✕")));
    if (inChat) { renderChat(); return; }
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

    // Until the user picks one, chat here when an agent is installed.
    const dst = curDest();
    const ta = h("textarea", { placeholder: "What's wrong, or what do you want to know?", maxlength: "4000" });
    ta.value = state.note;
    ta.addEventListener("input", () => { state.note = ta.value; });
    ta.addEventListener("keydown", (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey) && e.isTrusted) send(); });
    const dest = (value, text, disabled) => {
      const r = h("input", { type: "radio", name: "dp-dest", value, disabled: !!disabled });
      r.checked = dst === value;
      r.addEventListener("change", (e) => { if (e.isTrusted) { state.dest = value; render(); } });
      return h("label", { class: "dest" + (disabled ? " disabled" : ""), title: disabled || "" }, r, text);
    };
    const sendBtn = h("button", { class: "btn primary", onclick: () => send() }, state.busy ? "Sending…" : "Send");
    if (state.busy) sendBtn.disabled = true;
    const chatOff = state.agentError || (state.agent && !canChat() ? "Install Claude Code or Codex to chat here" : "");
    const foot = h("div", { class: "foot" }, ta,
      h("div", { class: "row" }, h("span", { class: "note" }, "Send to"),
        state.agent || state.agentError ? dest("panel", "Chat here", chatOff) : null,
        dest("terminal", "My terminal agent"), dest("report", "Bug report"),
        h("span", { style: { flex: "1" } }), sendBtn));
    if (dst === "panel") {
      foot.append(...[renderAgentPicker(), renderProject()].filter(Boolean));
      foot.append(h("div", { class: "note" }, "Runs " + agentName(state.agent.agent) + " on this computer, in this folder. It asks here before it edits files or runs commands. What you attach goes to its AI provider."));
    } else {
      foot.append(h("div", { class: "note" }, dst === "terminal"
        ? "Your agent reads this and sends it to its AI provider. Passwords and tokens are hidden."
        : "Saved as a redacted bug-report file on this computer. Nothing is uploaded."));
    }
    if (chatOff && state.agentError) foot.append(h("div", { class: "note" }, state.agentError));
    panel.append(foot);
    if (!state.busy && !state.editingProject) setTimeout(() => ta.focus(), 0);
  };

  const renderAgentPicker = () => {
    const agents = (state.agent && state.agent.agents) || [];
    if (agents.length < 2) return null;
    const sel = h("select", {});
    for (const a of agents) {
      const o = h("option", { value: a.id }, a.name + (a.version ? " " + a.version : ""));
      o.selected = a.id === state.agent.agent;
      sel.append(o);
    }
    sel.addEventListener("change", async (e) => {
      if (!e.isTrusted) return;
      try { state.agent = await call("agent.setAgent", { id: sel.value }); } catch (err) { state.error = err.message; }
      render();
    });
    return h("div", { class: "row" }, h("span", { class: "note" }, "Agent"), sel);
  };

  const renderProject = () => {
    const a = state.agent || {};
    if (state.editingProject || !a.project) {
      const inp = h("input", { class: "path", placeholder: "Full path of the project folder", value: a.project || "" });
      const save = async () => {
        try {
          state.agent = await call("agent.setProject", { path: inp.value });
          state.editingProject = false;
          state.error = "";
        } catch (err) { state.error = err.message; }
        render();
      };
      inp.addEventListener("keydown", (e) => { if (e.key === "Enter" && e.isTrusted) save(); });
      setTimeout(() => inp.focus(), 0);
      return h("div", { class: "row" }, inp,
        h("button", { class: "btn small", onclick: save }, "Save"),
        a.project ? h("button", { class: "btn small", onclick: () => { state.editingProject = false; render(); } }, "Cancel") : null);
    }
    return h("div", { class: "proj" }, "Folder", h("span", { class: "p mono", title: a.project }, a.project),
      a.project_source ? h("span", {}, "· " + a.project_source) : null,
      h("button", { class: "linkbtn", onclick: () => { state.editingProject = true; render(); } }, "change"));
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

  // ---- chat view ----
  const renderChat = () => {
    const c = chat();
    const p = state.preview || {};
    panel.append(h("div", { class: "sub", title: c.project }, "Folder: " + c.project + (c.mode === "read-only" ? " · read only" : "")));
    const msgs = h("div", { class: "body msgs" });
    panel.append(msgs);
    ui.msgs = msgs;
    ui.nodes = new Map();
    ui.chatId = c.id;
    for (const ev of c.events) upsertNode(ev, false);
    msgs.scrollTop = msgs.scrollHeight;

    const ta = h("textarea", { class: "short", placeholder: c.running ? "The agent is working…" : "Reply, or point at something…", maxlength: "4000" });
    ta.value = state.chatText;
    ta.addEventListener("input", () => { state.chatText = ta.value; });
    ta.addEventListener("keydown", (e) => {
      if (e.key === "Enter" && !e.shiftKey && !e.isComposing && e.isTrusted) { e.preventDefault(); sendChat(); }
    });
    const tools = h("div", { class: "row" },
      h("button", { class: "btn small", onclick: () => startPick() }, "⌖ Point"),
      p.screenshots !== "never" ? h("button", {
        class: "btn small", title: "Attach a screenshot of this tab to your next message",
        onclick: () => { state.chatShot = !state.chatShot; render(); },
      }, state.chatShot ? "▣ Screenshot ✓" : "▣ Screenshot") : null);
    const foot = h("div", { class: "foot" });
    if (p.element) {
      foot.append(h("div", { class: "chip" }, h("span", { class: "ic link" }, "⌖"),
        h("div", { class: "main" }, h("div", { class: "l1" }, p.element.label), h("div", { class: "l2" }, "Sent with your next message")),
        h("button", { class: "rm", title: "Leave out", onclick: () => clearElement() }, "✕")));
    }
    if (state.error) foot.append(h("div", { class: "err" }, state.error));
    const action = h("div", { class: "row" });
    ui.action = action;
    foot.append(tools, ta, action);
    panel.append(foot);
    updateAction();
    if (!state.busy) setTimeout(() => ta.focus(), 0);
  };

  const updateAction = () => {
    const c = chat();
    if (!ui.action || !c) return;
    clear(ui.action);
    if (c.running) {
      ui.action.append(h("div", { class: "working" }, h("span", { class: "dot" }), agentName(c.agent) + " is working…"),
        h("span", { style: { flex: "1" } }),
        h("button", { class: "btn danger", onclick: () => stopChat() }, "■ Stop"));
    } else {
      const b = h("button", { class: "btn primary", onclick: () => sendChat() }, state.busy ? "Sending…" : "Send");
      if (state.busy) b.disabled = true;
      ui.action.append(h("span", { class: "note" }, "Enter to send · Shift+Enter for a new line"), h("span", { style: { flex: "1" } }), b);
    }
  };

  const toolLabel = (name) => {
    if (name && name.startsWith("mcp__")) {
      const rest = name.slice(5).split("__");
      return rest[0] + ": " + (rest[1] || "");
    }
    return name || "";
  };

  // Markdown, lightly: code blocks, inline code and bold. Text only.
  const md = (text) => {
    const out = [];
    const parts = String(text).split(/```[^\n]*\n?/);
    parts.forEach((part, i) => {
      if (i % 2 === 1) { out.push(h("pre", {}, part.replace(/\n$/, ""))); return; }
      const inline = part.split(/(`[^`\n]+`|\*\*[^*\n]+\*\*)/);
      for (const t of inline) {
        if (!t) continue;
        if (t.length > 2 && t.startsWith("`") && t.endsWith("`")) out.push(h("code", { class: "inl" }, t.slice(1, -1)));
        else if (t.length > 4 && t.startsWith("**") && t.endsWith("**")) out.push(h("b", {}, t.slice(2, -2)));
        else out.push(t.replace(/^#{1,4} /gm, ""));
      }
    });
    return out;
  };

  const diffView = (text, kind) => {
    const pre = h("pre", { class: "diff" + (kind === "edit" ? "" : " wrap") });
    for (const line of String(text).replace(/\n$/, "").split("\n")) {
      const cls = kind !== "edit" ? "" : line.startsWith("+ ") ? "add" : line.startsWith("- ") ? "del" : line === "…" || line.startsWith("… ") ? "gap" : "";
      pre.append(h("span", { class: cls }, line + "\n"));
    }
    return pre;
  };

  const renderEvent = (ev) => {
    switch (ev.type) {
      case "user":
        return h("div", { class: "msg user" }, ev.text || "",
          (ev.attach || []).length ? h("div", {}, ev.attach.map((a) => h("span", { class: "att" }, a))) : null);
      case "text":
        return h("div", { class: "msg agent" }, md(ev.text || ""));
      case "tool": {
        const s = ev.status === "ok" ? h("span", { class: "s ok" }, "✓") : ev.status === "failed" ? h("span", { class: "s bad" }, "✗") : h("span", { class: "s warn" }, "◌");
        return h("div", { class: "tool", title: (ev.tool || "") + " " + (ev.summary || "") }, s,
          h("span", { class: "n" }, toolLabel(ev.tool)), ev.summary ? h("span", { class: "d mono" }, ev.summary) : null);
      }
      case "approval": return renderApproval(ev);
      case "done":
        if (ev.failed) return h("div", { class: "err" }, "✗ " + (ev.text || "The turn ended with an error"));
        return h("div", { class: "note" }, (ev.text === "Stopped" ? "■ Stopped" : "✓ Done") + (ev.cost_usd ? " · $" + ev.cost_usd.toFixed(2) : ""));
      case "error": return h("div", { class: "err" }, ev.text || "");
      case "note": return h("div", { class: "note" }, ev.text || "");
    }
    return h("div", { class: "note" }, ev.text || "");
  };

  const renderApproval = (ev) => {
    const pendingQ = ev.status === "pending";
    const title = {
      edit: "Edit " + (ev.summary || "a file") + "?",
      command: "Run a command: " + (ev.summary || "") + "?",
      codex_mode: ev.summary,
      tool: "Use " + toolLabel(ev.tool) + (ev.summary ? ": " + ev.summary : "") + "?",
    }[ev.kind] || ev.summary;
    const card = h("div", { class: "card" + (pendingQ ? "" : " done") }, h("div", { class: "t" }, title));
    if (ev.detail) card.append(ev.kind === "codex_mode" ? h("div", { class: "note" }, ev.detail) : diffView(ev.detail, ev.kind));
    if (pendingQ) {
      const answer = async (d, btns) => {
        for (const b of btns) b.disabled = true;
        try { await call("agent.answer", { id: ev.id, decision: d }); } catch (e) { state.error = e.message; render(); }
      };
      const btns = [];
      const mk = (label, d, cls) => { const b = h("button", { class: "btn small" + (cls ? " " + cls : ""), onclick: () => answer(d, btns) }, label); btns.push(b); return b; };
      if (ev.kind === "codex_mode") {
        card.append(h("div", { class: "row" }, mk("Allow edits", "allow", "primary"), mk("Read only", "deny")));
      } else {
        card.append(h("div", { class: "row" }, mk("Allow", "allow", "primary"),
          mk(ev.kind === "edit" ? "Allow edits for this chat" : "Allow for this chat", "allow_chat"), mk("Deny", "deny", "danger")));
      }
    } else {
      const done = { allowed: ["✓ Allowed", "ok"], allowed_chat: ["✓ Allowed for this chat", "ok"], denied: ["✗ Denied", "bad"] }[ev.status] || [ev.status, ""];
      if (ev.kind === "codex_mode") done[0] = ev.status === "denied" ? "Read only" : "✓ Edits allowed";
      card.append(h("div", { class: "note " + done[1] }, done[0]));
    }
    return card;
  };

  const upsertNode = (ev, scroll) => {
    if (!ui.msgs) return;
    const near = ui.msgs.scrollHeight - ui.msgs.scrollTop - ui.msgs.clientHeight < 80;
    const node = renderEvent(ev);
    const old = ui.nodes.get(ev.seq);
    if (old) old.replaceWith(node); else ui.msgs.append(node);
    ui.nodes.set(ev.seq, node);
    if (scroll !== false && near) ui.msgs.scrollTop = ui.msgs.scrollHeight;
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

  const loadAgent = async () => {
    try {
      state.agent = await call("agent.state");
      state.agentError = "";
    } catch (e) {
      state.agent = null;
      state.agentError = e.message;
    }
  };

  const refresh = async () => {
    const [prev] = await Promise.all([
      call("open").then((p) => { state.error = ""; return p; }, (e) => { state.error = e.message; return null; }),
      loadAgent(),
    ]);
    if (prev) {
      state.preview = prev;
      if (!state.touchedShot) state.shot = !!prev.screenshot_on;
    }
    state.failures = state.failedRequests = state.pageErrors = 0;
    render();
  };

  const openPanel = () => {
    state.open = true;
    render();
    refresh().then(() => { if (chat() && !state.result && state.view !== "chat") { state.view = "chat"; render(); } });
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
      const shot = state.shot && (state.preview || {}).screenshots !== "never";
      const dst = curDest();
      if (dst === "panel") {
        await call("agent.send", { text: state.note, context: true, screenshot: shot, exclude: Array.from(state.exclude) });
        state.note = "";
        state.exclude.clear();
        state.view = "chat";
        await loadAgent();
        const p = await call("open").catch(() => null);
        if (p) state.preview = p;
      } else {
        const r = await call("send", { note: state.note, dest: dst, screenshot: shot, exclude: Array.from(state.exclude) });
        r.copied = await copy(r.dest === "report" ? r.markdown : r.prompt);
        state.result = r;
      }
    } catch (e) {
      state.error = e.message;
    }
    state.busy = false;
    render();
  };

  const sendChat = async () => {
    const c = chat();
    if (state.busy || !c || c.running) return;
    if (!state.chatText.trim() && !(state.preview || {}).element) return;
    state.busy = true;
    state.error = "";
    updateAction();
    try {
      await call("agent.send", { text: state.chatText, context: false, screenshot: state.chatShot });
      state.chatText = "";
      state.chatShot = false;
      const p = await call("open").catch(() => null);
      if (p) state.preview = p;
    } catch (e) {
      state.error = e.message;
    }
    state.busy = false;
    render();
  };

  const stopChat = async () => {
    try { await call("agent.stop"); } catch (e) { state.error = e.message; render(); }
  };

  const newChat = async () => {
    try { state.agent = await call("agent.new"); } catch (e) { state.error = e.message; }
    state.view = "compose";
    state.result = null;
    state.chatText = "";
    refresh();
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
      case "agent": {
        const ev = msg.event || {};
        const c = chat();
        const ask = ev.type === "approval" && ev.status === "pending";
        if (!c || c.id !== msg.chat) {
          // A chat this page hasn't loaded yet (it was reloaded meanwhile).
          loadAgent().then(() => {
            if (ask || (state.open && state.view === "chat")) { state.open = true; state.view = "chat"; }
            render();
          });
          break;
        }
        const i = c.events.findIndex((x) => x.seq === ev.seq);
        if (i >= 0) c.events[i] = ev; else c.events.push(ev);
        c.running = !!msg.running;
        if (ask && (!state.open || state.view !== "chat" || state.picking)) {
          // The agent is waiting for an answer: show the question.
          state.picking = false;
          state.open = true;
          state.view = "chat";
          state.result = null;
          render();
          break;
        }
        if (state.open && state.view === "chat" && ui.msgs && ui.chatId === c.id) {
          upsertNode(ev);
          updateAction();
        }
        break;
      }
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
    // After a reload (for example the dev server's, after the agent's edit),
    // reopen the chat if one is running or waiting in this tab.
    setTimeout(() => {
      call("agent.state", { light: true }).then((s) => {
        const c = s && s.chat;
        if (c && (c.running || c.events.some((e) => e.type === "approval" && e.status === "pending"))) {
          state.open = true;
          state.view = "chat";
          refresh();
        }
      }, () => {});
    }, 400);
  };
  if (document.readyState === "loading") addEventListener("DOMContentLoaded", start, { once: true }); else start();
})();
