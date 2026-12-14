// Package agentrun runs the user's own coding agent (Claude Code or Codex)
// for the Devpeek panel: it starts the agent in non-interactive mode in the
// project folder, turns its event stream into chat events, and relays the
// agent's permission questions to the panel.
//
// Devpeek never talks to a model and holds no API keys. The agent runs with
// the user's own login, settings and permission rules.
package agentrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Agent is a coding agent installed on this computer.
type Agent struct {
	ID      string `json:"id"`   // claude | codex
	Name    string `json:"name"` // Claude Code | Codex
	Version string `json:"version,omitempty"`

	path   string   // executable to start
	prefix []string // arguments before the agent's own (the script for node)
}

var known = []struct{ id, name, bin string }{
	{"claude", "Claude Code", "claude"},
	{"codex", "Codex", "codex"},
}

// Detect lists the installed agents, Claude Code first.
func Detect(ctx context.Context) []Agent {
	var out []Agent
	for _, k := range known {
		path, prefix, err := lookCommand(k.bin)
		if err != nil {
			continue
		}
		a := Agent{ID: k.id, Name: k.name, path: path, prefix: prefix}
		a.Version = version(ctx, a)
		out = append(out, a)
	}
	return out
}

// NewAgent describes an agent at a known path (tests, custom setups).
func NewAgent(id, path string, prefix ...string) Agent {
	return Agent{ID: id, Name: Name(id), path: path, prefix: prefix}
}

// Name returns the display name of an agent ID.
func Name(id string) string {
	for _, k := range known {
		if k.id == id {
			return k.name
		}
	}
	return id
}

// lookCommand finds an agent's executable. On Windows, npm installs agents
// as .cmd wrappers; running those would pass every argument through cmd.exe,
// which re-parses quotes, &, | and %. So Devpeek reads which script the
// wrapper runs and starts it with node directly.
func lookCommand(name string) (string, []string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", nil, err
	}
	if runtime.GOOS != "windows" {
		return p, nil, nil
	}
	switch strings.ToLower(filepath.Ext(p)) {
	case ".exe", ".com":
		return p, nil, nil
	case ".cmd", ".bat":
		script, ok := npmShimScript(p)
		if !ok {
			return "", nil, fmt.Errorf("%s isn't an npm wrapper Devpeek can start safely", p)
		}
		node := filepath.Join(filepath.Dir(p), "node.exe")
		if _, err := os.Stat(node); err != nil {
			if node, err = exec.LookPath("node"); err != nil {
				return "", nil, errors.New("node isn't on PATH")
			}
		}
		return node, []string{script}, nil
	}
	return "", nil, fmt.Errorf("%s: unsupported executable type", p)
}

// The line in npm's .cmd wrapper that runs the package's script.
var shimRe = regexp.MustCompile(`"%dp0%\\([^"%]+\.(?:js|cjs|mjs))"`)

func npmShimScript(cmdPath string) (string, bool) {
	b, err := os.ReadFile(cmdPath)
	if err != nil || len(b) > 64<<10 {
		return "", false
	}
	m := shimRe.FindSubmatch(b)
	if m == nil {
		return "", false
	}
	script := filepath.Join(filepath.Dir(cmdPath), filepath.FromSlash(strings.ReplaceAll(string(m[1]), `\`, "/")))
	if fi, err := os.Stat(script); err != nil || fi.IsDir() {
		return "", false
	}
	return script, true
}

var versionRe = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?`)

func version(ctx context.Context, a Agent) string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.path, append(append([]string{}, a.prefix...), "--version")...)
	setProcAttrs(cmd)
	cmd.Env = childEnv("")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return versionRe.FindString(string(out))
}

// childEnv is the environment for an agent process. Claude Code refuses to
// start inside another Claude Code session, which it detects through these
// variables; the daemon may have been started from one.
func childEnv(conversation string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SSE_PORT", "DEVPEEK_CONVERSATION":
			continue
		}
		env = append(env, kv)
	}
	if conversation != "" {
		env = append(env, "DEVPEEK_CONVERSATION="+conversation)
	}
	return env
}
