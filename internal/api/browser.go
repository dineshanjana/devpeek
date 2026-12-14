package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/agentrun"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/capsule"
	"github.com/dineshanjana/devpeek/internal/capture"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/store"
)

// Browser control for agents (Agent Mode): the MCP browser tools call
// POST /v1/browser/{op}. Every action passes one gate: browser control must
// be on, the tab must show the app (not another site), the user mustn't be
// using the tab right now, and the user approves in the panel.

// BrowserOps is the browser control the agent tools use. *capture.Manager
// implements it.
type BrowserOps interface {
	BrowserSnapshot(ctx context.Context, tab string, maxChars int) (capture.BrowserPage, error)
	BrowserDescribe(ctx context.Context, tab, ref, css string) (string, bool, error)
	BrowserClick(ctx context.Context, tab, ref, css string) (capture.BrowserTarget, error)
	BrowserType(ctx context.Context, tab, ref, text string, clear, submit bool) (capture.BrowserTarget, error)
	BrowserSelect(ctx context.Context, tab, ref, option string) (string, error)
	BrowserPress(ctx context.Context, tab, key string) error
	BrowserNavigate(ctx context.Context, tab, url string) error
	BrowserCurrentURL(tab string) string
	BrowserScreenshot(ctx context.Context, tab string) ([]byte, error)
	WaitReload(ctx context.Context, tab string, since time.Time, max time.Duration) (string, error)
	Replay(ctx context.Context, tab string, actions []model.Action, allowURL func(string) bool) ([]capture.ReplayStep, error)
	UserBusy(tab string) (string, bool)
	ActiveTab() string
	PanelPush(ctx context.Context, tab string, msg any)
}

// BrowserOpsSource is implemented by the daemon's browser controller.
type BrowserOpsSource interface {
	BrowserOps() BrowserOps // nil while the browser isn't connected
}

// BrowserRequest is the body of POST /v1/browser/{op}.
type BrowserRequest struct {
	Conversation string `json:"conversation,omitempty"` // the panel chat the agent runs in
	Tab          string `json:"tab,omitempty"`          // terminal agents: the tab ("" = the active one)

	Ref      string `json:"ref,omitempty"`
	Text     string `json:"text,omitempty"`
	Clear    *bool  `json:"clear,omitempty"`
	Submit   bool   `json:"submit,omitempty"`
	Option   string `json:"option,omitempty"`
	Key      string `json:"key,omitempty"`
	URL      string `json:"url,omitempty"`
	Reload   bool   `json:"reload,omitempty"`
	Moment   string `json:"moment,omitempty"`
	Steps    int    `json:"steps,omitempty"`
	TimeoutS int    `json:"timeout_s,omitempty"`
	MaxChars int    `json:"max_chars,omitempty"`
	Service  string `json:"service,omitempty"`

	Summary string           `json:"summary,omitempty"`
	Checks  []agentrun.Check `json:"checks,omitempty"`
	Before  string           `json:"before,omitempty"`
	After   string           `json:"after,omitempty"`
}

// BrowserResponse answers a browser call.
type BrowserResponse struct {
	Message  string               `json:"message"`
	Page     *capture.BrowserPage `json:"page,omitempty"`
	Shot     string               `json:"shot,omitempty"`  // screenshot ID (show_result before/after)
	Image    []byte               `json:"image,omitempty"` // JPEG
	Sized    []SizedImage         `json:"sized,omitempty"` // screen-size screenshots
	Steps    []capture.ReplayStep `json:"steps,omitempty"`
	Failed   []string             `json:"failed,omitempty"` // requests that failed meanwhile
	Logs     []string             `json:"logs,omitempty"`
	Redacted []string             `json:"redacted,omitempty"`
}

// SizedImage is a screenshot at one screen size.
type SizedImage struct {
	Label string `json:"label"`
	W     int    `json:"w"`
	H     int    `json:"h"`
	Shot  string `json:"shot"` // screenshot ID (show_result)
	Image []byte `json:"image"`
}

type browserCall struct {
	req    BrowserRequest
	ops    BrowserOps
	tab    string
	agent  string // display name for the banner
	chat   string // conversation ID ("" = terminal agent)
	allow  func(string) bool
	origin string
}

type httpErr struct {
	code int
	msg  string
}

func (e httpErr) Error() string { return e.msg }

func failf(code int, format string, a ...any) error { return httpErr{code, fmt.Sprintf(format, a...)} }

func (s *Server) browserOp(w http.ResponseWriter, r *http.Request) {
	var req BrowserRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	resp, err := s.browser(r.Context(), r.PathValue("op"), req)
	if err != nil {
		code := http.StatusBadRequest
		var he httpErr
		if errors.As(err, &he) {
			code = he.code
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) browser(ctx context.Context, op string, req BrowserRequest) (*BrowserResponse, error) {
	bc, err := s.browserSetup(req)
	if err != nil {
		return nil, err
	}
	switch op {
	case "snapshot":
		p, err := bc.ops.BrowserSnapshot(ctx, bc.tab, req.MaxChars)
		if err != nil {
			return nil, err
		}
		rep := &redact.Report{}
		p.Text = s.Redactor.Text(p.Text, "page", rep)
		p.URL = s.Redactor.URL(p.URL, "page.url", rep)
		return &BrowserResponse{Message: "Refs like [e12] stay valid until the element leaves the page.", Page: &p, Redacted: rep.Paths()}, nil
	case "screenshot":
		img, err := bc.ops.BrowserScreenshot(ctx, bc.tab)
		if err != nil {
			return nil, err
		}
		id := s.shots().add(img)
		return &BrowserResponse{Message: "Screenshot " + id + " (the Devpeek panel is hidden, password fields are covered).", Shot: id, Image: img}, nil
	case "sizes":
		ss, ok := bc.ops.(SizeShooter)
		if !ok {
			return nil, failf(http.StatusNotImplemented, "screen-size screenshots aren't available with this browser")
		}
		s.banner(ctx, bc, "Taking phone, tablet and desktop screenshots", nil)
		imgs, err := ss.ScreenSizes(ctx, bc.tab)
		if err != nil {
			return nil, err
		}
		out := &BrowserResponse{Message: "Screenshots of the page at phone, tablet and desktop sizes, in that order. The page was resized for each, then put back to the window's size."}
		for _, im := range imgs {
			out.Sized = append(out.Sized, SizedImage{Label: im.Label, W: im.W, H: im.H, Shot: s.shots().add(im.Data), Image: im.Data})
		}
		return out, nil
	case "wait-reload":
		return s.browserWaitReload(ctx, bc)
	case "click", "type", "select", "press", "navigate", "replay":
		return s.browserAct(ctx, op, bc)
	case "restart":
		return s.restartBackend(ctx, bc)
	case "result":
		return s.browserResult(ctx, bc)
	}
	return nil, failf(http.StatusNotFound, "unknown browser operation %q", op)
}

// browserSetup finds the tab and the rules for a call.
func (s *Server) browserSetup(req BrowserRequest) (*browserCall, error) {
	mode := s.Cfg.Agent.Browser.Mode()
	if mode == "off" {
		return nil, failf(http.StatusForbidden, "browser control is off (agent.browser.control: off in the Devpeek config)")
	}
	src, _ := s.Browser.(BrowserOpsSource)
	var ops BrowserOps
	if src != nil {
		ops = src.BrowserOps()
	}
	if ops == nil {
		return nil, failf(http.StatusServiceUnavailable, "the browser isn't connected")
	}
	bc := &browserCall{req: req, ops: ops, agent: "The agent"}
	extra := map[string]bool{}
	for _, o := range s.Cfg.Agent.Browser.Origins {
		if n := originOf(o); n != "" {
			extra[n] = true
		}
	}
	if req.Conversation != "" {
		if s.Agent == nil {
			return nil, failf(http.StatusNotFound, "the panel chat is turned off")
		}
		info, ok := s.Agent.Info(req.Conversation)
		if !ok {
			return nil, failf(http.StatusNotFound, "this Devpeek chat has ended")
		}
		bc.tab, bc.agent, bc.chat, bc.origin = info.Tab, info.Agent, info.ID, info.Origin
	} else {
		if !s.Cfg.Agent.Browser.TerminalAgents {
			return nil, failf(http.StatusForbidden, "browser tools for agents outside the Devpeek panel are off (agent.browser.terminal_agents)")
		}
		bc.tab = req.Tab
		if bc.tab == "" {
			bc.tab = ops.ActiveTab()
		}
		if bc.tab == "" {
			return nil, failf(http.StatusNotFound, "no browser tab is recorded yet")
		}
	}
	bc.allow = func(raw string) bool {
		o := originOf(raw)
		if o == "" {
			return false
		}
		if extra[o] || (bc.origin != "" && o == bc.origin) {
			return true
		}
		// Terminal agents: the developer's own servers on this computer.
		return bc.chat == "" && isLoopbackOrigin(o)
	}
	return bc, nil
}

// gate checks an action and asks the user. summary names it for the
// approval card and the banner.
func (s *Server) gate(ctx context.Context, bc *browserCall, summary, detail string, checkPage bool) error {
	if checkPage {
		if cur := bc.ops.BrowserCurrentURL(bc.tab); cur != "" && !bc.allow(cur) {
			return failf(http.StatusForbidden, "the tab shows %s, outside the app (%s); open the app again with browser_navigate first",
				originOrURL(cur), orElse(bc.origin, "an allowed address"))
		}
	}
	if what, busy := bc.ops.UserBusy(bc.tab); busy {
		return failf(http.StatusConflict, "the user is using this tab right now (they clicked %s); wait a moment or ask them before continuing", orElse(what, "something"))
	}
	if s.Cfg.Agent.Browser.Mode() == "allow" {
		return nil
	}
	if bc.chat == "" {
		return failf(http.StatusForbidden, "clicking and typing from an agent outside the Devpeek panel needs agent.browser.control: allow")
	}
	if err := s.Agent.AskBrowser(ctx, bc.chat, summary, detail); err != nil {
		return failf(http.StatusForbidden, "%s", err.Error())
	}
	return nil
}

func (s *Server) banner(ctx context.Context, bc *browserCall, what string, t *capture.BrowserTarget) {
	msg := map[string]any{"type": "control", "agent": bc.agent, "what": what, "active": true}
	if t != nil && (t.X > 0 || t.Y > 0) {
		msg["x"], msg["y"] = t.X, t.Y
	}
	s.ctlMu.Lock()
	if s.ctlLast == nil {
		s.ctlLast = map[string]ctlNote{}
	}
	s.ctlLast[bc.tab] = ctlNote{msg: map[string]any{"type": "control", "agent": bc.agent, "what": what, "active": true}, at: time.Now()}
	s.ctlMu.Unlock()
	bc.ops.PanelPush(ctx, bc.tab, msg)
}

// ctlNote is the latest banner shown in a tab. A page the agent just loaded
// has a fresh panel: it asks for this to keep showing the banner.
type ctlNote struct {
	msg map[string]any
	at  time.Time
}

// ctlFresh is how long after the agent's action a newly loaded page still
// shows the banner.
const ctlFresh = 6 * time.Second

// recentControl returns the tab's banner if the agent acted in it just now.
func (s *Server) recentControl(tab string) map[string]any {
	s.ctlMu.Lock()
	defer s.ctlMu.Unlock()
	if n, ok := s.ctlLast[tab]; ok && time.Since(n.at) < ctlFresh {
		return n.msg
	}
	return nil
}

func (s *Server) browserAct(ctx context.Context, op string, bc *browserCall) (*BrowserResponse, error) {
	req := bc.req
	switch op {
	case "click", "type", "select":
		if strings.TrimSpace(req.Ref) == "" {
			return nil, errors.New("ref is required: take a browser_snapshot and use a ref such as e12")
		}
	}
	var summary, detail string
	var desc string
	var secret bool
	if req.Ref != "" {
		var err error
		if desc, secret, err = bc.ops.BrowserDescribe(ctx, bc.tab, req.Ref, ""); err != nil {
			return nil, err
		}
	}
	var replay []model.Action
	switch op {
	case "click":
		summary = "Click " + desc
	case "type":
		if len([]rune(req.Text)) > 2000 {
			return nil, errors.New("text is too long (2,000 characters at most)")
		}
		if secret {
			summary = "Type into " + desc + " (a hidden field)"
		} else {
			summary = "Type " + quote(clipStr(req.Text, 60)) + " into " + desc
		}
		if req.Submit {
			summary += ", then press Enter"
		}
	case "select":
		summary = "Choose " + quote(req.Option) + " in " + desc
	case "press":
		k := capture.KeyName(req.Key)
		if k == "" {
			return nil, fmt.Errorf("unknown key %q: use Enter, Tab, Escape, Backspace, Delete, the arrow keys, Home, End, PageUp, PageDown or Space", req.Key)
		}
		if k == " " {
			k = "Space"
		}
		summary = "Press " + k
	case "navigate":
		if req.Reload || req.URL == "" {
			summary = "Reload the page"
		} else {
			u, err := s.resolveURL(bc, req.URL)
			if err != nil {
				return nil, err
			}
			req.URL = u
			summary = "Open " + u
		}
	case "replay":
		var err error
		if replay, err = s.replaySteps(bc); err != nil {
			return nil, err
		}
		lines := make([]string, len(replay))
		for i, a := range replay {
			lines[i] = fmt.Sprintf("%d. %s", i+1, capsule.ActionText(a))
		}
		summary = fmt.Sprintf("Repeat your last %d step%s", len(replay), plural(len(replay)))
		rep := &redact.Report{}
		detail = s.Redactor.Text(strings.Join(lines, "\n"), "steps", rep)
	}
	if err := s.gate(ctx, bc, summary, detail, op != "navigate"); err != nil {
		return nil, err
	}

	start := time.Now()
	resp := &BrowserResponse{}
	var t capture.BrowserTarget
	var err error
	s.banner(ctx, bc, summary, nil)
	switch op {
	case "click":
		t, err = bc.ops.BrowserClick(ctx, bc.tab, req.Ref, "")
		resp.Message = "Clicked " + t.Desc + "."
	case "type":
		clear := req.Clear == nil || *req.Clear
		t, err = bc.ops.BrowserType(ctx, bc.tab, req.Ref, req.Text, clear, req.Submit)
		resp.Message = "Typed into " + t.Desc + "."
	case "select":
		var chosen string
		chosen, err = bc.ops.BrowserSelect(ctx, bc.tab, req.Ref, req.Option)
		resp.Message = "Chose " + quote(chosen) + " in " + desc + "."
	case "press":
		err = bc.ops.BrowserPress(ctx, bc.tab, req.Key)
		resp.Message = "Pressed " + strings.TrimPrefix(summary, "Press ") + "."
	case "navigate":
		u := req.URL
		if req.Reload {
			u = ""
		}
		err = bc.ops.BrowserNavigate(ctx, bc.tab, u)
		resp.Message = "Loaded " + bc.ops.BrowserCurrentURL(bc.tab) + "."
	case "replay":
		resp.Steps, err = bc.ops.Replay(ctx, bc.tab, replay, bc.allow)
		resp.Message = fmt.Sprintf("Repeated %d step%s.", len(resp.Steps), plural(len(resp.Steps)))
	}
	if err != nil {
		return nil, err
	}
	if t.X > 0 || t.Y > 0 {
		s.banner(ctx, bc, summary, &t)
	} else if op == "navigate" || op == "replay" {
		s.banner(ctx, bc, summary, nil) // the page was reloaded: show it on the new panel
	}
	if cur := bc.ops.BrowserCurrentURL(bc.tab); cur != "" && !bc.allow(cur) {
		resp.Message += " The tab now shows " + originOrURL(cur) + ", outside the app: further actions are refused until you navigate back."
	}
	resp.Failed = s.failedSince(bc.tab, start)
	if len(resp.Failed) > 0 {
		resp.Message += " Requests that failed meanwhile are listed; get_request_details has the details."
	}
	return resp, nil
}

// resolveURL makes a URL absolute against the tab's page and checks that
// the agent may open it.
func (s *Server) resolveURL(bc *browserCall, raw string) (string, error) {
	base, _ := url.Parse(bc.ops.BrowserCurrentURL(bc.tab))
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid URL %q", raw)
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", failf(http.StatusForbidden, "only http and https addresses can be opened")
	}
	if !bc.allow(u.String()) {
		return "", failf(http.StatusForbidden, "%s is outside the app (%s); add it to agent.browser.origins to allow it",
			originOf(u.String()), orElse(bc.origin, "no app address yet"))
	}
	return u.String(), nil
}

// replaySteps picks the user's recorded steps to repeat: the newest ones,
// or the ones before a moment.
func (s *Server) replaySteps(bc *browserCall) ([]model.Action, error) {
	n := bc.req.Steps
	if n <= 0 {
		n = 6
	}
	if n > 20 {
		n = 20
	}
	until := time.Time{}
	if id := strings.TrimSpace(bc.req.Moment); id != "" && s.Moments != nil {
		m, ok := s.Moments.Get(id)
		if !ok {
			return nil, fmt.Errorf("no moment %s", id)
		}
		until = m.Time
	}
	var mine []model.Action
	for _, a := range s.St.Actions(time.Time{}, bc.tab, 400) {
		if a.By == "agent" || (!until.IsZero() && a.Time.After(until)) {
			continue
		}
		mine = append(mine, a)
	}
	if len(mine) > n {
		mine = mine[len(mine)-n:]
	}
	if len(mine) == 0 {
		return nil, errors.New("there are no recorded user steps in this tab to repeat; use the other browser tools")
	}
	return mine, nil
}

// failedSince lists requests in the tab that failed after t.
func (s *Server) failedSince(tab string, t time.Time) []string {
	items, _ := s.St.Query(store.Filter{Tab: tab, Since: t, OnlyErrors: true, Limit: 10})
	var out []string
	rep := &redact.Report{}
	for _, r := range items {
		u := s.Redactor.URL(r.URL, "url", rep)
		if p, err := url.Parse(u); err == nil {
			u = p.Path
		}
		st := fmt.Sprint(r.Status)
		if r.Status == 0 {
			st = "failed"
			if r.Failure != nil {
				st = orElse(r.Failure.ErrorText, st)
			}
		}
		out = append(out, fmt.Sprintf("#%d %s %s → %s", r.ID, r.Method, u, st))
	}
	return out
}

func (s *Server) browserWaitReload(ctx context.Context, bc *browserCall) (*BrowserResponse, error) {
	max := time.Duration(bc.req.TimeoutS) * time.Second
	if max <= 0 {
		max = 30 * time.Second
	}
	if max > 90*time.Second {
		max = 90 * time.Second
	}
	since := time.Now().Add(-2 * time.Second)
	if bc.chat != "" {
		if t, _ := s.Agent.LastEdit(bc.chat); !t.IsZero() && time.Since(t) < 5*time.Minute {
			since = t
		}
	}
	what, err := bc.ops.WaitReload(ctx, bc.tab, since, max)
	if err != nil {
		return nil, err
	}
	if what == "" {
		return &BrowserResponse{Message: fmt.Sprintf("No reload seen in %s. If the dev server doesn't reload by itself, call browser_navigate with reload: true; "+
			"backend code under devpeek run needs restart_backend first.", max)}, nil
	}
	resp := &BrowserResponse{Message: "Done: " + what + "."}
	resp.Failed = s.failedSince(bc.tab, since)
	return resp, nil
}

func (s *Server) browserResult(ctx context.Context, bc *browserCall) (*BrowserResponse, error) {
	if bc.chat == "" {
		return nil, errors.New("show_result only works in the Devpeek panel chat")
	}
	req := bc.req
	if strings.TrimSpace(req.Summary) == "" {
		return nil, errors.New("summary is required")
	}
	shots := s.shots()
	after := req.After
	if after == "" {
		if img, err := bc.ops.BrowserScreenshot(ctx, bc.tab); err == nil {
			after = shots.add(img)
		}
	} else if !shots.has(after) {
		return nil, fmt.Errorf("no screenshot %s", after)
	}
	before := req.Before
	if before == "" {
		if _, file := s.Agent.LastEdit(bc.chat); file != "" {
			if b, err := os.ReadFile(file); err == nil {
				before = shots.add(b)
			}
		}
	} else if !shots.has(before) {
		return nil, fmt.Errorf("no screenshot %s", before)
	}
	rep := &redact.Report{}
	checks := append([]agentrun.Check(nil), req.Checks...)
	for i := range checks {
		checks[i].Check = s.Redactor.Text(checks[i].Check, "check", rep)
		checks[i].Detail = s.Redactor.Text(checks[i].Detail, "check", rep)
	}
	err := s.Agent.ShowResult(bc.chat, agentrun.Result{Summary: s.Redactor.Text(req.Summary, "summary", rep), Checks: checks, Before: before, After: after})
	if err != nil {
		return nil, err
	}
	return &BrowserResponse{Message: "The result is shown in the Devpeek panel."}, nil
}

// ---- screenshots for result cards ----

type shotStore struct {
	mu    sync.Mutex
	m     map[string][]byte
	order []string
}

const maxShots = 40

func (s *Server) shots() *shotStore {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	if s.shotStore == nil {
		s.shotStore = &shotStore{m: map[string][]byte{}}
	}
	return s.shotStore
}

func (st *shotStore) add(img []byte) string {
	id := "s_" + randomHex(5)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.m[id] = img
	st.order = append(st.order, id)
	if len(st.order) > maxShots {
		delete(st.m, st.order[0])
		st.order = st.order[1:]
	}
	return id
}

func (st *shotStore) has(id string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	_, ok := st.m[id]
	return ok
}

func (st *shotStore) get(id string) []byte {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.m[id]
}

// ShotDataURL returns a kept screenshot as a data: URL, for the panel.
func (s *Server) ShotDataURL(id string) (string, error) {
	b := s.shots().get(id)
	if b == nil {
		return "", errors.New("that screenshot is no longer kept")
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(b), nil
}

// ---- restarting `devpeek run` services ----

// runInst is one `devpeek run` process waiting for commands.
type runInst struct {
	id, service, command string
	seen                 time.Time
	ch                   chan string // restart IDs
}

type runControl struct {
	mu    sync.Mutex
	insts map[string]*runInst
	acks  map[string]chan string // restart ID -> error ("" = ok)
}

func (s *Server) runs() *runControl {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	if s.runCtl == nil {
		s.runCtl = &runControl{insts: map[string]*runInst{}, acks: map[string]chan string{}}
	}
	return s.runCtl
}

// RunControlResponse tells a `devpeek run` process what to do.
type RunControlResponse struct {
	Restart string `json:"restart,omitempty"` // restart ID
}

// RunAck is a `devpeek run` process's answer to a restart.
type RunAck struct {
	Instance string `json:"instance"`
	Restart  string `json:"restart"`
	Error    string `json:"error,omitempty"`
}

const runPoll = 25 * time.Second

// runControlPoll is the long poll `devpeek run` keeps open.
func (s *Server) runControlPoll(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, service := q.Get("instance"), q.Get("service")
	if id == "" || service == "" || len(id) > 64 || len(service) > 100 {
		writeErr(w, http.StatusBadRequest, "instance and service are required")
		return
	}
	rc := s.runs()
	rc.mu.Lock()
	in := rc.insts[id]
	if in == nil {
		in = &runInst{id: id, service: service, ch: make(chan string, 1)}
		rc.insts[id] = in
	}
	in.service, in.command, in.seen = service, clipStr(q.Get("command"), 300), time.Now()
	for k, x := range rc.insts {
		if time.Since(x.seen) > 2*runPoll {
			delete(rc.insts, k)
		}
	}
	rc.mu.Unlock()
	t := time.NewTimer(runPoll)
	defer t.Stop()
	select {
	case rid := <-in.ch:
		writeJSON(w, http.StatusOK, RunControlResponse{Restart: rid})
	case <-t.C:
		writeJSON(w, http.StatusOK, RunControlResponse{})
	case <-r.Context().Done():
	}
	rc.mu.Lock()
	in.seen = time.Now()
	rc.mu.Unlock()
}

func (s *Server) runControlAck(w http.ResponseWriter, r *http.Request) {
	var a RunAck
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&a); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	rc := s.runs()
	rc.mu.Lock()
	ch := rc.acks[a.Restart]
	rc.mu.Unlock()
	if ch != nil {
		select {
		case ch <- a.Error:
		default:
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) restartBackend(ctx context.Context, bc *browserCall) (*BrowserResponse, error) {
	if bc.chat == "" {
		return nil, errors.New("restart_backend only works in the Devpeek panel chat; ask the user to restart the backend")
	}
	rc := s.runs()
	rc.mu.Lock()
	var live []*runInst
	for _, in := range rc.insts {
		if time.Since(in.seen) < 2*runPoll {
			live = append(live, in)
		}
	}
	rc.mu.Unlock()
	var in *runInst
	var names []string
	for _, x := range live {
		names = append(names, x.service)
		if x.service == bc.req.Service || (bc.req.Service == "" && len(live) == 1) {
			in = x
		}
	}
	if in == nil {
		if len(live) == 0 {
			return nil, errors.New("no backend runs under `devpeek run`, so Devpeek can't restart it; ask the user to restart it")
		}
		return nil, fmt.Errorf("say which service to restart: %s", strings.Join(names, ", "))
	}
	if err := s.Agent.AskRestart(ctx, bc.chat, in.service, in.command); err != nil {
		return nil, failf(http.StatusForbidden, "%s", err.Error())
	}
	rid := "r_" + randomHex(5)
	ack := make(chan string, 1)
	rc.mu.Lock()
	rc.acks[rid] = ack
	rc.mu.Unlock()
	defer func() { rc.mu.Lock(); delete(rc.acks, rid); rc.mu.Unlock() }()
	select {
	case in.ch <- rid:
	default:
		return nil, errors.New("a restart of that service is already on its way")
	}
	start := time.Now()
	select {
	case e := <-ack:
		if e != "" {
			return nil, fmt.Errorf("the restart failed: %s", e)
		}
	case <-time.After(2 * time.Minute):
		return nil, errors.New("the service didn't confirm the restart within 2 minutes")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	resp := &BrowserResponse{Message: fmt.Sprintf("Restarted %q (%s). Wait until it's listening, then reload the page with browser_navigate.", in.service, in.command)}
	if s.Backend != nil {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			logs, _ := s.Backend.Logs(backend.LogFilter{Service: in.service, Since: start, Limit: 10})
			var lines []string
			for _, l := range logs {
				if strings.HasPrefix(l.Message, "devpeek run:") {
					continue
				}
				rep := &redact.Report{}
				lines = append(lines, clipStr(s.Redactor.Text(l.Message, "log", rep), 200))
			}
			if len(lines) > 0 {
				resp.Logs = lines
				resp.Message = fmt.Sprintf("Restarted %q; its first output is below. Reload the page with browser_navigate when it's listening.", in.service)
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	return resp, nil
}

// ---- helpers ----

func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

func originOrURL(raw string) string {
	if o := originOf(raw); o != "" {
		return o
	}
	return clipStr(raw, 80)
}

func isLoopbackOrigin(o string) bool {
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost")
}

func orElse(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func quote(s string) string { return `"` + s + `"` }

func clipStr(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
