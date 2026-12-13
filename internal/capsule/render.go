package capsule

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Markdown renders a GitHub-issue-ready summary. Attach the capsule file
// itself for the full detail.
func Markdown(c *Capsule, fileName string) string {
	var b strings.Builder
	title := c.Title
	if title == "" && len(c.Summary.Headline) > 0 {
		title = c.Summary.Headline[0]
	}
	if title == "" {
		title = "Devpeek capsule"
	}
	fmt.Fprintf(&b, "## Bug capsule: %s\n\n", mdInline(title))
	env := []string{c.From.Local().Format("2006-01-02 15:04:05") + " (" + span(c.From, c.To) + ")"}
	if c.Environment.Browser != "" {
		env = append(env, c.Environment.Browser)
	}
	if c.Environment.OS != "" {
		env = append(env, c.Environment.OS)
	}
	env = append(env, c.Tool)
	b.WriteString("Recorded " + strings.Join(env, " · ") + "\n\n")
	if c.Note != "" {
		b.WriteString("> " + strings.ReplaceAll(mdInline(c.Note), "\n", "\n> ") + "\n\n")
	}
	s := c.Summary
	fmt.Fprintf(&b, "%d requests · **%d failed** · %d console errors · %d backend errors · %d user actions · %d screenshots\n\n",
		s.Requests, s.Failed, s.ConsoleErrors, s.BackendErrors, s.Actions, s.Screenshots)
	if len(s.Headline) > 0 {
		b.WriteString("**What failed**\n\n")
		for _, h := range s.Headline {
			b.WriteString("- " + mdInline(h) + "\n")
		}
		b.WriteString("\n")
	}
	if steps := Steps(c, 30); len(steps) > 0 {
		b.WriteString("**Steps** (from the recording)\n\n")
		for i, st := range steps {
			mark := ""
			if st.Error {
				mark = "❌ "
			}
			fmt.Fprintf(&b, "%d. %s`%s` %s\n", i+1, mark, st.Time.Local().Format("15:04:05"), mdInline(st.Text))
		}
		b.WriteString("\n")
	}
	n := 0
	for _, r := range c.Requests {
		q := r.Request
		if !q.IsError() || q.IsCanceled() {
			continue
		}
		if n++; n > 5 {
			break
		}
		fmt.Fprintf(&b, "<details><summary>%s</summary>\n\n", htmlEscape(RequestText(r)))
		if r.SentBy != "" {
			b.WriteString("- sent by: `" + r.SentBy + "`\n")
		}
		if r.ServerAction != "" {
			b.WriteString("- server action: `" + r.ServerAction + "`\n")
		}
		if sb := servedBy(r.Backend); sb != "" {
			b.WriteString("- served by: `" + sb + "`\n")
		}
		if q.RequestBody.Text != "" {
			b.WriteString("\nRequest body:\n\n" + fence(q.RequestBody.Text, 2000))
		}
		if q.ResponseBody.Text != "" {
			b.WriteString("\nResponse body:\n\n" + fence(q.ResponseBody.Text, 2000))
		}
		b.WriteString("\n</details>\n\n")
	}
	if fileName != "" {
		fmt.Fprintf(&b, "Full recording: `%s` (attach it). View it with `devpeek capsule view %s`, or give it to an agent.\n", fileName, fileName)
	}
	return b.String()
}

// Steps are the timeline entries worth reading as reproduction steps:
// user actions, failures, console and backend errors. Newest `max` kept.
func Steps(c *Capsule, max int) []Event {
	var out []Event
	for _, e := range c.Timeline {
		if e.Kind == "action" || e.Error {
			out = append(out, e)
		}
	}
	if max > 0 && len(out) > max {
		out = out[len(out)-max:]
	}
	return out
}

func servedBy(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var b struct {
		ServedBy string `json:"served_by"`
	}
	_ = json.Unmarshal(raw, &b)
	return b.ServedBy
}

func span(a, b time.Time) string {
	d := b.Sub(a).Round(time.Second)
	if d < 0 {
		d = 0
	}
	return d.String()
}

func fence(s string, max int) string {
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "\n… (truncated; see the capsule file)"
	}
	lang := ""
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			if pretty, err := json.MarshalIndent(v, "", "  "); err == nil && len(pretty) < 4*max {
				s = string(pretty)
			}
			lang = "json"
		}
	}
	ticks := "```"
	for strings.Contains(s, ticks) {
		ticks += "`"
	}
	return ticks + lang + "\n" + s + "\n" + ticks + "\n"
}

// mdInline neutralises Markdown and HTML in untrusted one-line text.
func mdInline(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := strings.NewReplacer("<", "&lt;", ">", "&gt;", "[", "\\[", "]", "\\]", "*", "\\*", "_", "\\_", "`", "'", "|", "\\|", "@", "@​")
	return r.Replace(s)
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "@", "@​")
	return r.Replace(s)
}

// HTML renders a self-contained viewer (no network access). Capsule content
// is untrusted: the viewer only ever inserts it as text.
func HTML(c *Capsule) ([]byte, error) {
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetEscapeHTML(true) // <, > and & become <… so the JSON can't end the script tag
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	title := c.Title
	if title == "" {
		title = "Devpeek capsule " + c.Created.Local().Format("2006-01-02 15:04")
	}
	page := strings.Replace(viewerHTML, "{{TITLE}}", htmlEscape(title), 1)
	page = strings.Replace(page, "{{DATA}}", strings.TrimSpace(data.String()), 1)
	return []byte(page), nil
}

const viewerHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{TITLE}}</title>
<style>
:root{--bg:#fff;--fg:#1b1f24;--mut:#5b6470;--line:#e3e6ea;--err:#c62828;--errbg:#fdecea;--acc:#1f6feb;--chip:#f2f4f7;--code:#f6f8fa}
@media (prefers-color-scheme:dark){:root{--bg:#0f1115;--fg:#e6e8eb;--mut:#9aa3ad;--line:#2a2f37;--err:#ff6b6b;--errbg:#3a1d1d;--acc:#58a6ff;--chip:#1b1f26;--code:#161b22}}
*{box-sizing:border-box}body{margin:0;font:14px/1.5 system-ui,-apple-system,Segoe UI,Roboto,sans-serif;background:var(--bg);color:var(--fg)}
header{padding:20px 28px;border-bottom:1px solid var(--line)}h1{font-size:20px;margin:0 0 4px}h2{font-size:15px;margin:24px 0 8px}
.mut{color:var(--mut)}main{padding:8px 28px 40px;max-width:1200px}
.notice{background:var(--chip);border-left:3px solid var(--acc);padding:8px 12px;margin:12px 0;font-size:13px}
.stats{display:flex;gap:8px;flex-wrap:wrap;margin-top:10px}.stat{background:var(--chip);border-radius:6px;padding:4px 10px}.stat b{font-size:15px}.stat.bad b{color:var(--err)}
.head li{color:var(--err)}
nav{display:flex;gap:6px;margin:16px 0 8px;flex-wrap:wrap}nav button{border:1px solid var(--line);background:var(--chip);color:var(--fg);border-radius:14px;padding:3px 12px;cursor:pointer}nav button.on{background:var(--acc);border-color:var(--acc);color:#fff}
table{border-collapse:collapse;width:100%}td{padding:5px 8px;border-bottom:1px solid var(--line);vertical-align:top}td.t{white-space:nowrap;color:var(--mut);font-variant-numeric:tabular-nums;width:1%}
td.k{width:1%;white-space:nowrap}.kind{font-size:11px;text-transform:uppercase;letter-spacing:.04em;border-radius:4px;padding:1px 6px;background:var(--chip)}
tr.err td{background:var(--errbg)}tr.err .txt{color:var(--err);font-weight:600}tr.click{cursor:pointer}tr.click:hover td{background:var(--chip)}
pre{background:var(--code);padding:10px;border-radius:6px;overflow:auto;max-height:420px;font:12px/1.45 ui-monospace,Consolas,monospace;white-space:pre-wrap;word-break:break-word}
.detail{padding:6px 8px 14px}.kv{display:grid;grid-template-columns:140px 1fr;gap:2px 12px;font-size:13px}.kv div:nth-child(odd){color:var(--mut)}
.shots{display:grid;grid-template-columns:repeat(auto-fill,minmax(280px,1fr));gap:12px}.shots figure{margin:0;border:1px solid var(--line);border-radius:6px;overflow:hidden}.shots img{width:100%;display:block;cursor:zoom-in}.shots figcaption{padding:6px 8px;font-size:12px}
dialog{max-width:95vw;max-height:95vh;padding:0;border:0}dialog img{max-width:95vw;max-height:95vh;display:block}
</style></head><body>
<header><h1 id="title"></h1><div class="mut" id="meta"></div><div class="stats" id="stats"></div></header>
<main>
<div class="notice" id="notice"></div><div id="note"></div>
<div id="headline"></div>
<nav id="filters"></nav>
<table><tbody id="timeline"></tbody></table>
<h2>Screenshots</h2><div class="shots" id="shots"></div>
<dialog id="zoom"></dialog>
</main>
<script type="application/json" id="capsule">{{DATA}}</script>
<script>
(() => {
  const c = JSON.parse(document.getElementById("capsule").textContent);
  const $ = (id) => document.getElementById(id);
  const el = (tag, props, ...kids) => { const e = document.createElement(tag); if (props) for (const [k, v] of Object.entries(props)) { if (k === "class") e.className = v; else if (k === "text") e.textContent = v; else e.setAttribute(k, v); } for (const k of kids) if (k != null) e.append(k); return e; };
  const time = (t) => { const d = new Date(t); return isNaN(d) ? "" : d.toLocaleTimeString([], { hour12: false }) + "." + String(d.getMilliseconds()).padStart(3, "0"); };
  const s = c.summary || {};
  $("title").textContent = c.title || (s.headline && s.headline[0]) || "Devpeek capsule";
  document.title = $("title").textContent;
  const env = c.environment || {};
  $("meta").textContent = [new Date(c.from).toLocaleString(), env.browser, env.os, c.tool].filter(Boolean).join(" · ");
  const stat = (n, label, bad) => el("span", { class: "stat" + (bad && n ? " bad" : "") }, el("b", { text: String(n || 0) }), " " + label);
  $("stats").append(stat(s.requests, "requests"), stat(s.failed, "failed", true), stat(s.console_errors, "console errors", true), stat(s.backend_errors, "backend errors", true), stat(s.actions, "actions"), stat(s.screenshots, "screenshots"));
  $("notice").textContent = c.notice || "";
  if (c.note) $("note").append(el("p", null, el("b", { text: "Note: " }), c.note));
  if (s.headline && s.headline.length) { const ul = el("ul", { class: "head" }); for (const h of s.headline) ul.append(el("li", { text: h })); $("headline").append(el("h2", { text: "What failed" }), ul); }
  const reqs = new Map((c.requests || []).map((r) => [r.request.id, r]));
  const shots = new Map((c.screenshots || []).map((x) => [x.id, x]));
  const kinds = [["all", "Everything"], ["steps", "Steps & errors"], ["action", "Actions"], ["request", "Requests"], ["console", "Console"], ["log", "Backend"], ["screenshot", "Screenshots"]];
  let filter = "steps";
  const body = (label, b) => { if (!b || !b.text) return b && b.state && b.state !== "" ? el("div", { class: "mut", text: label + ": " + b.state + (b.reason ? " (" + b.reason + ")" : "") }) : null; let t = b.text; try { if (/^[\[{]/.test(t.trim())) t = JSON.stringify(JSON.parse(t), null, 2); } catch (e) {} return el("div", null, el("div", { class: "mut", text: label }), el("pre", { text: t })); };
  const headers = (label, h) => { if (!h) return null; const keys = Object.keys(h); if (!keys.length) return null; return el("details", null, el("summary", { text: label + " (" + keys.length + ")" }), el("pre", { text: keys.map((k) => k + ": " + h[k]).join("\n") })); };
  const requestDetail = (r) => {
    const q = r.request, kv = el("div", { class: "kv" });
    const add = (k, v) => { if (v) kv.append(el("div", { text: k }), el("div", { text: String(v) })); };
    add("URL", q.url); add("Status", q.status ? q.status + " " + (q.status_text || "") : q.state); add("Type", q.type);
    add("Sent by", r.sent_by); add("Called from", r.called_from); add("Server action", r.server_action);
    if (q.failure) add("Failure", q.failure.error_text + (q.failure.blocked_reason ? " · " + q.failure.blocked_reason : "") + (q.failure.cors_error ? " · CORS " + q.failure.cors_error : ""));
    if (q.duration_ms) add("Duration", Math.round(q.duration_ms) + " ms");
    let be = null;
    if (r.backend) { const b = r.backend; add("Served by", b.served_by); be = el("details", null, el("summary", { text: "Backend detail" }), el("pre", { text: JSON.stringify(b, null, 2) })); }
    return el("div", { class: "detail" }, kv, headers("Request headers", q.request_headers), body("Request body", q.request_body), headers("Response headers", q.response_headers), body("Response body", q.response_body), be);
  };
  const render = () => {
    const tb = $("timeline"); tb.textContent = "";
    for (const e of c.timeline || []) {
      if (filter === "steps" ? !(e.kind === "action" || e.error) : filter !== "all" && e.kind !== filter) continue;
      const tr = el("tr", { class: (e.error ? "err " : "") + (e.kind === "request" || e.kind === "screenshot" ? "click" : "") },
        el("td", { class: "t", text: time(e.time) }), el("td", { class: "k" }, el("span", { class: "kind", text: e.kind })), el("td", { class: "txt", text: e.text }));
      tb.append(tr);
      if (e.kind === "request" && reqs.has(e.ref)) {
        let open = null;
        tr.addEventListener("click", () => { if (open) { open.remove(); open = null; return; } open = el("tr", null, el("td", { colspan: "3" }, requestDetail(reqs.get(e.ref)))); tr.after(open); });
      } else if (e.kind === "screenshot" && shots.has(e.ref)) {
        tr.addEventListener("click", () => zoom(shots.get(e.ref)));
      }
    }
    if (!tb.children.length) tb.append(el("tr", null, el("td", { class: "mut", colspan: "3", text: "Nothing here." })));
  };
  for (const [k, label] of kinds) { const b = el("button", { text: label }); if (k === filter) b.className = "on"; b.addEventListener("click", () => { filter = k; for (const x of $("filters").children) x.className = ""; b.className = "on"; render(); }); $("filters").append(b); }
  const zoom = (x) => { const d = $("zoom"); d.textContent = ""; const img = el("img", { src: "data:image/jpeg;base64," + x.data, alt: x.reason }); img.addEventListener("click", () => d.close()); d.append(img); d.showModal(); };
  for (const x of c.screenshots || []) {
    if (!x.data || !/^[A-Za-z0-9+/=]+$/.test(x.data)) continue;
    const img = el("img", { src: "data:image/jpeg;base64," + x.data, alt: x.reason, loading: "lazy" });
    img.addEventListener("click", () => zoom(x));
    $("shots").append(el("figure", null, img, el("figcaption", { text: time(x.time) + " · " + x.reason })));
  }
  if (!$("shots").children.length) $("shots").append(el("p", { class: "mut", text: "No screenshots in this capsule." }));
  render();
})();
</script></body></html>
`
