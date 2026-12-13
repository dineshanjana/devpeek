// Package browser finds and launches a Chromium-based browser with remote
// debugging enabled on a random loopback port and a dedicated profile.
package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound is returned when no supported browser is installed.
var ErrNotFound = errors.New("no Chrome, Edge, Brave or Chromium installation found; set browser.path in ~/.devpeek/config.yaml or DEVPEEK_BROWSER")

// Find returns the browser executable to use. configured may be "auto",
// empty, or a full path.
func Find(configured string) (string, error) {
	if env := os.Getenv("DEVPEEK_BROWSER"); env != "" {
		configured = env
	}
	if configured != "" && configured != "auto" {
		if _, err := os.Stat(configured); err != nil {
			return "", fmt.Errorf("browser.path %q: %w", configured, err)
		}
		return configured, nil
	}
	for _, c := range candidates() {
		if filepath.IsAbs(c) {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c, nil
			}
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", ErrNotFound
}

// Options controls how the browser is launched.
type Options struct {
	Path     string
	Profile  string
	Headless bool
}

// Instance is a running browser.
type Instance struct {
	WSURL   string // ws://127.0.0.1:PORT/devtools/browser/ID
	Port    int
	PID     int
	Managed bool // false if Devpeek re-attached to an already running browser
	Exe     string
	cmd     *exec.Cmd
	exited  chan struct{}
}

// Exited is closed when a browser launched by this process exits. For a
// re-attached browser it is never closed (connection loss is the signal).
func (i *Instance) Exited() <-chan struct{} { return i.exited }

// Kill terminates a browser launched by this process.
func (i *Instance) Kill() {
	if i.cmd != nil && i.cmd.Process != nil {
		_ = i.cmd.Process.Kill()
	}
}

// Launch starts the browser, or re-attaches to a browser already running
// with the same profile (e.g. after the daemon was restarted).
func Launch(ctx context.Context, o Options) (*Instance, error) {
	if err := os.MkdirAll(o.Profile, 0o700); err != nil {
		return nil, fmt.Errorf("create profile dir: %w", err)
	}
	portFile := filepath.Join(o.Profile, "DevToolsActivePort")

	// Re-attach if a browser with this profile is still alive.
	if port, path, err := readPortFile(portFile); err == nil {
		if ws, err := probe(ctx, port); err == nil {
			_ = path
			return &Instance{WSURL: ws, Port: port, Managed: false, exited: make(chan struct{})}, nil
		}
	}
	_ = os.Remove(portFile)

	args := []string{
		"--remote-debugging-port=0",
		"--user-data-dir=" + o.Profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-sync",
		"--metrics-recording-only",
		"--disable-features=MediaRouter,OptimizationHints",
	}
	if o.Headless {
		args = append(args, "--headless=new")
	}
	args = append(args, "about:blank")

	cmd := exec.Command(o.Path, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start browser %s: %w", o.Path, err)
	}
	inst := &Instance{Managed: true, PID: cmd.Process.Pid, Exe: o.Path, cmd: cmd, exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(inst.exited)
	}()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			inst.Kill()
			return nil, ctx.Err()
		case <-inst.exited:
			return nil, errors.New("browser exited during startup (is another Chrome using the Devpeek profile?)")
		case <-time.After(100 * time.Millisecond):
		}
		port, path, err := readPortFile(portFile)
		if err != nil {
			continue
		}
		inst.Port = port
		inst.WSURL = fmt.Sprintf("ws://127.0.0.1:%d%s", port, path)
		return inst, nil
	}
	inst.Kill()
	return nil, errors.New("timed out waiting for the browser debugging port")
}

func readPortFile(p string) (int, string, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return 0, "", err
	}
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(string(data)), "\r\n", "\n"), "\n")
	if len(lines) < 2 {
		return 0, "", errors.New("incomplete DevToolsActivePort")
	}
	port, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || port <= 0 {
		return 0, "", errors.New("bad port in DevToolsActivePort")
	}
	return port, strings.TrimSpace(lines[1]), nil
}

// probe checks that a debugging endpoint is alive and returns its
// browser WebSocket URL.
func probe(ctx context.Context, port int) (string, error) {
	ws, _, err := probeHost(ctx, "127.0.0.1", port)
	return ws, err
}

// probeHost returns the browser WebSocket URL and a display name such as
// "Chrome" or "Edge".
func probeHost(ctx context.Context, host string, port int) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, strconv.Itoa(port))+"/json/version", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	var v struct {
		WS      string `json:"webSocketDebuggerUrl"`
		Browser string `json:"Browser"`
		UA      string `json:"User-Agent"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil || v.WS == "" {
		return "", "", errors.New("no webSocketDebuggerUrl")
	}
	return v.WS, productName(v.Browser, v.UA), nil
}

// productName turns "Chrome/158.0…" or an Edge user agent into a name.
func productName(browser, ua string) string {
	switch {
	case strings.Contains(ua, " Edg/") || strings.HasPrefix(browser, "Edg"):
		return "Edge"
	case strings.Contains(ua, "Brave") || strings.HasPrefix(browser, "Brave"):
		return "Brave"
	case strings.HasPrefix(browser, "Chromium") || strings.Contains(ua, "Chromium/"):
		return "Chromium"
	case browser != "":
		return "Chrome"
	}
	return "browser"
}
