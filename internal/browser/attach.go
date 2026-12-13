package browser

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ErrNoDebuggableBrowser is returned by Attach("auto") when no running
// browser has remote debugging turned on.
var ErrNoDebuggableBrowser = errors.New(`no running browser with remote debugging found.
Turn it on in one of these ways, then run the command again:
  • Chrome 144+ / Edge: open chrome://inspect/#remote-debugging and enable
    "Allow remote debugging for this browser instance"
  • or start the browser yourself with a separate profile:
      chrome --remote-debugging-port=9222 --user-data-dir=<some folder>
    and run: devpeek start --attach 9222`)

// AttachOptions controls Attach.
type AttachOptions struct {
	// Target is "auto", a port ("9222"), "host:port", an http(s):// endpoint
	// or a ws:// browser URL. Only loopback hosts are accepted.
	Target string
	// SkipProfile is the Devpeek-managed profile directory, never attached to
	// by "auto".
	SkipProfile string
}

// Attach finds an already running, debug-enabled browser. The returned
// instance is not managed: Devpeek never closes it.
func Attach(ctx context.Context, o AttachOptions) (*Instance, error) {
	target := strings.TrimSpace(o.Target)
	if target == "" || target == "auto" {
		return attachAuto(ctx, o.SkipProfile)
	}
	if strings.HasPrefix(target, "ws://") || strings.HasPrefix(target, "wss://") {
		u, err := url.Parse(target)
		if err != nil {
			return nil, fmt.Errorf("--attach %q: %w", target, err)
		}
		if err := requireLoopback(u.Hostname()); err != nil {
			return nil, err
		}
		port, _ := strconv.Atoi(u.Port())
		return &Instance{WSURL: target, Port: port, Exe: "browser", exited: make(chan struct{})}, nil
	}
	host, port, err := parseHostPort(target)
	if err != nil {
		return nil, err
	}
	if err := requireLoopback(host); err != nil {
		return nil, err
	}
	if ws, name, err := probeHost(ctx, host, port); err == nil {
		return &Instance{WSURL: ws, Port: port, Exe: name, exited: make(chan struct{})}, nil
	}
	// Browsers switched on via chrome://inspect don't serve /json/version;
	// the WebSocket path is only in DevToolsActivePort.
	for _, c := range runningDebuggable(o.SkipProfile) {
		if c.port == port {
			return &Instance{WSURL: fmt.Sprintf("ws://%s%s", net.JoinHostPort(host, strconv.Itoa(port)), c.path), Port: port, Exe: c.name, exited: make(chan struct{})}, nil
		}
	}
	return nil, fmt.Errorf("nothing is answering on %s; is the browser running with --remote-debugging-port=%d?", net.JoinHostPort(host, strconv.Itoa(port)), port)
}

func attachAuto(ctx context.Context, skip string) (*Instance, error) {
	for _, c := range runningDebuggable(skip) {
		ws := fmt.Sprintf("ws://127.0.0.1:%d%s", c.port, c.path)
		if v, err := probe(ctx, c.port); err == nil {
			ws = v
		} else if !portOpen(c.port) {
			continue // stale DevToolsActivePort from a browser that has exited
		}
		return &Instance{WSURL: ws, Port: c.port, Exe: c.name, exited: make(chan struct{})}, nil
	}
	if ws, name, err := probeHost(ctx, "127.0.0.1", 9222); err == nil {
		return &Instance{WSURL: ws, Port: 9222, Exe: name, exited: make(chan struct{})}, nil
	}
	return nil, ErrNoDebuggableBrowser
}

type debuggable struct {
	name string
	dir  string
	port int
	path string
}

// runningDebuggable lists default browser profiles that contain a
// DevToolsActivePort file (written while remote debugging is on).
func runningDebuggable(skip string) []debuggable {
	var out []debuggable
	skipClean := ""
	if skip != "" {
		skipClean = filepath.Clean(skip)
	}
	for _, d := range UserDataDirs() {
		if skipClean != "" && strings.EqualFold(filepath.Clean(d.Dir), skipClean) {
			continue
		}
		port, path, err := readPortFile(filepath.Join(d.Dir, "DevToolsActivePort"))
		if err != nil {
			continue
		}
		out = append(out, debuggable{name: d.Name, dir: d.Dir, port: port, path: path})
	}
	return out
}

// UserDataDir is a browser's default profile location.
type UserDataDir struct {
	Name string
	Dir  string
}

// UserDataDirs returns the default user-data directories of the supported
// browsers on this OS, in preference order.
func UserDataDirs() []UserDataDir {
	home, _ := os.UserHomeDir()
	var list []UserDataDir
	add := func(name string, parts ...string) {
		list = append(list, UserDataDir{Name: name, Dir: filepath.Join(parts...)})
	}
	switch runtime.GOOS {
	case "windows":
		la := os.Getenv("LOCALAPPDATA")
		if la == "" {
			la = filepath.Join(home, "AppData", "Local")
		}
		add("Chrome", la, "Google", "Chrome", "User Data")
		add("Edge", la, "Microsoft", "Edge", "User Data")
		add("Brave", la, "BraveSoftware", "Brave-Browser", "User Data")
		add("Chrome Beta", la, "Google", "Chrome Beta", "User Data")
		add("Chrome Dev", la, "Google", "Chrome Dev", "User Data")
		add("Chrome Canary", la, "Google", "Chrome SxS", "User Data")
		add("Chromium", la, "Chromium", "User Data")
	case "darwin":
		as := filepath.Join(home, "Library", "Application Support")
		add("Chrome", as, "Google", "Chrome")
		add("Edge", as, "Microsoft Edge")
		add("Brave", as, "BraveSoftware", "Brave-Browser")
		add("Chrome Beta", as, "Google", "Chrome Beta")
		add("Chrome Canary", as, "Google", "Chrome Canary")
		add("Chromium", as, "Chromium")
	default:
		cfg := os.Getenv("XDG_CONFIG_HOME")
		if cfg == "" {
			cfg = filepath.Join(home, ".config")
		}
		add("Chrome", cfg, "google-chrome")
		add("Chromium", cfg, "chromium")
		add("Edge", cfg, "microsoft-edge")
		add("Brave", cfg, "BraveSoftware", "Brave-Browser")
		add("Chrome Beta", cfg, "google-chrome-beta")
		add("Chrome Dev", cfg, "google-chrome-unstable")
	}
	return list
}

func parseHostPort(s string) (string, int, error) {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "http://"), "https://")
	s = strings.TrimSuffix(s, "/")
	if p, err := strconv.Atoi(s); err == nil {
		s = "127.0.0.1:" + strconv.Itoa(p)
	} else if strings.HasPrefix(s, ":") {
		s = "127.0.0.1" + s
	}
	host, ps, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, fmt.Errorf("--attach %q: expected auto, a port, host:port or a ws:// URL", s)
	}
	port, err := strconv.Atoi(ps)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("--attach %q: bad port", s)
	}
	return host, port, nil
}

func requireLoopback(host string) error {
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("--attach: %q is not a loopback address; Devpeek only attaches to browsers on this computer (use an SSH tunnel for remote ones)", host)
}

func portOpen(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
