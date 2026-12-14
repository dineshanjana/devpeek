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
  const SVG = "http://www.w3.org/2000/svg";
  const icon = (shapes, stroke) => {
    const el = document.createElementNS(SVG, "svg");
    el.setAttribute("viewBox", "0 0 24 24");
    el.setAttribute("aria-hidden", "true");
    if (stroke) {
      for (const [k, v] of [["fill", "none"], ["stroke", "currentColor"], ["stroke-width", stroke], ["stroke-linecap", "round"], ["stroke-linejoin", "round"]]) el.setAttribute(k, v);
    } else {
      el.setAttribute("fill", "currentColor");
    }
    for (const [tag, attrs] of shapes) {
      const c = document.createElementNS(SVG, tag);
      for (const [k, v] of Object.entries(attrs)) c.setAttribute(k, v);
      el.append(c);
    }
    return el;
  };
  const ICONS = {
    spark: () => icon([["path", { d: "M11 2.5l1.9 5.7 5.7 1.9-5.7 1.9L11 17.7 9.1 12 3.4 10.1 9.1 8.2z" }],
      ["path", { d: "M18.5 14.5l.9 2.6 2.6.9-2.6.9-.9 2.6-.9-2.6-2.6-.9 2.6-.9z", opacity: ".75" }]]),
    plus: () => icon([["path", { d: "M12 5v14M5 12h14" }]], "2"),
    x: () => icon([["path", { d: "M6 6l12 12M18 6L6 18" }]], "2"),
    up: () => icon([["path", { d: "M12 19V5M5.5 11.5L12 5l6.5 6.5" }]], "2.3"),
    check: () => icon([["path", { d: "M5 12.5l4.5 4.5L19 7.5" }]], "2.6"),
    cross: () => icon([["path", { d: "M7 7l10 10M17 7L7 17" }]], "2.4"),
    checkc: () => icon([["circle", { cx: "12", cy: "12", r: "9.5" }], ["path", { d: "M7.5 12.5l3 3 6-6.5" }]], "2.2"),
    crossc: () => icon([["circle", { cx: "12", cy: "12", r: "9.5" }], ["path", { d: "M9 9l6 6M15 9l-6 6" }]], "2.2"),
    target: () => icon([["circle", { cx: "12", cy: "12", r: "7" }], ["circle", { cx: "12", cy: "12", r: "2", fill: "currentColor" }],
      ["path", { d: "M12 1.5v3M12 19.5v3M1.5 12h3M19.5 12h3" }]], "2"),
    camera: () => icon([["rect", { x: "3", y: "6", width: "18", height: "14", rx: "3" }], ["path", { d: "M8.5 6l1.5-2.5h4L15.5 6" }],
      ["circle", { cx: "12", cy: "13", r: "3.5" }]], "2"),
    folder: () => icon([["path", { d: "M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V18a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" }]], "2"),
    pen: () => icon([["path", { d: "M4 20l4.5-1 10-10a2.1 2.1 0 0 0-3-3l-10 10z" }], ["path", { d: "M13.5 7.5l3 3" }]], "2"),
    rec: () => icon([["circle", { cx: "12", cy: "12", r: "8.5" }], ["circle", { cx: "12", cy: "12", r: "3.5", fill: "currentColor" }]], "2"),
    sizes: () => icon([["rect", { x: "2.5", y: "5", width: "13", height: "10", rx: "1.5" }], ["rect", { x: "17.5", y: "8", width: "4", height: "11", rx: "1" }], ["path", { d: "M6 19h6" }]], "2"),
    arrow: () => icon([["path", { d: "M5 19L19 5M10 5h9v9" }]], "2"),
    box: () => icon([["rect", { x: "4", y: "5", width: "16", height: "14", rx: "1.5" }]], "2"),
    undo: () => icon([["path", { d: "M9 14L4 9l5-5" }], ["path", { d: "M4 9h10.5a5.5 5.5 0 0 1 0 11H11" }]], "2"),
    bolt: () => icon([["path", { d: "M13 2.5L5 13.5h6l-1 8 8-11h-6z" }]], "1.9"),
    note: () => icon([["path", { d: "M5 4h14v11l-5 5H5z" }], ["path", { d: "M14 20v-5h5" }]], "2"),
  };
  const mark = () => h("span", { class: "mk" }, ICONS.spark());

  // ---- styles ----
  const css = `
:host { all: initial; }
* { box-sizing: border-box; }
.root { --fg: #0f1115; --fg2: #3c4049; --muted: #7a808b; --line: #ebedf0; --soft: #fafafb; --soft-line: #f0f1f3; --code: #f6f7f9;
  --ok: #16a34a; --bad: #dc2626; --warn: #b45309;
  font: 13px/1.5 system-ui, -apple-system, "Segoe UI", Roboto, sans-serif; color: var(--fg); -webkit-font-smoothing: antialiased; }
svg { display: block; }
.mk { width: 26px; height: 26px; border-radius: 8px; background: #0f1115; color: #fff; display: grid; place-items: center; flex: none; }
.mk svg { width: 15px; height: 15px; }
/* launcher: a pill at the bottom of the page */
.dock { position: fixed; left: 50%; bottom: 20px; transform: translateX(-50%); display: flex; gap: 8px; align-items: center; }
.launcher { position: relative; height: 42px; padding: 0 15px 0 7px; display: flex;
  align-items: center; gap: 9px; background: #fff; border: 1px solid var(--line); border-radius: 999px; cursor: pointer; pointer-events: auto;
  box-shadow: 0 1px 2px rgba(0,0,0,.05), 0 12px 32px -10px rgba(15,17,21,.28); font: 500 13px/1 system-ui, sans-serif; color: var(--fg);
  transition: transform .15s ease, box-shadow .15s ease; }
.launcher:hover, .fix:hover { transform: translateY(-1px); box-shadow: 0 1px 2px rgba(0,0,0,.05), 0 16px 36px -10px rgba(15,17,21,.36); }
.fix { height: 42px; padding: 0 15px 0 12px; display: flex; align-items: center; gap: 7px; background: #fff; color: #c42b30; border: 1px solid #f3c9cb;
  border-radius: 999px; cursor: pointer; pointer-events: auto; font: 600 13px/1 system-ui, sans-serif; white-space: nowrap;
  box-shadow: 0 1px 2px rgba(0,0,0,.05), 0 12px 32px -10px rgba(15,17,21,.28); transition: transform .15s ease, box-shadow .15s ease; }
.fix svg { width: 15px; height: 15px; }
.launcher .mk { width: 28px; height: 28px; border-radius: 50%; }
.badge { position: absolute; top: -6px; right: -6px; min-width: 19px; height: 19px; padding: 0 5px; border-radius: 10px; background: #e5484d;
  color: #fff; font: 700 10.5px/15px system-ui, sans-serif; text-align: center; border: 2px solid #fff; }
.tip { position: fixed; left: 50%; bottom: 72px; transform: translateX(-50%); max-width: min(560px, calc(100vw - 32px)); background: #0f1115;
  color: #fff; border-radius: 10px; padding: 7px 11px; font-size: 12px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  display: none; pointer-events: none; box-shadow: 0 10px 30px -10px rgba(0,0,0,.4); }
.tip .bad { color: #ff9b9b; }
.dock:hover + .tip { display: block; }
/* the panel: a floating card */
.panel { position: fixed; top: 14px; right: 14px; bottom: 14px; width: 404px; max-width: calc(100vw - 28px); background: #fff;
  border: 1px solid var(--line); border-radius: 20px; display: flex; flex-direction: column; overflow: hidden; pointer-events: auto;
  box-shadow: 0 1px 2px rgba(0,0,0,.04), 0 24px 60px -16px rgba(15,17,21,.24); }
.head { display: flex; align-items: center; gap: 8px; height: 52px; flex: none; padding: 0 10px 0 14px; border-bottom: 1px solid var(--line); }
.head .title { font-weight: 650; font-size: 14.5px; letter-spacing: -.005em; }
.head .grow { flex: 1; }
.pill { display: inline-flex; align-items: center; gap: 6px; font-size: 12px; color: var(--fg2); border: 1px solid var(--line);
  border-radius: 999px; padding: 4px 10px 4px 9px; white-space: nowrap; }
.pill .on { width: 7px; height: 7px; border-radius: 50%; background: var(--ok); }
.ib { width: 30px; height: 30px; border-radius: 9px; display: grid; place-items: center; color: var(--muted); background: none; border: none;
  cursor: pointer; flex: none; }
.ib:hover { background: #f4f5f7; color: var(--fg); }
.ib svg { width: 15px; height: 15px; }
.sub { font-size: 11.5px; color: var(--muted); padding: 7px 16px; border-bottom: 1px solid var(--soft-line); white-space: nowrap;
  overflow: hidden; text-overflow: ellipsis; flex: none; }
.body { flex: 1; overflow-y: auto; padding: 14px 16px; display: flex; flex-direction: column; gap: 10px; }
.body, pre.diff, pre.copy, textarea { scrollbar-width: thin; scrollbar-color: #d4d6db transparent; }
.sect { font: 600 11px system-ui, sans-serif; color: var(--muted); letter-spacing: .02em; margin-top: 4px; }
.chip { display: flex; gap: 10px; align-items: flex-start; background: var(--soft); border: 1px solid var(--soft-line); border-radius: 12px; padding: 9px 10px; }
.chip.off { opacity: .5; }
.chip .ic { width: 18px; text-align: center; flex: none; color: var(--fg2); }
.chip .ic svg { width: 14px; height: 14px; margin: 3px auto 0; }
.chip .main { flex: 1; min-width: 0; }
.chip .l1 { font-weight: 600; overflow-wrap: anywhere; white-space: pre-wrap; }
.chip .l2 { color: var(--muted); font-size: 11.5px; overflow-wrap: anywhere; white-space: pre-wrap; }
.chip .rm { flex: none; cursor: pointer; color: var(--muted); background: none; border: none; font-size: 13px; padding: 0 3px; border-radius: 6px; }
.chip .rm:hover { color: var(--fg); background: #eef0f2; }
.mono { font-family: ui-monospace, "Cascadia Code", "SF Mono", Consolas, monospace; font-size: 11.5px; }
.ok { color: var(--ok); } .bad { color: var(--bad); } .warn { color: var(--warn); } .link { color: #2563eb; }
.btn { background: #fff; color: var(--fg); border: 1px solid var(--line); border-radius: 10px; padding: 7px 12px; font: 500 12.5px system-ui, sans-serif;
  cursor: pointer; display: inline-flex; align-items: center; gap: 6px; }
.btn:hover { background: #f7f8f9; }
.btn.small { padding: 5px 10px; font-size: 12px; border-radius: 999px; }
.btn.small.on { background: #0f1115; color: #fff; border-color: #0f1115; }
.btn.small.icon { padding: 5px 7px; }
.btn.primary { background: #0f1115; color: #fff; border-color: #0f1115; }
.btn.primary:hover { background: #2a2d33; }
.btn.danger { background: #fff; border-color: #f6d0d0; color: var(--bad); }
.btn.danger:hover { background: #fdf3f3; }
.btn.ghost { border-color: transparent; background: transparent; color: var(--muted); }
.btn.ghost:hover { color: var(--fg); background: #f4f5f7; }
.btn:disabled { opacity: .45; cursor: default; }
.btn svg { width: 12px; height: 12px; }
.linkbtn { background: none; border: none; color: #2563eb; cursor: pointer; font: 11.5px system-ui, sans-serif; padding: 0; }
.row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.foot { border-top: 1px solid var(--line); padding: 10px 14px 12px; display: flex; flex-direction: column; gap: 8px; flex: none; }
.box { border: 1px solid var(--line); border-radius: 16px; background: #fff; padding: 9px 8px 8px 12px; display: flex; flex-direction: column; gap: 6px;
  box-shadow: 0 2px 10px -4px rgba(0,0,0,.08); }
.box:focus-within { border-color: #c9ccd3; }
.box .row { flex-wrap: nowrap; gap: 6px; }
textarea { width: 100%; min-height: 64px; max-height: 180px; resize: none; background: transparent; color: var(--fg); border: none;
  padding: 2px 0; font: 13.5px/1.45 system-ui, sans-serif; outline: none; }
textarea.short { min-height: 40px; }
textarea::placeholder { color: #9aa0aa; }
.send { margin-left: auto; width: 32px; height: 32px; border-radius: 50%; background: #0f1115; color: #fff; border: none; display: grid;
  place-items: center; cursor: pointer; flex: none; }
.send:hover { background: #2a2d33; }
.send:disabled { background: #d5d8de; cursor: default; }
.send svg { width: 15px; height: 15px; }
input.path { flex: 1; min-width: 0; background: #fff; color: var(--fg); border: 1px solid var(--line); border-radius: 8px; padding: 6px 9px; outline: none;
  font: 12px ui-monospace, Consolas, monospace; }
input.path:focus { border-color: #c9ccd3; box-shadow: 0 0 0 3px rgba(15,17,21,.06); }
select { background: #fff; color: var(--fg); border: 1px solid var(--line); border-radius: 8px; padding: 4px 7px; font: 12px system-ui, sans-serif; }
.seg { display: inline-flex; background: #f4f5f7; border-radius: 10px; padding: 3px; gap: 2px; min-width: 0; }
label.dest { display: inline-flex; align-items: center; font-size: 12px; color: var(--fg2); cursor: pointer; padding: 4px 9px; border-radius: 8px; white-space: nowrap; }
label.dest input { position: absolute; opacity: 0; pointer-events: none; width: 0; height: 0; }
label.dest.on { background: #fff; color: var(--fg); box-shadow: 0 1px 3px rgba(0,0,0,.1); font-weight: 500; }
label.dest.disabled { opacity: .4; cursor: default; }
.note { font-size: 11.5px; color: var(--muted); }
.err { color: var(--bad); font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; background: #fdf3f3; border: 1px solid #f6d0d0;
  border-radius: 10px; padding: 7px 10px; }
.result { border: 1px solid var(--line); background: #fff; border-radius: 14px; padding: 12px; display: flex; flex-direction: column; gap: 8px;
  box-shadow: 0 8px 24px -12px rgba(15,17,21,.2); }
.result .t { font-weight: 650; color: var(--ok); }
pre.copy { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; background: var(--code); border: 1px solid var(--soft-line); border-radius: 9px;
  padding: 8px 10px; max-height: 160px; overflow-y: auto; }
.proj { display: flex; gap: 6px; align-items: center; font-size: 11.5px; color: var(--muted); min-width: 0; }
.proj .p { color: var(--fg2); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
.proj svg { width: 12px; height: 12px; flex: none; }
.proj .grow { flex: 1; }
/* chat */
.msgs { gap: 12px; padding-top: 16px; }
.msg.user { align-self: flex-end; background: #f1f2f4; border-radius: 16px 16px 5px 16px; padding: 9px 13px; max-width: 88%;
  white-space: pre-wrap; overflow-wrap: anywhere; }
.att { display: inline-flex; font-size: 10.5px; background: #fff; border: 1px solid var(--line); border-radius: 999px; padding: 1px 8px;
  margin: 6px 4px 0 0; color: var(--fg2); white-space: nowrap; }
.msg.agent { white-space: pre-wrap; overflow-wrap: anywhere; line-height: 1.55; }
.msg.agent pre { background: var(--code); border: 1px solid var(--soft-line); border-radius: 9px; padding: 8px 10px; overflow-x: auto; white-space: pre;
  margin: 6px 0; font: 11.5px/1.45 ui-monospace, Consolas, monospace; }
code.inl { background: #f1f2f4; border: 1px solid var(--soft-line); padding: 0 5px; border-radius: 5px; font: 11.5px ui-monospace, Consolas, monospace; }
.tool { font-size: 12.5px; color: var(--fg2); display: flex; gap: 8px; align-items: center; min-width: 0; background: var(--soft);
  border: 1px solid var(--soft-line); border-radius: 10px; padding: 7px 10px; }
.tool .s { flex: none; width: 16px; height: 16px; display: grid; place-items: center; }
.tool .s svg { width: 12px; height: 12px; }
.tool .n { flex: none; font-weight: 500; }
.tool .d { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; color: var(--muted); }
.card { border: 1px solid #0f1115; background: #fff; border-radius: 14px; display: flex; flex-direction: column; overflow: hidden;
  box-shadow: 0 8px 24px -12px rgba(15,17,21,.25); }
.card > .t { font-weight: 600; overflow-wrap: anywhere; padding: 10px 12px; }
.card > .row, .card > .note { padding: 0 12px 11px; }
.card.done { border-color: var(--soft-line); background: var(--soft); box-shadow: none; }
.card.done > .t { color: var(--fg2); font-weight: 500; }
.card.done pre.diff { max-height: 96px; }
pre.diff { margin: 0 0 10px; max-height: 240px; overflow: auto; white-space: pre; background: var(--code); border-top: 1px solid var(--soft-line);
  border-bottom: 1px solid var(--soft-line); padding: 6px 0; font: 11.5px/1.6 ui-monospace, Consolas, monospace; }
pre.diff span { display: block; padding: 0 12px; color: var(--fg2); min-height: 1.6em; }
pre.diff.wrap span { white-space: pre-wrap; overflow-wrap: anywhere; }
pre.diff span.add { color: #15803d; background: #effaf2; } pre.diff span.del { color: #b91c1c; background: #fdf0f0; } pre.diff span.gap { color: var(--muted); }
.working { display: flex; gap: 8px; align-items: center; font-size: 12px; color: var(--fg2); flex: 1; min-width: 0; }
.spin { width: 13px; height: 13px; border-radius: 50%; border: 2px solid var(--line); border-top-color: #0f1115; animation: dp-spin .9s linear infinite; flex: none; }
@keyframes dp-spin { to { transform: rotate(360deg); } }
.pickbar { position: fixed; top: 14px; left: 50%; transform: translateX(-50%); background: #fff; color: var(--fg); border: 1px solid var(--line);
  border-radius: 999px; padding: 6px 6px 6px 14px; font-size: 12.5px; box-shadow: 0 12px 30px -10px rgba(15,17,21,.3); pointer-events: auto;
  display: flex; gap: 10px; align-items: center; }
.mask { position: fixed; inset: 0; pointer-events: none; }
.mask.shield { pointer-events: auto; }
.mask .box { position: fixed; background: #000; border: none; border-radius: 0; padding: 0; box-shadow: none; }
.mask .outline { position: fixed; border: 3px solid #f85149; border-radius: 3px; }
/* the agent is using the page */
.ctlbar { position: fixed; top: 14px; left: 50%; transform: translateX(-50%); max-width: calc(100vw - 32px); background: #0f1115; color: #fff;
  border-radius: 999px; padding: 6px 6px 6px 13px; font: 12.5px system-ui, sans-serif; display: flex; gap: 10px; align-items: center;
  pointer-events: auto; box-shadow: 0 12px 30px -10px rgba(0,0,0,.45); white-space: nowrap; }
.ctlbar .live { width: 8px; height: 8px; border-radius: 50%; background: #22c55e; flex: none; animation: dp-live 1.4s ease-in-out infinite; }
@keyframes dp-live { 0%, 100% { box-shadow: 0 0 0 3px rgba(34,197,94,.28); } 50% { box-shadow: 0 0 0 6px rgba(34,197,94,.06); } }
.ctlbar .what { opacity: .7; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
.ctlbar .stop { background: rgba(255,255,255,.12); color: #fff; border: none; border-radius: 999px; padding: 5px 11px; font: 600 12px system-ui, sans-serif;
  cursor: pointer; flex: none; }
.ctlbar .stop:hover { background: rgba(255,255,255,.22); }
.ring { position: fixed; width: 30px; height: 30px; margin: -15px 0 0 -15px; border: 2px solid #0f1115; border-radius: 50%;
  box-shadow: 0 0 0 2px rgba(255,255,255,.9); pointer-events: none; animation: dp-ring .8s ease-out forwards; }
@keyframes dp-ring { from { transform: scale(.4); opacity: 1; } to { transform: scale(1.4); opacity: 0; } }
.who { position: fixed; margin: 14px 0 0 12px; background: #0f1115; color: #fff; font: 600 11px/1 system-ui, sans-serif; padding: 5px 8px;
  border-radius: 6px 9px 9px 9px; pointer-events: none; white-space: nowrap; animation: dp-fade 1.6s ease-in forwards; }
@keyframes dp-fade { 0%, 70% { opacity: 1; } 100% { opacity: 0; } }
/* result card */
.res { border: 1px solid var(--line); background: #fff; border-radius: 14px; display: flex; flex-direction: column; overflow: hidden;
  box-shadow: 0 8px 24px -12px rgba(15,17,21,.2); }
.res > * { padding-left: 12px; padding-right: 12px; }
.res .t { font-weight: 650; color: var(--ok); padding-top: 11px; padding-bottom: 5px; display: flex; gap: 7px; align-items: center; }
.res .t svg { width: 15px; height: 15px; }
.res.bad .t { color: var(--bad); }
.res .txt { color: var(--fg2); padding-bottom: 6px; }
.res .ck { display: flex; gap: 8px; align-items: center; font-size: 12.5px; overflow-wrap: anywhere; padding-bottom: 4px; }
.res .ck svg { width: 13px; height: 13px; flex: none; }
.res .files { font-size: 11.5px; color: var(--muted); padding-top: 4px; padding-bottom: 8px; }
.res .shots { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; padding-bottom: 12px; }
.res figure { margin: 0; display: flex; flex-direction: column; gap: 4px; cursor: zoom-in; padding: 0; }
.res figure.big { grid-column: 1 / -1; cursor: zoom-out; }
.res img { width: 100%; border: 1px solid var(--line); border-radius: 8px; background: var(--soft); min-height: 40px; }
.res figcaption { font-size: 11px; color: var(--muted); }
/* drawing on the page */
.drawlayer { position: fixed; inset: 0; pointer-events: auto; cursor: crosshair; background: rgba(15,17,21,.035); touch-action: none; }
.drawlayer svg { position: absolute; left: 0; top: 0; width: 100%; height: 100%; overflow: visible; }
.drawbar { position: fixed; top: 14px; left: 50%; transform: translateX(-50%); background: #fff; color: var(--fg); border: 1px solid var(--line);
  border-radius: 14px; padding: 6px; display: flex; gap: 4px; align-items: center; box-shadow: 0 12px 30px -10px rgba(15,17,21,.3);
  pointer-events: auto; font: 12.5px system-ui, sans-serif; white-space: nowrap; max-width: calc(100vw - 24px); }
.drawbar .hint { color: var(--muted); padding: 0 8px 0 6px; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
.drawbar .sep { width: 1px; height: 22px; background: var(--line); margin: 0 3px; flex: none; }
.tbtn { height: 30px; min-width: 30px; padding: 0 9px; border-radius: 9px; border: none; background: transparent; color: var(--fg2);
  display: inline-flex; align-items: center; justify-content: center; gap: 6px; cursor: pointer; font: 500 12.5px system-ui, sans-serif; flex: none; }
.tbtn:hover { background: #f4f5f7; color: var(--fg); }
.tbtn.on { background: #0f1115; color: #fff; }
.tbtn.primary { background: #0f1115; color: #fff; padding: 0 13px; }
.tbtn.primary:hover { background: #2a2d33; }
.tbtn svg { width: 14px; height: 14px; }
.tbtn:disabled { opacity: .4; cursor: default; }
/* "watch me" recording */
.recbar { position: fixed; top: 14px; left: 50%; transform: translateX(-50%); background: #fff; color: var(--fg); border: 1px solid var(--line);
  border-radius: 16px; padding: 6px 6px 6px 14px; display: flex; flex-direction: column; gap: 6px; box-shadow: 0 12px 30px -10px rgba(15,17,21,.3);
  pointer-events: auto; font: 12.5px system-ui, sans-serif; max-width: calc(100vw - 24px); }
.recbar .line { display: flex; gap: 8px; align-items: center; white-space: nowrap; }
.recbar .dot { width: 9px; height: 9px; border-radius: 50%; background: #e5484d; flex: none; animation: dp-rec 1.2s ease-in-out infinite; }
@keyframes dp-rec { 50% { opacity: .3; } }
.recbar .t { font-variant-numeric: tabular-nums; color: var(--fg2); }
.recbar .n { color: var(--muted); margin-right: 4px; }
.recbar .noterow { display: flex; gap: 6px; padding-right: 2px; }
.recbar input { flex: 1; min-width: 240px; border: 1px solid var(--line); border-radius: 9px; padding: 6px 9px; font: 12.5px system-ui, sans-serif;
  outline: none; color: var(--fg); background: #fff; }
.recbar input:focus { border-color: #c9ccd3; }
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
    sizes: false, chatSizes: false, // phone, tablet and desktop screenshots
    drawing: false, drawSending: false, tool: "arrow", marks: [], cur: null,
    recording: null,    // { startAt, steps } while "watch me" records
  };
  const covered = () => state.picking || state.drawing || state.drawSending || !!state.recording;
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
  const launcher = h("div", { class: "launcher", title: "", onclick: () => openPanel() }, mark(), "Ask Devpeek", badge);
  const fixBtn = h("button", { class: "fix hidden", title: "Ask your agent to find and fix what failed", onclick: () => fixIt() }, ICONS.bolt(), "Fix with agent");
  const dock = h("div", { class: "dock" }, launcher, fixBtn);
  const tip = h("div", { class: "tip" }, "Devpeek: ask your agent about this page");
  const renderLauncher = () => {
    const off = state.open || state.hiddenLauncher || covered();
    dock.classList.toggle("hidden", off);
    tip.classList.toggle("hidden", off);
    fixBtn.classList.toggle("hidden", !state.failures);
    badge.classList.toggle("hidden", !state.failures);
    badge.textContent = state.failures > 99 ? "99+" : String(state.failures);
    clear(tip);
    if (state.failures) {
      const parts = [];
      if (state.failedRequests) parts.push(state.failedRequests + (state.failedRequests === 1 ? " failed request" : " failed requests"));
      if (state.pageErrors) parts.push(state.pageErrors + (state.pageErrors === 1 ? " page error" : " page errors"));
      tip.append(h("b", { class: "bad" }, parts.join(", ")), " · latest: " + state.lastFailure);
    } else {
      tip.append("Devpeek: ask your agent about this page");
    }
  };

  // ---- pick bar ----
  const pickbar = h("div", { class: "pickbar hidden" },
    "Click the element you mean",
    h("button", { class: "btn small", onclick: () => cancelPick() }, "Cancel · Esc"));

  // ---- mask layer (only visible while Devpeek takes a screenshot) ----
  const mask = h("div", { class: "mask hidden" });

  // ---- panel ----
  const panel = h("div", { class: "panel hidden" });

  // ---- "the agent is using this tab" ----
  const ctlWhat = h("span", { class: "what" });
  const ctlWho = h("b", {});
  const ctlbar = h("div", { class: "ctlbar hidden" }, h("span", { class: "live" }), ctlWho, ctlWhat,
    h("button", { class: "stop", onclick: () => { ctlbar.classList.add("hidden"); stopChat(); } }, "■ Stop"));
  let ctlTimer = 0;
  const showControl = (msg) => {
    ctlWho.textContent = (msg.agent || "The agent") + " is using this tab";
    ctlWhat.textContent = msg.what || "";
    ctlbar.classList.remove("hidden");
    clearTimeout(ctlTimer);
    ctlTimer = setTimeout(() => ctlbar.classList.add("hidden"), 8000);
    if (typeof msg.x === "number" && typeof msg.y === "number") {
      const at = { left: msg.x + "px", top: msg.y + "px" };
      const ring = h("div", { class: "ring", style: at });
      const who = h("div", { class: "who", style: at }, msg.agent || "Agent");
      root.append(ring, who);
      setTimeout(() => ring.remove(), 800);
      setTimeout(() => who.remove(), 1600);
    }
  };
  // ---- drawing on the page ----
  // Marks are drawn over the live page; Devpeek then takes the screenshot and
  // draws the same marks into it, and names the element under each one.
  const RED = "#e5484d";
  const MAX_MARKS = 12;
  const svgEl = (tag, attrs) => {
    const e = document.createElementNS(SVG, tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, String(v));
    return e;
  };
  const drawSvg = document.createElementNS(SVG, "svg");
  const drawLayer = h("div", { class: "drawlayer hidden" });
  drawLayer.append(drawSvg);
  const drawbar = h("div", { class: "drawbar hidden" });
  // The arrow head, as Devpeek draws it into the screenshot.
  const arrowGeom = (a, b) => {
    const l = Math.hypot(b.x - a.x, b.y - a.y);
    if (l < 1) return { base: a, tri: [a, a, a] };
    const ux = (b.x - a.x) / l, uy = (b.y - a.y) / l;
    let hl = 16, hw = 8;
    if (hl > l * 0.6) { hl = l * 0.6; hw = l * 0.3; }
    const base = { x: b.x - ux * hl, y: b.y - uy * hl };
    return { base, tri: [b, { x: base.x - uy * hw, y: base.y + ux * hw }, { x: base.x + uy * hw, y: base.y - ux * hw }] };
  };
  const labelPoint = (m) => {
    let p = m.points[0];
    if (m.kind === "box") { const c = m.points[m.points.length - 1]; p = { x: Math.min(p.x, c.x), y: Math.min(p.y, c.y) }; }
    return { x: Math.max(12, Math.min(innerWidth - 12, p.x - 4)), y: Math.max(12, Math.min(innerHeight - 12, p.y - 4)) };
  };
  const paintMarks = () => {
    while (drawSvg.firstChild) drawSvg.firstChild.remove();
    const all = state.marks.concat(state.cur ? [state.cur] : []);
    all.forEach((m, i) => {
      const p = m.points;
      for (const [stroke, w] of [["#fff", 6], [RED, 3]]) {
        const st = { fill: "none", stroke, "stroke-width": w, "stroke-linecap": "round", "stroke-linejoin": "round" };
        if (m.kind === "arrow") {
          const g = arrowGeom(p[0], p[p.length - 1]);
          drawSvg.append(svgEl("line", { ...st, x1: p[0].x, y1: p[0].y, x2: g.base.x, y2: g.base.y }),
            svgEl("polygon", { ...st, "stroke-width": w / 2, fill: stroke, points: g.tri.map((q) => q.x + "," + q.y).join(" ") }));
        } else if (m.kind === "box") {
          const a = p[0], c = p[p.length - 1];
          drawSvg.append(svgEl("rect", { ...st, x: Math.min(a.x, c.x), y: Math.min(a.y, c.y), width: Math.abs(c.x - a.x), height: Math.abs(c.y - a.y) }));
        } else {
          drawSvg.append(svgEl("polyline", { ...st, points: p.map((q) => q.x + "," + q.y).join(" ") }));
        }
      }
      const at = labelPoint(m);
      drawSvg.append(svgEl("circle", { cx: at.x, cy: at.y, r: 11, fill: "#fff" }), svgEl("circle", { cx: at.x, cy: at.y, r: 9.5, fill: RED }));
      const t = svgEl("text", { x: at.x, y: at.y + 4, "text-anchor": "middle", fill: "#fff", "font-size": 11.5, "font-weight": 700, "font-family": "system-ui, sans-serif" });
      t.textContent = String(i + 1);
      drawSvg.append(t);
    });
  };
  const tbtn = (label, ico, title, on, cls) => h("button", { class: "tbtn" + (cls ? " " + cls : ""), title, "aria-label": title, onclick: on }, ico, label);
  const renderDrawbar = () => {
    clear(drawbar);
    const tool = (id, ico, label) => {
      const b = tbtn(label, ico, label, () => { state.tool = id; renderDrawbar(); }, state.tool === id ? "on" : "");
      return b;
    };
    const n = state.marks.length;
    const undo = tbtn("", ICONS.undo(), "Undo (Ctrl+Z)", () => { state.marks.pop(); paintMarks(); renderDrawbar(); });
    undo.disabled = !n;
    const done = tbtn("Done", null, "Attach the drawing", () => finishDraw(), "primary");
    done.disabled = !n;
    drawbar.append(tool("arrow", ICONS.arrow(), "Arrow"), tool("box", ICONS.box(), "Box"), tool("pen", ICONS.pen(), "Pen"),
      h("span", { class: "sep" }), undo,
      h("span", { class: "hint" }, n ? n + (n === 1 ? " mark" : " marks") + (n >= MAX_MARKS ? " (most)" : "") : "Draw on the page · Esc to cancel"),
      h("span", { class: "sep" }), tbtn("Cancel", null, "Cancel drawing", () => cancelDraw(), "ghost"), done);
  };
  let drag = 0;
  drawLayer.addEventListener("pointerdown", (e) => {
    if (!e.isTrusted || e.button !== 0 || state.marks.length >= MAX_MARKS) return;
    e.preventDefault();
    drag = e.pointerId;
    try { drawLayer.setPointerCapture(e.pointerId); } catch (err) {}
    const p = { x: e.clientX, y: e.clientY };
    state.cur = { kind: state.tool, points: state.tool === "pen" ? [p] : [p, p] };
    paintMarks();
  });
  drawLayer.addEventListener("pointermove", (e) => {
    if (!e.isTrusted || !state.cur || e.pointerId !== drag) return;
    const p = { x: e.clientX, y: e.clientY };
    const pts = state.cur.points;
    if (state.cur.kind === "pen") {
      const last = pts[pts.length - 1];
      if (Math.hypot(p.x - last.x, p.y - last.y) >= 3 && pts.length < 500) pts.push(p);
    } else {
      pts[1] = p;
    }
    paintMarks();
  });
  const endStroke = (e) => {
    if (!e.isTrusted || !state.cur || e.pointerId !== drag) return;
    const m = state.cur;
    state.cur = null;
    const xs = m.points.map((q) => q.x), ys = m.points.map((q) => q.y);
    const big = Math.max(Math.max(...xs) - Math.min(...xs), Math.max(...ys) - Math.min(...ys)) >= 8;
    if (big) state.marks.push(m);
    paintMarks();
    renderDrawbar();
  };
  drawLayer.addEventListener("pointerup", endStroke);
  drawLayer.addEventListener("pointercancel", endStroke);
  // The page must not scroll under the marks.
  drawLayer.addEventListener("wheel", (e) => e.preventDefault(), { passive: false });

  // ---- "watch me" recording bar ----
  const recTime = h("span", { class: "t" }, "0:00");
  const recSteps = h("span", { class: "n" });
  const noteInput = h("input", { placeholder: "What should happen here? (Enter to add)", maxlength: "500" });
  const noteRow = h("div", { class: "noterow hidden" }, noteInput,
    h("button", { class: "btn small", onclick: () => addNote() }, "Add"));
  const recbar = h("div", { class: "recbar hidden" },
    h("div", { class: "line" }, h("span", { class: "dot" }), h("b", {}, "Recording"), recTime, recSteps,
      h("button", { class: "btn small", title: "Add a note at this point", onclick: () => toggleNote() }, ICONS.note(), "Note"),
      h("button", { class: "btn small primary", title: "Stop and attach the recording", onclick: () => stopRecording() }, "■ Done"),
      h("button", { class: "btn small ghost", onclick: () => cancelRecording() }, "Cancel")),
    noteRow);
  const fmtTime = (ms) => { const sec = Math.max(0, Math.floor(ms / 1000)); return Math.floor(sec / 60) + ":" + String(sec % 60).padStart(2, "0"); };
  const renderRec = () => {
    const r = state.recording;
    recbar.classList.toggle("hidden", !r);
    if (!r) return;
    recTime.textContent = fmtTime(Date.now() - r.startAt);
    recSteps.textContent = "· " + r.steps + (r.steps === 1 ? " step" : " steps") + (r.notes ? " · " + r.notes + (r.notes === 1 ? " note" : " notes") : "");
  };
  setInterval(() => { if (state.recording) renderRec(); }, 1000);
  noteInput.addEventListener("keydown", (e) => {
    if (!e.isTrusted) return;
    if (e.key === "Enter") { e.preventDefault(); addNote(); }
    if (e.key === "Escape") { noteRow.classList.add("hidden"); }
  });

  root.append(dock, tip, pickbar, panel, ctlbar, drawLayer, drawbar, recbar, mask);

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
    panel.classList.toggle("hidden", !state.open || covered());
    pickbar.classList.toggle("hidden", !state.picking);
    drawLayer.classList.toggle("hidden", !state.drawing);
    drawbar.classList.toggle("hidden", !state.drawing);
    renderRec();
    ui.msgs = null;
    if (!state.open) return;
    clear(panel);
    const p = state.preview || {};
    const inChat = state.view === "chat" && chat();
    panel.append(h("div", { class: "head" },
      mark(), h("span", { class: "title" }, "Devpeek"),
      h("span", { class: "grow" }),
      inChat ? h("span", { class: "pill", title: chat().project || "" }, h("span", { class: "on" }), agentName(chat().agent)) : null,
      inChat ? h("button", { class: "ib", title: "New chat", "aria-label": "New chat", onclick: () => newChat() }, ICONS.plus()) : null,
      !inChat && chat() ? h("button", { class: "btn small", onclick: () => { state.view = "chat"; render(); } }, "Back to chat") : null,
      h("button", { class: "ib", title: "Close", "aria-label": "Close", onclick: () => closePanel() }, ICONS.x())));
    if (inChat) { renderChat(); return; }
    panel.append(h("div", { class: "sub", title: p.url || "" }, p.url || location.href));

    const body = h("div", { class: "body" });
    panel.append(body);

    if (state.result) {
      renderResult(body);
      return;
    }

    const shotsOK = p.screenshots !== "never";
    body.append(h("div", { class: "row" },
      h("button", { class: "btn", title: "Click the element that looks wrong", onclick: () => startPick() }, ICONS.target(), p.element ? "Point again" : "Point"),
      shotsOK ? h("button", { class: "btn", title: "Draw arrows, boxes or freehand marks on the page", onclick: () => startDraw() }, ICONS.pen(), p.drawing ? "Draw again" : "Draw") : null,
      h("button", { class: "btn", title: "Record the steps that lead to the problem, with notes", onclick: () => startRecording() }, ICONS.rec(), p.recording ? "Record again" : "Watch me"),
      p.element ? h("button", { class: "btn ghost", onclick: () => clearElement() }, "Clear element") : null));
    if (state.error) body.append(h("div", { class: "err" }, state.error));
    body.append(h("div", { class: "sect" }, "Attached · sent with your message"));
    if (p.drawing) {
      body.append(h("div", { class: "chip" }, h("span", { class: "ic bad" }, ICONS.pen()),
        h("div", { class: "main" }, h("div", { class: "l1" }, "Screenshot with your drawing · " + p.drawing.marks + (p.drawing.marks === 1 ? " mark" : " marks")),
          h("div", { class: "l2" }, (p.drawing.lines || []).join("\n"))),
        h("button", { class: "rm", title: "Remove the drawing", onclick: () => clearDrawing() }, "✕")));
    } else if (p.screenshots !== "never") {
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
    if (p.recording) {
      body.append(h("div", { class: "chip" }, h("span", { class: "ic bad" }, ICONS.rec()),
        h("div", { class: "main" }, h("div", { class: "l1" }, "Recording"), h("div", { class: "l2" }, p.recording.line + " · with the requests and errors meanwhile")),
        h("button", { class: "rm", title: "Remove the recording", onclick: () => clearRecording() }, "✕")));
    }
    if (p.sizes) {
      const on = state.sizes;
      body.append(h("div", { class: "chip" + (on ? "" : " off") }, h("span", { class: "ic" }, ICONS.sizes()),
        h("div", { class: "main" }, h("div", { class: "l1" }, on ? "Phone, tablet and desktop screenshots" : "Screen sizes (not included)"),
          h("div", { class: "l2" }, "For layout bugs. The page is resized to 390, 820 and 1280 pixels wide for a moment.")),
        h("button", { class: "rm", title: on ? "Leave out" : "Include", onclick: () => { state.sizes = !state.sizes; render(); } }, on ? "✕" : "＋")));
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
    if (p.actions && !p.recording) {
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
      return h("label", { class: "dest" + (dst === value ? " on" : "") + (disabled ? " disabled" : ""), title: disabled || "" }, r, text);
    };
    const sendBtn = h("button", { class: "send", title: "Send (Ctrl+Enter)", "aria-label": "Send", onclick: () => send() }, ICONS.up());
    if (state.busy) sendBtn.disabled = true;
    const chatOff = state.agentError || (state.agent && !canChat() ? "Install Claude Code or Codex to chat here" : "");
    const foot = h("div", { class: "foot" },
      h("div", { class: "box" }, ta,
        h("div", { class: "row" },
          h("div", { class: "seg", title: "Where your message goes" },
            state.agent || state.agentError ? dest("panel", "Chat here", chatOff) : null,
            dest("terminal", "My terminal agent"), dest("report", "Bug report")),
          sendBtn)));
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
    const msgs = h("div", { class: "body msgs" });
    panel.append(msgs);
    ui.msgs = msgs;
    ui.nodes = new Map();
    ui.chatId = c.id;
    for (const ev of c.events) upsertNode(ev, false);
    msgs.scrollTop = msgs.scrollHeight;

    const ta = h("textarea", { class: "short", placeholder: chatPlaceholder(c), maxlength: "4000" });
    ui.chatTa = ta;
    ta.value = state.chatText;
    ta.addEventListener("input", () => { state.chatText = ta.value; });
    ta.addEventListener("keydown", (e) => {
      if (e.key === "Enter" && !e.shiftKey && !e.isComposing && e.isTrusted) { e.preventDefault(); sendChat(); }
    });
    const send = h("button", { class: "send", title: "Send (Enter)", "aria-label": "Send", onclick: () => sendChat() }, ICONS.up());
    ui.send = send;
    const shotsOK = p.screenshots !== "never";
    const tools = h("div", { class: "row" },
      h("button", { class: "btn small", title: "Point at an element to attach it", onclick: () => startPick() }, ICONS.target(), "Point"),
      shotsOK ? h("button", { class: "btn small", title: "Draw on the page", onclick: () => startDraw() }, ICONS.pen(), "Draw") : null,
      h("button", { class: "btn small", title: "Record steps with notes (Watch me)", onclick: () => startRecording() }, ICONS.rec(), "Record"),
      shotsOK ? h("button", {
        class: "btn small icon" + (state.chatShot ? " on" : ""), title: "Attach a screenshot of this tab to your next message", "aria-label": "Screenshot",
        onclick: () => { state.chatShot = !state.chatShot; render(); },
      }, ICONS.camera()) : null,
      p.sizes ? h("button", {
        class: "btn small icon" + (state.chatSizes ? " on" : ""), title: "Attach phone, tablet and desktop screenshots to your next message", "aria-label": "Screen sizes",
        onclick: () => { state.chatSizes = !state.chatSizes; render(); },
      }, ICONS.sizes()) : null,
      send);
    const foot = h("div", { class: "foot" });
    if (p.element) {
      foot.append(h("div", { class: "chip" }, h("span", { class: "ic link" }, "⌖"),
        h("div", { class: "main" }, h("div", { class: "l1" }, p.element.label), h("div", { class: "l2" }, "Sent with your next message")),
        h("button", { class: "rm", title: "Leave out", onclick: () => clearElement() }, "✕")));
    }
    if (p.drawing) {
      foot.append(h("div", { class: "chip" }, h("span", { class: "ic bad" }, ICONS.pen()),
        h("div", { class: "main" }, h("div", { class: "l1" }, "Drawing · " + p.drawing.marks + (p.drawing.marks === 1 ? " mark" : " marks")), h("div", { class: "l2" }, "Sent with your next message")),
        h("button", { class: "rm", title: "Remove", onclick: () => clearDrawing() }, "✕")));
    }
    if (p.recording) {
      foot.append(h("div", { class: "chip" }, h("span", { class: "ic bad" }, ICONS.rec()),
        h("div", { class: "main" }, h("div", { class: "l1" }, "Recording · " + p.recording.line), h("div", { class: "l2" }, "Sent with your next message")),
        h("button", { class: "rm", title: "Remove", onclick: () => clearRecording() }, "✕")));
    }
    if (state.error) foot.append(h("div", { class: "err" }, state.error));
    const action = h("div", { class: "row hidden" });
    ui.action = action;
    foot.append(action, h("div", { class: "box" }, ta, tools),
      h("div", { class: "proj", title: c.project }, ICONS.folder(), h("span", { class: "p" }, c.project),
        c.mode === "read-only" ? h("span", {}, "· read only") : null,
        h("span", { class: "grow" }), h("span", {}, "Enter to send · Shift+Enter for a new line")));
    panel.append(foot);
    updateAction();
    if (!state.busy) setTimeout(() => ta.focus(), 0);
  };

  const chatPlaceholder = (c) => c.running ? "The agent is working…" : "Reply, or point at something…";
  const updateAction = () => {
    const c = chat();
    if (!ui.action || !c) return;
    if (ui.chatTa) ui.chatTa.placeholder = chatPlaceholder(c);
    clear(ui.action);
    ui.action.classList.toggle("hidden", !c.running);
    if (c.running) {
      ui.action.append(h("div", { class: "working" }, h("span", { class: "spin" }), agentName(c.agent) + " is working…"),
        h("button", { class: "btn small danger", onclick: () => stopChat() }, "■ Stop"));
    }
    if (ui.send) ui.send.disabled = c.running || state.busy;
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
      pre.append(h("span", { class: cls }, line));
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
        const s = ev.status === "ok" ? h("span", { class: "s ok" }, ICONS.check()) : ev.status === "failed" ? h("span", { class: "s bad" }, ICONS.cross()) : h("span", { class: "s" }, h("span", { class: "spin" }));
        return h("div", { class: "tool", title: (ev.tool || "") + " " + (ev.summary || "") }, s,
          h("span", { class: "n" }, toolLabel(ev.tool)), ev.summary ? h("span", { class: "d mono" }, ev.summary) : null);
      }
      case "approval": return renderApproval(ev);
      case "result": return renderVerdict(ev);
      case "done":
        if (ev.failed) return h("div", { class: "err" }, "✗ " + (ev.text || "The turn ended with an error"));
        return h("div", { class: "note" }, (ev.text === "Stopped" ? "■ Stopped" : "✓ Done") + (ev.cost_usd ? " · $" + ev.cost_usd.toFixed(2) : ""));
      case "error": return h("div", { class: "err" }, ev.text || "");
      case "note": return h("div", { class: "note" }, ev.text || "");
    }
    return h("div", { class: "note" }, ev.text || "");
  };

  const shotCache = new Map();
  const loadShot = (id) => {
    if (!shotCache.has(id)) shotCache.set(id, call("agent.shot", { id }).then((r) => (r && r.src) || "").catch(() => ""));
    return shotCache.get(id);
  };

  const renderVerdict = (ev) => {
    const checks = ev.checks || [];
    const allOK = checks.length > 0 && checks.every((c) => c.ok);
    const card = h("div", { class: "res" + (allOK || !checks.length ? "" : " bad") },
      h("div", { class: "t" }, allOK || !checks.length ? ICONS.checkc() : ICONS.crossc(), allOK ? "Verified" : checks.length ? "Not everything passed" : "Result"),
      ev.text ? h("div", { class: "txt" }, ev.text) : null);
    for (const c of checks) {
      card.append(h("div", { class: "ck" }, h("span", { class: c.ok ? "ok" : "bad" }, c.ok ? ICONS.check() : ICONS.cross()),
        h("span", {}, c.check || ""), c.detail ? h("span", { class: "note" }, "· " + c.detail) : null));
    }
    if ((ev.files || []).length) card.append(h("div", { class: "files" }, "Changed · " + ev.files.join(", ")));
    const shots = [["Before", ev.before], ["After", ev.after]].filter((x) => x[1]);
    if (shots.length) {
      const row = h("div", { class: "shots" });
      for (const [label, id] of shots) {
        const img = h("img", { alt: label });
        const fig = h("figure", { title: "Click to enlarge" }, img, h("figcaption", {}, label));
        fig.addEventListener("click", () => fig.classList.toggle("big"));
        loadShot(id).then((src) => { if (src) img.src = src; else img.alt = label + " (no longer kept)"; });
        row.append(fig);
      }
      card.append(row);
    }
    return card;
  };

  const renderApproval = (ev) => {
    const pendingQ = ev.status === "pending";
    const title = {
      browser: (ev.summary || "Use the page") + "?",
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
        const chatLabel = ev.kind === "edit" ? "Allow edits for this chat" : ev.kind === "browser" ? "Allow browser use for this chat" : "Allow for this chat";
        card.append(h("div", { class: "row" }, mk("Allow", "allow", "primary"), mk(chatLabel, "allow_chat"), mk("Deny", "deny", "ghost")));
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
      const pv = state.preview || {};
      const shot = state.shot && pv.screenshots !== "never";
      const sizes = state.sizes && !!pv.sizes;
      const dst = curDest();
      if (dst === "panel") {
        await call("agent.send", { text: state.note, context: true, screenshot: shot, sizes, exclude: Array.from(state.exclude) });
        state.note = "";
        state.sizes = false;
        state.exclude.clear();
        state.view = "chat";
        await loadAgent();
        const p = await call("open").catch(() => null);
        if (p) state.preview = p;
      } else {
        const r = await call("send", { note: state.note, dest: dst, screenshot: shot, sizes: sizes && dst === "terminal", exclude: Array.from(state.exclude) });
        state.sizes = false;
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
    const pv = state.preview || {};
    if (!state.chatText.trim() && !pv.element && !pv.drawing && !pv.recording) return;
    state.busy = true;
    state.error = "";
    updateAction();
    try {
      await call("agent.send", { text: state.chatText, context: false, screenshot: state.chatShot, sizes: state.chatSizes && !!pv.sizes });
      state.chatText = "";
      state.chatShot = false;
      state.chatSizes = false;
      const p = await call("open").catch(() => null);
      if (p) state.preview = p;
    } catch (e) {
      state.error = e.message;
    }
    state.busy = false;
    render();
  };

  // ---- drawing ----
  const startDraw = () => {
    state.drawing = true;
    state.marks = [];
    state.cur = null;
    state.error = "";
    render();
    paintMarks();
    renderDrawbar();
  };
  const cancelDraw = () => {
    state.drawing = false;
    state.marks = [];
    state.cur = null;
    paintMarks();
    render();
  };
  const finishDraw = async () => {
    if (!state.marks.length) { cancelDraw(); return; }
    const marks = state.marks.map((m) => ({ kind: m.kind, points: m.points }));
    // Hide everything first: Devpeek hit-tests and photographs the page.
    state.drawing = false;
    state.drawSending = true;
    state.marks = [];
    paintMarks();
    render();
    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
    try {
      await call("draw", { marks, vw: innerWidth, vh: innerHeight });
    } catch (e) {
      state.error = e.message;
    }
    state.drawSending = false;
    state.open = true;
    if (state.view !== "chat" || !chat()) state.result = null;
    refresh();
  };
  const clearDrawing = async () => {
    try { await call("clearDrawing"); } catch (e) {}
    refresh();
  };

  // ---- "watch me" ----
  const startRecording = async () => {
    state.error = "";
    try {
      const st = await call("record.start");
      state.recording = { startAt: Date.now() - ((st && st.elapsed) || 0), steps: (st && st.steps) || 0, notes: 0 };
    } catch (e) {
      state.error = e.message;
    }
    noteInput.value = "";
    noteRow.classList.add("hidden");
    render();
  };
  const stopRecording = async () => {
    try { await call("record.stop"); } catch (e) { state.error = e.message; }
    state.recording = null;
    state.open = true;
    state.result = null;
    render();
    refresh();
  };
  const cancelRecording = () => {
    call("record.cancel").catch(() => {});
    state.recording = null;
    render();
  };
  const clearRecording = async () => {
    try { await call("record.clear"); } catch (e) {}
    refresh();
  };
  const toggleNote = () => {
    noteRow.classList.toggle("hidden");
    if (!noteRow.classList.contains("hidden")) setTimeout(() => noteInput.focus(), 0);
  };
  const addNote = async () => {
    const text = noteInput.value.trim();
    if (!text) return;
    try {
      const st = await call("record.note", { text });
      noteInput.value = "";
      noteRow.classList.add("hidden");
      if (state.recording && st) { state.recording.notes = st.notes; state.recording.steps = st.steps; }
      renderRec();
    } catch (e) {
      noteInput.value = text;
    }
  };

  // ---- one click on "Fix with agent" ----
  const FIX_TEXT = "Something failed on this page: see the failed requests and errors attached. Find the cause, fix it, and check the fix.";
  const fixIt = async () => {
    state.open = true;
    state.view = "compose";
    state.result = null;
    render();
    await refresh();
    const c = chat();
    if (c && c.running) {
      // Don't interrupt the agent: leave the request in the box.
      state.view = "chat";
      state.chatText = FIX_TEXT;
      render();
      return;
    }
    if (canChat()) {
      state.dest = "panel";
      state.note = FIX_TEXT;
      await send();
      return;
    }
    state.dest = "terminal";
    state.note = FIX_TEXT;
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
      case "control":
        showControl(msg);
        break;
      case "recording":
        if (state.recording && msg.status) {
          state.recording.steps = msg.status.steps || 0;
          state.recording.notes = msg.status.notes || 0;
          renderRec();
        }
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
  // While hidden, a transparent shield takes clicks, so a click meant for the
  // panel never lands on the page underneath. passThrough leaves it off: the
  // agent hides the panel to click the element under it.
  const hideable = [dock, tip, pickbar, panel, ctlbar, drawLayer, drawbar, recbar];
  globalThis.__devpeekPanelCapture = (on, outline, passThrough) => {
    clear(mask);
    mask.classList.toggle("shield", !!on && !passThrough);
    if (on) {
      root.classList.add("capturing");
      for (const el of hideable) el.style.setProperty("visibility", "hidden", "important");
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
    for (const el of hideable) el.style.removeProperty("visibility");
    return true;
  };

  addEventListener("keydown", (e) => {
    if (!e.isTrusted) return;
    if (e.key === "Escape" && state.picking) { cancelPick(); return; }
    if (state.drawing) {
      if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); cancelDraw(); return; }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "z") { e.preventDefault(); e.stopPropagation(); state.marks.pop(); paintMarks(); renderDrawbar(); return; }
    }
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
      // A recording continues across page loads.
      call("record.state").then((st) => {
        if (st && st.active) {
          state.recording = { startAt: Date.now() - (st.elapsed || 0), steps: st.steps || 0, notes: st.notes || 0 };
          render();
        }
      }, () => {});
      call("agent.state", { light: true }).then((s) => {
        if (s && s.control) showControl(s.control); // the agent loaded this page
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
