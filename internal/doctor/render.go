package doctor

import (
	"fmt"
	"html"
	"strings"
)

var sevLabel = map[Severity]string{SevError: "Error", SevWarning: "Warning", SevInfo: "Info"}
var sevIcon = map[Severity]string{SevError: "🔴", SevWarning: "🟠", SevInfo: "🔵"}

func ids(f Finding) string {
	if len(f.Requests) == 0 {
		return ""
	}
	parts := make([]string, len(f.Requests))
	for i, id := range f.Requests {
		parts[i] = fmt.Sprintf("#%d", id)
	}
	return strings.Join(parts, ", ")
}

// Headline summarises the report in one line.
func Headline(rep Report) string {
	e, w, i := rep.BySeverity["error"], rep.BySeverity["warning"], rep.BySeverity["info"]
	if e+w+i == 0 {
		return fmt.Sprintf("No problems found in %s.", plural(rep.Requests, "request", "requests"))
	}
	return fmt.Sprintf("%s, %s, %s in %s.", plural(e, "error", "errors"), plural(w, "warning", "warnings"),
		plural(i, "note", "notes"), plural(rep.Requests, "request", "requests"))
}

// Markdown renders the report for sharing (issues, PRs, chat).
func Markdown(rep Report) string {
	var b strings.Builder
	b.WriteString("# Devpeek doctor report\n\n")
	fmt.Fprintf(&b, "%s  \n", Headline(rep))
	fmt.Fprintf(&b, "Generated %s", rep.GeneratedAt.Local().Format("2006-01-02 15:04"))
	if !rep.WindowStart.IsZero() {
		fmt.Fprintf(&b, " · traffic since %s", rep.WindowStart.Local().Format("15:04:05"))
	}
	if len(rep.Pages) > 0 {
		fmt.Fprintf(&b, " · pages on %s", strings.Join(rep.Pages, ", "))
	}
	b.WriteString("\n\n")
	for _, n := range rep.Notes {
		fmt.Fprintf(&b, "> %s\n\n", n)
	}
	for _, sev := range []Severity{SevError, SevWarning, SevInfo} {
		var list []Finding
		for _, f := range rep.Findings {
			if f.Severity == sev {
				list = append(list, f)
			}
		}
		if len(list) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s %ss (%d)\n\n", sevIcon[sev], sevLabel[sev], len(list))
		for _, f := range list {
			fmt.Fprintf(&b, "### %s\n\n", f.Title)
			fmt.Fprintf(&b, "*%s · %s*", f.Category, f.Rule)
			if r := ids(f); r != "" {
				fmt.Fprintf(&b, " · requests %s", r)
			}
			b.WriteString("\n\n")
			if f.Detail != "" {
				b.WriteString(f.Detail + "\n\n")
			}
			if f.Hint != "" {
				b.WriteString("**Fix:** " + f.Hint + "\n\n")
			}
		}
	}
	b.WriteString("---\n*Generated locally by devpeek doctor. Secrets in URLs and messages are redacted.*\n")
	return b.String()
}

// HTML renders a self-contained page (no external files, scripts or fonts).
func HTML(rep Report) string {
	e := html.EscapeString
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Devpeek doctor report</title><style>
:root{--bg:#f7f7f8;--card:#fff;--ink:#1d1d1f;--mute:#6b6b76;--line:#e4e4ea;--err:#c62828;--warn:#b45309;--info:#1d5fbf}
@media (prefers-color-scheme:dark){:root{--bg:#16161a;--card:#1f1f25;--ink:#ececf1;--mute:#a0a0ad;--line:#33333d;--err:#ef6b6b;--warn:#f0a44b;--info:#6ea8ff}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);font:15px/1.55 system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:960px;margin:0 auto;padding:32px 20px 64px}h1{margin:0 0 4px;font-size:26px}
.meta{color:var(--mute);font-size:13px}.summary{display:flex;gap:12px;margin:20px 0}
.pill{flex:1;background:var(--card);border:1px solid var(--line);border-radius:10px;padding:12px 16px}
.pill b{display:block;font-size:26px}.pill.error b{color:var(--err)}.pill.warning b{color:var(--warn)}.pill.info b{color:var(--info)}
.note{background:var(--card);border-left:4px solid var(--info);padding:10px 14px;border-radius:6px;margin:12px 0;color:var(--mute)}
.f{background:var(--card);border:1px solid var(--line);border-left:5px solid var(--line);border-radius:10px;padding:14px 18px;margin:12px 0}
.f.error{border-left-color:var(--err)}.f.warning{border-left-color:var(--warn)}.f.info{border-left-color:var(--info)}
.f h3{margin:0 0 4px;font-size:16px}.tag{font-size:12px;color:var(--mute)}.tag span{margin-right:10px}
.sev{font-weight:600;text-transform:uppercase;font-size:11px;letter-spacing:.04em}
.error .sev{color:var(--err)}.warning .sev{color:var(--warn)}.info .sev{color:var(--info)}
.fix{margin-top:8px}.fix b{color:var(--mute);font-weight:600}code{font:13px ui-monospace,Consolas,monospace;background:var(--bg);padding:1px 4px;border-radius:4px}
footer{margin-top:32px;color:var(--mute);font-size:12px}
</style></head><body><main>`)
	b.WriteString("<h1>Devpeek doctor report</h1>")
	meta := "Generated " + rep.GeneratedAt.Local().Format("2006-01-02 15:04")
	if !rep.WindowStart.IsZero() {
		meta += " · traffic since " + rep.WindowStart.Local().Format("15:04:05")
	}
	if len(rep.Pages) > 0 {
		meta += " · pages on " + strings.Join(rep.Pages, ", ")
	}
	fmt.Fprintf(&b, `<div class="meta">%s · %d requests (%d API calls)</div>`, e(meta), rep.Requests, rep.APIRequests)
	b.WriteString(`<div class="summary">`)
	for _, sev := range []Severity{SevError, SevWarning, SevInfo} {
		fmt.Fprintf(&b, `<div class="pill %s"><b>%d</b>%ss</div>`, sev, rep.BySeverity[string(sev)], sevLabel[sev])
	}
	b.WriteString(`</div>`)
	for _, n := range rep.Notes {
		fmt.Fprintf(&b, `<div class="note">%s</div>`, e(n))
	}
	if len(rep.Findings) == 0 {
		b.WriteString(`<div class="note">No problems found.</div>`)
	}
	for _, f := range rep.Findings {
		fmt.Fprintf(&b, `<section class="f %s"><div class="sev">%s</div><h3>%s</h3><div class="tag"><span>%s</span><span>%s</span>`,
			f.Severity, sevLabel[f.Severity], e(f.Title), e(f.Category), e(f.Rule))
		if r := ids(f); r != "" {
			fmt.Fprintf(&b, `<span>requests %s</span>`, e(r))
		}
		b.WriteString(`</div>`)
		if f.Detail != "" {
			fmt.Fprintf(&b, `<p>%s</p>`, codeSpans(e(f.Detail)))
		}
		if f.Hint != "" {
			fmt.Fprintf(&b, `<div class="fix"><b>Fix:</b> %s</div>`, codeSpans(e(f.Hint)))
		}
		b.WriteString(`</section>`)
	}
	b.WriteString(`<footer>Generated locally by devpeek doctor. Secrets in URLs and messages are redacted. This file loads nothing from the internet.</footer></main></body></html>`)
	return b.String()
}

// codeSpans turns `x` into <code>x</code> in already-escaped text.
func codeSpans(s string) string {
	parts := strings.Split(s, "`")
	if len(parts) < 3 {
		return s
	}
	var b strings.Builder
	for i, p := range parts {
		if i%2 == 1 && i < len(parts)-1 {
			b.WriteString("<code>" + p + "</code>")
		} else {
			if i%2 == 1 {
				b.WriteString("`")
			}
			b.WriteString(p)
		}
	}
	return b.String()
}
