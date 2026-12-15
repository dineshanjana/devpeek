package agentrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dineshanjana/devpeek/internal/textdiff"
)

// Decisions the panel (or `devpeek agent approvals`) can give.
const (
	Allow     = "allow"
	AllowChat = "allow_chat" // allow this and similar calls for the rest of the chat
	Deny      = "deny"
)

// verdict is what Devpeek's rules say about a tool call before asking.
type verdict int

const (
	vDefer verdict = iota // no decision: the agent's own permission rules decide
	vAllow
	vDeny
	vAsk
)

// Tools that only read. Devpeek gives no decision for these, so the
// agent's own rules apply (Claude Code allows reads inside the project and
// refuses the rest in non-interactive mode).
var readOnlyTools = map[string]bool{
	"Read": true, "Glob": true, "Grep": true, "LS": true, "NotebookRead": true,
	"TodoWrite": true, "Task": true, "Agent": true, "BashOutput": true,
	"KillShell": true, "KillBash": true, "ExitPlanMode": true,
	"ListMcpResourcesTool": true, "ReadMcpResourceTool": true,
}

var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// ask is a question for the user.
type ask struct {
	kind    string // edit | command | tool
	summary string
	detail  string
	key     string // what "allow for this chat" remembers
	tool    string // the agent's tool name
}

// judge applies Devpeek's rules to one tool call.
func (c *Conversation) judge(tool string, input json.RawMessage) (verdict, string, *ask) {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	str := func(k string) string { s, _ := in[k].(string); return s }

	switch {
	case readOnlyTools[tool]:
		return vDefer, "", nil
	case strings.HasPrefix(tool, "mcp__devpeek__"):
		return vAllow, "Devpeek's own tools only read captured data", nil
	case editTools[tool]:
		p := str("file_path")
		if p == "" {
			p = str("notebook_path")
		}
		if p == "" {
			return vDeny, "no file path", nil
		}
		abs, ok := inside(c.Project, p)
		if !ok {
			return vDeny, "Devpeek only allows edits inside the project folder " + c.Project, nil
		}
		if c.allowEdits {
			return vAllow, "edits allowed for this chat", nil
		}
		return vAsk, "", &ask{kind: "edit", summary: rel(c.Project, abs), detail: editDiff(tool, abs, input), key: "edits"}
	case tool == "Bash" || tool == "PowerShell":
		cmd := strings.TrimSpace(str("command"))
		if c.allowed["cmd:"+cmd] {
			return vAllow, "this command was allowed for this chat", nil
		}
		summary := str("description")
		if summary == "" {
			summary = firstLine(cmd, 120)
		}
		return vAsk, "", &ask{kind: "command", summary: clip(summary, 160), detail: clip(cmd, 4000), key: "cmd:" + cmd}
	}
	if c.allowed["tool:"+tool] {
		return vAllow, "this tool was allowed for this chat", nil
	}
	summary, _ := toolSummary(tool, input)
	detail := ""
	if len(input) > 2 {
		detail = clip(string(input), 2000)
	}
	return vAsk, "", &ask{kind: "tool", summary: summary, detail: detail, key: "tool:" + tool}
}

// inside reports whether p (absolute, or relative to the project) is inside
// the project folder, and returns its absolute form. Symbolic links are
// resolved where they exist so a link can't lead out of the project.
func inside(project, p string) (string, bool) {
	if project == "" {
		return "", false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(project, p)
	}
	p = filepath.Clean(p)
	root := resolve(filepath.Clean(project))
	target := resolve(p)
	r, err := filepath.Rel(root, target)
	if runtime.GOOS == "windows" {
		r, err = filepath.Rel(strings.ToLower(root), strings.ToLower(target))
	}
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return p, false
	}
	return p, true
}

// resolve follows symbolic links in the longest existing prefix of p.
func resolve(p string) string {
	var tail []string
	cur := p
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{r}, tail...)...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

// rel shortens p to a path relative to the project folder when it is inside
// it. Symbolic links are resolved on both sides first if the plain paths
// don't match: an agent may report a file by its real path (on macOS
// /private/var/… for /var/…) while the project was opened through a link.
func rel(project, p string) string {
	if project == "" || !filepath.IsAbs(p) {
		return p
	}
	under := func(root, target string) (string, bool) {
		r, err := filepath.Rel(root, target)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
			return "", false
		}
		return filepath.ToSlash(r), true
	}
	if r, ok := under(filepath.Clean(project), filepath.Clean(p)); ok {
		return r
	}
	if r, ok := under(resolve(filepath.Clean(project)), resolve(filepath.Clean(p))); ok {
		return r
	}
	return p
}

const maxDiffFile = 1 << 20

// editDiff shows what an edit would change, as a unified diff.
func editDiff(tool, path string, input json.RawMessage) string {
	var in struct {
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
		Content    string `json:"content"`
		Edits      []struct {
			OldString  string `json:"old_string"`
			NewString  string `json:"new_string"`
			ReplaceAll bool   `json:"replace_all"`
		} `json:"edits"`
		NewSource string `json:"new_source"`
	}
	_ = json.Unmarshal(input, &in)
	old := ""
	exists := false
	if fi, err := os.Stat(path); err == nil && !fi.IsDir() && fi.Size() <= maxDiffFile {
		if b, err := os.ReadFile(path); err == nil {
			old, exists = strings.ReplaceAll(string(b), "\r\n", "\n"), true
		}
	}
	norm := func(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
	replace := func(s, o, n string, all bool) (string, bool) {
		o, n = norm(o), norm(n)
		if o == "" || !strings.Contains(s, o) {
			return s, false
		}
		if all {
			return strings.ReplaceAll(s, o, n), true
		}
		return strings.Replace(s, o, n, 1), true
	}
	var next string
	switch tool {
	case "Write":
		next = norm(in.Content)
		if !exists {
			return textdiff.Unified("", next, 0, 80) // a new file
		}
	case "Edit":
		var ok bool
		if next, ok = replace(old, in.OldString, in.NewString, in.ReplaceAll); !ok {
			return plainDiff(in.OldString, in.NewString)
		}
	case "MultiEdit":
		next = old
		for _, e := range in.Edits {
			var ok bool
			if next, ok = replace(next, e.OldString, e.NewString, e.ReplaceAll); !ok {
				return plainDiff(e.OldString, e.NewString)
			}
		}
	default:
		return clip(in.NewSource, 2000)
	}
	d := textdiff.Unified(old, next, 2, 80)
	if d == "" {
		return "(no change)"
	}
	return d
}

// plainDiff is the fallback when the text to replace isn't in the file (the
// agent's edit will then fail on its own).
func plainDiff(o, n string) string {
	var sb strings.Builder
	for _, l := range strings.Split(strings.ReplaceAll(o, "\r\n", "\n"), "\n") {
		sb.WriteString("- " + l + "\n")
	}
	for _, l := range strings.Split(strings.ReplaceAll(n, "\r\n", "\n"), "\n") {
		sb.WriteString("+ " + l + "\n")
	}
	return clip(sb.String(), 6000)
}
