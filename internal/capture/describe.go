package capture

// describeScript runs as a function on the picked element (this) in the
// page's main world, where frameworks attach their component data. It only
// reads, and returns plain JSON. Values of password fields are never read.
//
// Components:
//   - React 16–19 (development builds): the element's fiber; the owner
//     component (_debugOwner) or the nearest function/class component; the
//     JSX location from _debugSource (React ≤18) or the render stack
//     (_debugStack, React 19), which Devpeek resolves through source maps.
//   - Vue 3 (development): __vueParentComponent and the SFC's __file.
//   - Svelte (development): __svelte_meta.loc.
const describeScript = `function () {
  const el = this;
  const out = { tag: "" };
  const clip = (s, n) => { s = String(s == null ? "" : s).replace(/\s+/g, " ").trim(); return s.length > n ? s.slice(0, n - 1) + "…" : s; };
  const esc = (s) => (window.CSS && CSS.escape) ? CSS.escape(s) : String(s).replace(/[^\w-]/g, "\\$&");
  const selector = (el) => {
    try {
      if (el.id && document.querySelectorAll("#" + esc(el.id)).length === 1) return "#" + esc(el.id);
      for (const a of ["data-testid", "data-test", "data-cy", "name"]) {
        const v = el.getAttribute(a);
        if (v) { const s = el.localName + "[" + a + "=\"" + v.replace(/"/g, "\\\"") + "\"]"; if (document.querySelectorAll(s).length === 1) return s; }
      }
      const parts = [];
      for (let n = el; n && n.nodeType === 1 && parts.length < 5; n = n.parentElement) {
        let p = n.localName;
        if (n.id) { parts.unshift(p + "#" + esc(n.id)); break; }
        const cls = (typeof n.className === "string" ? n.className : "").trim().split(/\s+/).filter((c) => c && !/\d{3,}|^css-|^sc-|__/.test(c)).slice(0, 2);
        if (cls.length) p += "." + cls.map(esc).join(".");
        const sib = n.parentElement ? Array.from(n.parentElement.children).filter((c) => c.localName === n.localName) : [];
        if (sib.length > 1) p += ":nth-of-type(" + (sib.indexOf(n) + 1) + ")";
        parts.unshift(p);
      }
      return parts.join(" > ");
    } catch (e) { return ""; }
  };
  const implicitRole = { a: "link", button: "button", input: "textbox", select: "combobox", textarea: "textbox", img: "img",
    h1: "heading", h2: "heading", h3: "heading", h4: "heading", nav: "navigation", main: "main", table: "table", li: "listitem", form: "form" };

  const react = (el) => {
    let fiber = null;
    for (let n = el; n && !fiber; n = n.parentNode) {
      for (const k of Object.keys(n)) {
        if (k.startsWith("__reactFiber$") || k.startsWith("__reactInternalInstance$")) { fiber = n[k]; break; }
      }
    }
    if (!fiber) return null;
    // React keeps two copies of each fiber; use the one in the committed
    // tree, or props and owners can be from an earlier render.
    const isCurrent = (f) => { let t = f, n = 0; while (t && t.return && n++ < 10000) t = t.return; return !!(t && t.stateNode && t.stateNode.current === t); };
    const cur = (f) => (f && f.alternate && !isCurrent(f)) ? f.alternate : f;
    fiber = cur(fiber);
    const nameOf = (f) => {
      if (!f) return "";
      if (typeof f.name === "string" && !f.type && !f.tag) return f.name; // React 19 server component info
      let t = f.type;
      if (!t || typeof t === "string") return "";
      if (typeof t === "function") return t.displayName || t.name || "Anonymous";
      if (t.displayName) return t.displayName;
      if (t.render) return t.render.displayName || t.render.name || "ForwardRef";
      if (t.type) return nameOf({ type: t.type });
      return "";
    };
    const src = (f) => f && f._debugSource ? { file: String(f._debugSource.fileName || ""), line: f._debugSource.lineNumber | 0, column: f._debugSource.columnNumber | 0 } : null;
    const stack = (f) => {
      const s = f && f._debugStack;
      if (!s) return "";
      return String(typeof s === "string" ? s : s.stack || "").slice(0, 6000);
    };
    const out = { framework: "react", parents: [] };
    const here = src(fiber);
    if (here && here.file) Object.assign(out, here);
    else { const st = stack(fiber); if (st) out.stack = st; }
    // The component that rendered this element: its owner, or the nearest
    // component above it.
    let comp = cur(fiber._debugOwner || null);
    if (!nameOf(comp)) { comp = null; for (let f = fiber.return; f; f = f.return) { if (nameOf(f)) { comp = f; break; } } }
    if (comp) {
      out.name = nameOf(comp);
      if (!out.file && !out.stack) { const st = stack(comp); if (st) out.stack = st; }
      const p = comp.memoizedProps;
      if (p && typeof p === "object") {
        const simple = {};
        let n = 0;
        for (const [k, v] of Object.entries(p)) {
          if (k === "children" || n >= 12) continue;
          if (v === null || ["string", "number", "boolean"].includes(typeof v)) { simple[k] = typeof v === "string" ? clip(v, 120) : v; n++; }
        }
        if (n) out.props = JSON.stringify(simple).slice(0, 1500);
      }
      let up = cur(comp._debugOwner || null);
      if (!nameOf(up)) { up = null; for (let f = comp.return; f; f = f.return) { if (nameOf(f)) { up = f; break; } } }
      for (let f = up, i = 0; f && i < 3; i++) {
        const s = src(f);
        out.parents.push({ name: nameOf(f), file: s ? s.file : "", line: s ? s.line : 0 });
        let next = cur(f._debugOwner || null);
        if (!nameOf(next)) { next = null; for (let g = f.return; g; g = g.return) { if (nameOf(g)) { next = g; break; } } }
        f = next;
      }
    }
    return out;
  };
  const vue = (el) => {
    let inst = null;
    for (let n = el; n && !inst; n = n.parentNode) inst = n.__vueParentComponent || null;
    if (!inst) return null;
    const nameOf = (i) => { const t = (i && i.type) || {}; return t.name || t.__name || (t.__file ? String(t.__file).split(/[\\/]/).pop().replace(/\.\w+$/, "") : "Anonymous"); };
    const out = { framework: "vue", name: nameOf(inst), file: String((inst.type && inst.type.__file) || ""), parents: [] };
    for (let p = inst.parent, i = 0; p && i < 3; p = p.parent, i++) out.parents.push({ name: nameOf(p), file: String((p.type && p.type.__file) || "") });
    try {
      const props = inst.props || {};
      const simple = {}; let n = 0;
      for (const k of Object.keys(props)) {
        const v = props[k];
        if (n >= 12) break;
        if (v === null || ["string", "number", "boolean"].includes(typeof v)) { simple[k] = typeof v === "string" ? clip(v, 120) : v; n++; }
      }
      if (n) out.props = JSON.stringify(simple).slice(0, 1500);
    } catch (e) {}
    return out;
  };
  const svelte = (el) => {
    for (let n = el; n; n = n.parentNode) {
      const m = n.__svelte_meta;
      if (m && m.loc) {
        // Svelte 4 stores 0-based lines (and a char offset); Svelte 5 doesn't.
        const line = (m.loc.line | 0) + ("char" in m.loc ? 1 : 0);
        return { framework: "svelte", file: String(m.loc.file || ""), line, column: (m.loc.column | 0) + 1, likely: !("char" in m.loc), parents: [] };
      }
    }
    return null;
  };

  try {
    out.tag = el.localName || String(el.nodeName || "").toLowerCase();
    out.id = el.id || "";
    out.classes = (typeof el.className === "string" ? el.className : (el.getAttribute && el.getAttribute("class")) || "").trim().split(/\s+/).filter(Boolean).slice(0, 8);
    out.selector = selector(el);
    const isSecret = (n) => n.matches && n.matches('input[type="password" i], input[autocomplete^="cc-" i], input[autocomplete="one-time-code" i]');
    out.text = isSecret(el) ? "" : clip(el.innerText != null ? el.innerText : el.textContent, 400);
    let html = el.outerHTML || "";
    if (isSecret(el) || (el.querySelector && el.querySelector('input[type="password" i], input[autocomplete^="cc-" i]'))) {
      const c = el.cloneNode(true);
      for (const n of [c, ...c.querySelectorAll("input")]) if (isSecret(n)) n.removeAttribute("value");
      html = c.outerHTML;
    }
    out.html = html.length > 2000 ? html.slice(0, 1999) + "…" : html;
    const r = el.getBoundingClientRect();
    out.rect = { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height) };
    const cs = getComputedStyle(el);
    out.styles = {};
    for (const k of ["display", "visibility", "opacity", "position", "color", "background-color", "font-size", "font-weight", "overflow", "z-index"]) out.styles[k] = cs.getPropertyValue(k);
    out.role = (el.getAttribute && el.getAttribute("role")) || implicitRole[out.tag] || "";
    out.name = clip((el.getAttribute && (el.getAttribute("aria-label") || el.getAttribute("alt") || el.getAttribute("title"))) || (isSecret(el) ? "" : el.innerText) || "", 200);
    out.url = location.href;
    out.title = document.title;
    out.viewport = { w: innerWidth, h: innerHeight, dpr: devicePixelRatio };
    try { out.component = react(el) || vue(el) || svelte(el) || null; } catch (e) { out.component = null; }
  } catch (e) { out.error = String(e && e.message || e); }
  return out;
}`
