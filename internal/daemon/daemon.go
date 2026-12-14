// Package daemon runs the long-lived Devpeek process: it owns the browser
// connection, the captured history and the local API.
package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/agentrun"
	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/browser"
	"github.com/dineshanjana/devpeek/internal/capture"
	"github.com/dineshanjana/devpeek/internal/cdp"
	"github.com/dineshanjana/devpeek/internal/client"
	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/history"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/moment"
	"github.com/dineshanjana/devpeek/internal/nextjs"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/sourcemap"
	"github.com/dineshanjana/devpeek/internal/store"
	"github.com/dineshanjana/devpeek/internal/version"
)

// ErrAlreadyRunning is returned when another daemon is alive.
var ErrAlreadyRunning = errors.New("devpeek daemon is already running")

// Options configures a daemon run.
type Options struct {
	OpenURL  string
	Headless bool
	Roots    []string // extra source roots (the folder `devpeek start` ran in)
	// Attach connects to the user's own debug-enabled browser instead of
	// launching one: "auto", a port, host:port or a ws:// URL.
	Attach string
	// AllTabs records every tab of an attached browser, not only local dev
	// pages.
	AllTabs bool
}

// Run blocks until ctx is canceled or a shutdown is requested.
func Run(ctx context.Context, cfg config.Config, opts Options, log *slog.Logger) error {
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		return err
	}
	unlock, err := acquireLock()
	if err != nil {
		return err
	}
	defer unlock()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if opts.Headless {
		cfg.Browser.Headless = true
	}
	st := store.New(store.Limits{
		MaxRequests: cfg.Capture.MaxRequests,
		MaxBytes:    int64(cfg.Capture.MaxMemoryMB) << 20,
		MaxConsole:  cfg.Capture.MaxConsole,
	})
	ctl := &controller{cfg: cfg, st: st, log: log, ctx: ctx, state: "starting", attach: opts.Attach, allTabs: opts.AllTabs}

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return err
	}
	token := hex.EncodeToString(tokenBytes)

	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.API.Port)))
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	started := time.Now()
	patterns, err := redactPatterns(cfg)
	if err != nil {
		return err
	}
	srv := &api.Server{
		St:          st,
		Redactor:    redact.New(redact.Options{Headers: cfg.Redaction.Headers, JSONFields: cfg.Redaction.JSONFields, QueryParams: cfg.Redaction.QueryParams, JWTSummary: cfg.JWTSummaryEnabled(), Patterns: patterns}),
		Resolver:    sourcemap.New(append(append([]string{}, cfg.SourceMaps.Roots...), opts.Roots...)),
		Actions:     nextjs.NewIndex(append(append([]string{}, cfg.SourceMaps.Roots...), opts.Roots...)),
		SnapshotDir: filepath.Join(config.Dir(), "snapshots"),
		Backend:     backend.New(backend.Limits{MaxSpans: cfg.Backend.MaxSpans, MaxLogs: cfg.Backend.MaxLogs}),
		Browser:     ctl,
		Cfg:         cfg,
		Token:       token,
		StartedAt:   started,
		Shutdown:    cancel,
		Log:         log,
	}
	srv.Moments = moment.NewStore(filepath.Join(config.Dir(), "moments"), 50)
	srv.CapsuleDir = filepath.Join(config.Dir(), "capsules")
	if cfg.Agent.PanelEnabled() {
		ctl.panel = srv
		if cfg.Agent.ChatEnabled() && opts.Attach == "" {
			exe, _ := os.Executable()
			startDir := ""
			if len(opts.Roots) > 0 {
				startDir = opts.Roots[0]
			}
			srv.Agent = agentrun.New(agentrun.Options{
				Dir: filepath.Join(config.Dir(), "agent"), Exe: exe, Push: ctl.PanelPush,
				Default: cfg.Agent.Default, Projects: cfg.Agent.Projects, StartDir: startDir,
				BudgetUSD: cfg.Agent.MaxBudgetUSD, Browser: cfg.Agent.Browser.Mode(), Rounds: cfg.Agent.Rounds(), Log: log,
			})
			defer srv.Agent.Close()
		}
	}
	if cfg.History.Enabled {
		dir := config.HistoryDir()
		if removed, err := history.Prune(dir, time.Duration(cfg.History.MaxDays)*24*time.Hour, int64(cfg.History.MaxMB)<<20); err != nil {
			log.Warn("history cleanup", "err", err)
		} else if len(removed) > 0 {
			log.Info("history: removed old sessions", "count", len(removed))
		}
		rec, err := history.Start(ctx, history.Options{Dir: dir, Static: cfg.History.Static, Tool: "devpeek " + version.Version}, st, srv.Redactor, log)
		if err != nil {
			log.Error("history not started", "err", err)
		} else {
			srv.HistorySession = rec.ID()
			defer rec.Close()
			log.Info("history: recording session", "id", rec.ID())
		}
	}
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("api server", "err", err)
			cancel()
		}
	}()

	if cfg.Backend.OTLPPort > 0 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Backend.OTLPPort))
		if oln, err := net.Listen("tcp", addr); err != nil {
			log.Warn("OpenTelemetry receiver not started (port in use?); set backend.otlp_port in config.yaml", "addr", addr, "err", err)
		} else {
			srv.OTLPAddr = "http://" + addr
			otlpSrv := &http.Server{Handler: srv.OTLPHandler(), ReadHeaderTimeout: 10 * time.Second}
			go func() { _ = otlpSrv.Serve(oln) }()
			defer otlpSrv.Close()
			log.Info("OpenTelemetry receiver listening", "addr", srv.OTLPAddr)
		}
	}

	if err := client.WriteInfo(client.Info{PID: os.Getpid(), Port: port, Token: token, Version: version.Version, StartedAt: started}); err != nil {
		return fmt.Errorf("write daemon.json: %w", err)
	}
	defer client.RemoveInfo(os.Getpid())
	log.Info("daemon started", "port", port, "pid", os.Getpid(), "version", version.Version)

	if err := ctl.ensure(ctx); err != nil {
		log.Error("browser start failed", "err", err)
	} else if opts.OpenURL != "" {
		octx, ocancel := context.WithTimeout(ctx, 30*time.Second)
		if _, err := ctl.OpenURL(octx, opts.OpenURL); err != nil {
			log.Error("open url", "url", opts.OpenURL, "err", err)
		}
		ocancel()
	}

	<-ctx.Done()
	log.Info("shutting down")
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	ctl.close(sctx)
	_ = httpSrv.Shutdown(sctx)
	return nil
}

// redactPatterns compiles the custom redaction rules. A broken rule stops
// the daemon: silently skipping it would leak what it was meant to hide.
func redactPatterns(cfg config.Config) ([]redact.Pattern, error) {
	var out []redact.Pattern
	for _, p := range cfg.Redaction.Patterns {
		cp, err := redact.CompilePattern(p.Name, p.Regex)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", config.Path(), err)
		}
		out = append(out, cp)
	}
	return out, nil
}

func acquireLock() (func(), error) {
	path := config.LockFilePath()
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		// Lock exists: is its owner alive?
		if c, cerr := client.New(); cerr == nil {
			if c.Ping(context.Background()) == nil {
				return nil, ErrAlreadyRunning
			}
		}
		// Stale lock: give a concurrently starting daemon a moment, then take over.
		if st, serr := os.Stat(path); serr == nil && time.Since(st.ModTime()) < 10*time.Second && attempt == 0 {
			time.Sleep(2 * time.Second)
			if c, cerr := client.New(); cerr == nil && c.Ping(context.Background()) == nil {
				return nil, ErrAlreadyRunning
			}
		}
		_ = os.Remove(path)
	}
	return nil, errors.New("could not acquire daemon lock")
}

// controller manages the browser connection and reconnects when possible.
// mu guards fields and is only held briefly; startMu serializes slow
// launch/connect work so status queries never block.
type controller struct {
	cfg config.Config
	st  *store.Store
	log *slog.Logger
	ctx context.Context

	startMu sync.Mutex

	mu      sync.Mutex
	inst    *browser.Instance
	conn    *cdp.Conn
	mgr     *capture.Manager
	state   string
	lastErr string
	exe     string
	closing bool

	attach  string // non-empty: attach to the user's browser
	allTabs bool
	panel   capture.PanelHandler // Agent Mode panel (nil = off)
}

func (c *controller) captureOptions() capture.Options {
	if c.attach == "" {
		return capture.Options{Panel: c.panel}
	}
	o := capture.Options{Attached: true}
	if !c.allTabs {
		o.Scope = &capture.Scope{Extra: c.cfg.Browser.LocalHosts}
	}
	return o
}

func (c *controller) Status() api.BrowserStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := api.BrowserStatus{State: c.state, Exe: c.exe, Headless: c.cfg.Browser.Headless && c.attach == "", Error: c.lastErr, Mode: "managed", Scope: "all tabs"}
	if c.attach != "" {
		s.Mode = "attached"
		if !c.allTabs {
			s.Scope = "local dev tabs"
		}
	}
	if c.inst != nil {
		s.Managed = c.inst.Managed
	}
	return s
}

func (c *controller) setState(state, errMsg string) {
	c.mu.Lock()
	c.state, c.lastErr = state, errMsg
	c.mu.Unlock()
}

// ensure starts (or restarts) the browser if it is not connected.
func (c *controller) ensure(ctx context.Context) error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	c.mu.Lock()
	connected := c.state == "connected" && c.mgr != nil
	c.mu.Unlock()
	if connected {
		return nil
	}
	c.setState("starting", "")
	if c.attach != "" {
		c.log.Info("attaching to your browser; if it asks, allow the remote debugging connection", "target", c.attach)
		inst, err := browser.Attach(ctx, browser.AttachOptions{Target: c.attach, SkipProfile: c.cfg.Browser.Profile})
		if err != nil {
			c.setState("disconnected", err.Error())
			return err
		}
		c.mu.Lock()
		c.exe = inst.Exe
		c.mu.Unlock()
		if err := c.connect(ctx, inst); err != nil {
			c.setState("disconnected", err.Error())
			return err
		}
		return nil
	}
	exe, err := browser.Find(c.cfg.Browser.Path)
	if err != nil {
		c.setState("disconnected", err.Error())
		return err
	}
	c.mu.Lock()
	c.exe = exe
	c.mu.Unlock()
	inst, err := browser.Launch(ctx, browser.Options{Path: exe, Profile: c.cfg.Browser.Profile, Headless: c.cfg.Browser.Headless})
	if err != nil {
		c.setState("disconnected", err.Error())
		return err
	}
	if err := c.connect(ctx, inst); err != nil {
		inst.Kill()
		c.setState("disconnected", err.Error())
		return err
	}
	return nil
}

// connect dials the browser and starts a capture manager. Caller holds startMu.
func (c *controller) connect(ctx context.Context, inst *browser.Instance) error {
	timeout := 10 * time.Second
	if c.attach != "" {
		timeout = 60 * time.Second // the browser may ask the user to allow the connection
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := cdp.Dial(dctx, inst.WSURL)
	if err != nil {
		if c.attach != "" {
			return fmt.Errorf("connect to your browser: %w (was the remote debugging prompt declined?)", err)
		}
		return err
	}
	mgr := capture.New(conn, c.st, c.cfg, c.log, c.captureOptions())
	c.mu.Lock()
	c.inst, c.conn, c.mgr = inst, conn, mgr
	c.state, c.lastErr = "connected", ""
	c.mu.Unlock()
	go func() {
		err := mgr.Run(c.ctx)
		c.onDisconnect(inst, conn, err)
	}()
	select {
	case <-mgr.Ready():
	case <-time.After(15 * time.Second):
	}
	c.log.Info("browser connected", "exe", inst.Exe, "port", inst.Port, "managed", inst.Managed)
	return nil
}

func (c *controller) onDisconnect(inst *browser.Instance, conn *cdp.Conn, err error) {
	c.mu.Lock()
	if c.conn != conn {
		c.mu.Unlock()
		return
	}
	c.state, c.mgr, c.conn = "disconnected", nil, nil
	closing := c.closing || c.ctx.Err() != nil
	c.mu.Unlock()
	if closing {
		return
	}
	c.log.Warn("browser disconnected", "err", err)
	select {
	case <-inst.Exited():
		c.setState("disconnected", "browser was closed; run `devpeek open <url>` to start it again")
		return
	default:
	}
	// The browser process is still alive (e.g. a dropped socket): reconnect.
	c.startMu.Lock()
	defer c.startMu.Unlock()
	for attempt := 1; attempt <= 3; attempt++ {
		time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
		if c.ctx.Err() != nil {
			return
		}
		if err := c.connect(c.ctx, inst); err == nil {
			return
		}
	}
	if c.attach != "" {
		c.setState("disconnected", "lost connection to your browser (closed, or remote debugging turned off); run `devpeek stop` then `devpeek start --attach`")
		return
	}
	c.setState("disconnected", "lost connection to the browser")
}

func (c *controller) OpenURL(ctx context.Context, url string) (string, error) {
	if err := c.ensure(ctx); err != nil {
		return "", err
	}
	c.mu.Lock()
	mgr := c.mgr
	c.mu.Unlock()
	if mgr == nil {
		return "", errors.New("browser is not connected")
	}
	return mgr.OpenURL(ctx, url)
}

func (c *controller) manager() *capture.Manager {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mgr
}

// ScreenshotTab takes a screenshot of a tab ("" = the tab with the newest
// request) and keeps it for capsules.
func (c *controller) ScreenshotTab(ctx context.Context, tab, reason string) (model.Screenshot, error) {
	mgr := c.manager()
	if mgr == nil {
		return model.Screenshot{}, errors.New("browser is not connected")
	}
	return mgr.ScreenshotTab(ctx, tab, reason)
}

// MomentScreenshot, ElementBySelector and ActiveTab serve Agent Mode moments.
func (c *controller) MomentScreenshot(ctx context.Context, tab string, outline *moment.Rect) ([]byte, error) {
	mgr := c.manager()
	if mgr == nil {
		return nil, errors.New("browser not connected")
	}
	return mgr.MomentScreenshot(ctx, tab, outline)
}

// ScreenSizes takes phone, tablet and desktop screenshots of a tab.
func (c *controller) ScreenSizes(ctx context.Context, tab string) ([]moment.Image, error) {
	mgr := c.manager()
	if mgr == nil {
		return nil, errors.New("browser not connected")
	}
	return mgr.ScreenSizes(ctx, tab)
}

func (c *controller) ElementBySelector(ctx context.Context, tab, css string) (*moment.Element, error) {
	mgr := c.manager()
	if mgr == nil {
		return nil, errors.New("browser not connected")
	}
	return mgr.ElementBySelector(ctx, tab, css)
}

// PanelPush sends a chat event to a tab's panel.
func (c *controller) PanelPush(tab string, msg any) {
	if mgr := c.manager(); mgr != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mgr.PanelPush(ctx, tab, msg)
	}
}

// BrowserOps gives the agent's browser tools the capture manager.
func (c *controller) BrowserOps() api.BrowserOps {
	if mgr := c.manager(); mgr != nil {
		return mgr
	}
	return nil
}

func (c *controller) ActiveTab() string {
	if mgr := c.manager(); mgr != nil {
		return mgr.ActiveTab()
	}
	return ""
}

// BrowserVersion reports the connected browser's product and user agent.
func (c *controller) BrowserVersion(ctx context.Context) (string, string) {
	if mgr := c.manager(); mgr != nil {
		return mgr.BrowserVersion(ctx)
	}
	return "", ""
}

func (c *controller) close(ctx context.Context) {
	c.mu.Lock()
	c.closing = true
	mgr, inst := c.mgr, c.inst
	c.mu.Unlock()
	if mgr != nil {
		_ = mgr.CloseBrowser(ctx)
	}
	if inst != nil && inst.Managed {
		select {
		case <-inst.Exited():
		case <-time.After(3 * time.Second):
			inst.Kill()
		}
	}
}
