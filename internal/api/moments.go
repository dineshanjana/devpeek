package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dineshanjana/devpeek/internal/capsule"
	"github.com/dineshanjana/devpeek/internal/capture"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/moment"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/store"
)

// MomentBrowser is implemented by browsers that can build moments.
type MomentBrowser interface {
	MomentScreenshot(ctx context.Context, tab string, outline *moment.Rect) ([]byte, error)
	ElementBySelector(ctx context.Context, tab, css string) (*moment.Element, error)
	ActiveTab() string
}

const (
	momentWindow      = 2 * time.Minute // how far back failures and console errors go
	momentMaxRequests = 8
	momentMaxConsole  = 10
	momentMaxActions  = 10
	momentPendingAge  = 30 * time.Minute // older undelivered moments aren't announced
)

// momentShots remembers that the user included a screenshot once (the
// "ask" setting): later moments include one by default.
var momentShots atomic.Bool

// MomentRequest is the body of POST /v1/moments.
type MomentRequest struct {
	Note        string `json:"note,omitempty"`
	Tab         string `json:"tab,omitempty"`
	Element     string `json:"element,omitempty"` // CSS selector
	Screenshot  bool   `json:"screenshot"`
	Destination string `json:"destination,omitempty"` // terminal: queue for the terminal agent
}

// MomentResponse is one moment with its Markdown summary.
type MomentResponse struct {
	Moment   moment.Moment `json:"moment"`
	Markdown string        `json:"markdown"`
}

type momentInput struct {
	Tab        string
	Note       string
	Element    *moment.Element
	Attach     *moment.Attach // drawing and recording from the panel (Element comes from here too)
	Screenshot bool
	Sizes      bool // phone, tablet and desktop screenshots
	Exclude    []string
	Source     string
	Dest       string
}

func (s *Server) momentsEnabled() bool { return s.Moments != nil }

// buildMoment collects a moment for a tab.
func (s *Server) buildMoment(ctx context.Context, in momentInput) (*moment.Moment, []byte, error) {
	now := time.Now()
	mb, _ := s.Browser.(MomentBrowser)
	if in.Tab == "" && mb != nil {
		in.Tab = mb.ActiveTab()
	}
	if in.Element == nil {
		in.Element = in.Attach.El()
	}
	shotsAllowed := s.Cfg.Agent.ScreenshotMode() != "never"
	excluded := func(part string) bool { return slices.Contains(in.Exclude, part) }
	rep := &redact.Report{}
	m := &moment.Moment{
		ID: moment.NewID(), Time: now, Source: in.Source, Destination: in.Dest, TabID: in.Tab,
		Note: clipText(in.Note, 4000), Untrusted: true,
		Requests: []moment.Request{}, Console: []moment.Console{}, Actions: []model.Action{},
	}
	for _, part := range in.Exclude {
		switch part {
		case "element", "requests", "console", "actions", "drawing", "recording":
			m.Omitted = append(m.Omitted, part)
		}
	}
	if t, ok := s.St.Tab(in.Tab); ok {
		m.URL = s.Redactor.URL(t.URL, "page.url", rep)
		m.Title = s.Redactor.Text(t.Title, "page.title", rep)
	}
	if in.Element != nil && !excluded("element") {
		el := *in.Element
		if el.Component != nil {
			c := *el.Component
			el.Component = &c
		}
		s.redactElement(&el, rep)
		m.Element = &el
		m.Viewport = el.Viewport
		if m.URL == "" {
			m.URL = el.URL
		}
		if m.Title == "" {
			m.Title = el.Title
		}
	}
	since := now.Add(-momentWindow)
	if !excluded("requests") {
		m.Requests = s.momentRequests(ctx, in.Tab, since, m.Element, rep)
	}
	if !excluded("console") {
		entries, _ := s.St.Console(since, in.Tab, 200)
		for _, e := range entries {
			if e.Level != "error" && e.Level != "warning" {
				continue
			}
			e = s.Redactor.Console(e, rep)
			c := moment.Console{Time: e.Time, Level: e.Level, Text: clipText(e.Text, 600)}
			if f := firstOwnFrame(e.Stack); f != nil {
				c.Location = FormatFrame(f)
			} else if e.URL != "" {
				c.Location = fmt.Sprintf("%s:%d", e.URL, e.Line)
			}
			m.Console = append(m.Console, c)
		}
		if n := len(m.Console); n > momentMaxConsole {
			m.Console = m.Console[n-momentMaxConsole:]
		}
	}
	rec := in.Attach.Rec()
	if rec != nil && !excluded("recording") {
		m.Recording = s.recordedTimeline(m, in.Tab, rec, shotsAllowed, rep)
	} else if !excluded("actions") {
		acts := s.St.Actions(now.Add(-10*time.Minute), in.Tab, 0)
		if n := len(acts); n > momentMaxActions {
			acts = acts[n-momentMaxActions:]
		}
		for _, a := range acts {
			a.Target = s.Redactor.Text(a.Target, "action.target", rep)
			a.Detail = s.Redactor.Text(a.Detail, "action.detail", rep)
			a.URL = s.Redactor.URL(a.URL, "action.url", rep)
			m.Actions = append(m.Actions, a)
		}
	}
	var shot []byte
	if d := in.Attach.Draw(); d != nil && !excluded("drawing") {
		shot = s.addDrawing(m, d, shotsAllowed, rep)
	} else if in.Screenshot && mb != nil {
		var outline *moment.Rect
		if in.Element != nil && !excluded("element") {
			r := in.Element.Rect
			outline = &r
		}
		sc, cancel := context.WithTimeout(ctx, 10*time.Second)
		b, err := mb.MomentScreenshot(sc, in.Tab, outline)
		cancel()
		if err != nil {
			s.Log.Debug("moment screenshot", "err", err)
		} else {
			shot = b
		}
	}
	if in.Sizes && shotsAllowed {
		if err := s.addSizes(ctx, m, in.Tab); err != nil {
			return nil, nil, fmt.Errorf("screen sizes: %w", err)
		}
	}
	m.Redacted = nonNil(rep.Paths())
	return m, shot, nil
}

// momentRequests picks the requests worth attaching: failures in the window,
// requests sent from the picked component's files, and otherwise the most
// recent API calls.
func (s *Server) momentRequests(ctx context.Context, tab string, since time.Time, el *moment.Element, rep *redact.Report) []moment.Request {
	recs := s.St.All(store.Filter{Since: since, Tab: tab})
	files := componentFiles(el)
	type pick struct {
		rec model.Request
		why string
	}
	var failed, fed, recent []pick
	checked := 0
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		if !r.State.Terminal() {
			continue
		}
		switch r.ResourceType {
		case "fetch", "xhr", "document", "websocket", "eventsource":
		default:
			continue
		}
		if r.IsError() && !r.IsCanceled() {
			failed = append(failed, pick{r, "failed"})
			continue
		}
		if r.ResourceType != "fetch" && r.ResourceType != "xhr" {
			continue
		}
		if len(files) > 0 && checked < 30 && r.Initiator != nil && len(r.Initiator.Stack) > 0 {
			checked++
			in := r.Initiator
			if !in.Resolved {
				rc, cancel := context.WithTimeout(ctx, 3*time.Second)
				in = s.Resolver.Resolve(rc, r.Initiator)
				cancel()
			}
			if stackTouches(in.Stack, files) {
				fed = append(fed, pick{r, "fed the picked element (sent from its component's code)"})
				continue
			}
		}
		if len(recent) < 3 {
			recent = append(recent, pick{r, "recent"})
		}
	}
	all := append(append([]pick{}, failed...), fed...)
	if len(fed) == 0 && len(all) < 3 {
		all = append(all, recent...)
	}
	if len(all) > momentMaxRequests {
		all = all[:momentMaxRequests]
	}
	slices.SortFunc(all, func(a, b pick) int { return a.rec.StartedAt.Compare(b.rec.StartedAt) })
	out := make([]moment.Request, 0, len(all))
	for _, p := range all {
		rec := p.rec
		r := moment.Request{
			ID: rec.ID, Method: rec.Method, URL: s.Redactor.URL(rec.URL, fmt.Sprintf("requests[%d].url", rec.ID), rep),
			Status: rec.Status, DurationMS: rec.DurationMs, Time: rec.StartedAt, Why: p.why,
		}
		if rec.Failure != nil && rec.Status == 0 {
			r.Error = rec.Failure.ErrorText
			if rec.Failure.CORSError != "" {
				r.Error = "CORS: " + rec.Failure.CORSError
			} else if rec.Failure.BlockedReason != "" {
				r.Error = "blocked: " + rec.Failure.BlockedReason
			}
		}
		if rec.Initiator != nil && rec.Initiator.SentBy != nil {
			if d, ok := s.Detail(ctx, rec.ID, DetailOptions{Source: true}); ok {
				r.SentBy = s.shortLocation(d.SentBy)
			}
		}
		if s.backendEnabled() {
			r.Backend = s.BackendSummary(&rec, false, false, rep)
		}
		out = append(out, r)
	}
	return out
}

// componentFiles are the base names (without extension) of the files of the
// picked component and its parents.
func componentFiles(el *moment.Element) map[string]bool {
	if el == nil || el.Component == nil {
		return nil
	}
	out := map[string]bool{}
	add := func(f string) {
		if f == "" {
			return
		}
		base := filepath.Base(filepath.FromSlash(strings.ReplaceAll(f, `\`, "/")))
		base = strings.TrimSuffix(base, filepath.Ext(base))
		if base != "" && base != "index" {
			out[strings.ToLower(base)] = true
		}
	}
	add(el.Component.File)
	for _, p := range el.Component.Parents {
		add(p.File)
	}
	return out
}

func stackTouches(stack []model.StackFrame, files map[string]bool) bool {
	for _, f := range stack {
		if f.Library {
			continue
		}
		file, _ := f.Location()
		base := filepath.Base(filepath.FromSlash(strings.ReplaceAll(file, `\`, "/")))
		if i := strings.IndexAny(base, "?#"); i >= 0 {
			base = base[:i]
		}
		base = strings.TrimSuffix(base, filepath.Ext(base))
		if files[strings.ToLower(base)] {
			return true
		}
	}
	return false
}

func firstOwnFrame(stack []model.StackFrame) *model.StackFrame {
	for i := range stack {
		if !stack[i].Library {
			return &stack[i]
		}
	}
	return nil
}

func (s *Server) redactElement(el *moment.Element, rep *redact.Report) {
	el.Text = s.Redactor.Text(el.Text, "element.text", rep)
	el.HTML = s.Redactor.Text(el.HTML, "element.html", rep)
	el.Name = s.Redactor.Text(el.Name, "element.name", rep)
	el.Title = s.Redactor.Text(el.Title, "element.title", rep)
	el.URL = s.Redactor.URL(el.URL, "element.url", rep)
	if c := el.Component; c != nil && c.Props != "" {
		b := s.Redactor.Body(model.Body{State: model.BodyCaptured, Text: c.Props}, "element.component.props", rep)
		c.Props = s.Redactor.Text(b.Text, "element.component.props", rep)
	}
}

// ---- source locations ----

// ResolveElement turns the component's file into a project path and, for
// React 19, finds the render location in the stack through source maps.
func (s *Server) ResolveElement(ctx context.Context, el *moment.Element) {
	c := el.Component
	if c == nil {
		return
	}
	if c.File != "" {
		c.File = s.projectPath(c.File)
	} else if c.Stack != "" {
		frames := parseStack(c.Stack)
		rc, cancel := context.WithTimeout(ctx, 5*time.Second)
		frames = s.Resolver.ResolveFrames(rc, frames)
		cancel()
		for _, f := range frames {
			if f.Library || isReactInternal(f) {
				continue
			}
			file, line := f.Location()
			c.File, c.Line = s.projectPath(file), line
			if f.SourceFile != "" {
				c.Column = f.SourceColumn
			} else {
				c.Column = f.Column
			}
			c.Likely = true
			break
		}
	}
	c.Stack = ""
	for i := range c.Parents {
		if c.Parents[i].File != "" {
			c.Parents[i].File = s.projectPath(c.Parents[i].File)
		}
	}
}

func isReactInternal(f model.StackFrame) bool {
	u := strings.ToLower(f.URL)
	return strings.Contains(u, "react") && (strings.Contains(u, "jsx") || strings.Contains(u, "react-dom")) ||
		strings.Contains(f.Function, "react-stack")
}

var stackLineRe = regexp.MustCompile(`^\s*at (?:(.*?) \()?(.+?):(\d+):(\d+)\)?\s*$`)

// parseStack reads V8 stack lines ("at Name (url:line:col)").
func parseStack(s string) []model.StackFrame {
	var out []model.StackFrame
	for _, line := range strings.Split(s, "\n") {
		m := stackLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ln, _ := strconv.Atoi(m[3])
		col, _ := strconv.Atoi(m[4])
		out = append(out, model.StackFrame{Function: m[1], URL: m[2], Line: ln, Column: col})
		if len(out) >= 30 {
			break
		}
	}
	return out
}

// projectPath maps a bundler or absolute path to the project file, shown
// relative to the folder Devpeek was started in when it lies inside it.
func (s *Server) projectPath(p string) string {
	if p == "" {
		return ""
	}
	local := s.Resolver.LocalPath(p)
	if filepath.IsAbs(local) {
		if _, err := os.Stat(local); err == nil {
			return s.Resolver.Rel(local)
		}
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(local)
}

// shortLocation shortens "C:\work\app\src\x.ts:12 (fn)" to "src/x.ts:12 (fn)".
func (s *Server) shortLocation(loc string) string {
	if loc == "" {
		return ""
	}
	path, rest := loc, ""
	if i := strings.Index(loc, " ("); i > 0 {
		path, rest = loc[:i], loc[i:]
	}
	file, line := path, ""
	if i := strings.LastIndexByte(path, ':'); i > 1 {
		if _, err := strconv.Atoi(path[i+1:]); err == nil {
			file, line = path[:i], path[i:]
		}
	}
	if filepath.IsAbs(file) {
		file = s.Resolver.Rel(file)
	}
	return file + line + rest
}

// ---- panel ----

type panelPreview struct {
	URL          string         `json:"url"`
	Element      *panelElement  `json:"element"`
	Failed       []panelRequest `json:"failed"`
	FailedTotal  int            `json:"failed_total"`
	Console      panelConsole   `json:"console"`
	Actions      int            `json:"actions"`
	ActionsLast  string         `json:"actions_detail"`
	Screenshots  string         `json:"screenshots"`
	ScreenshotOn bool           `json:"screenshot_on"`
	Drawing      *panelDrawing  `json:"drawing,omitempty"`
	Recording    *panelRec      `json:"recording,omitempty"`
	Sizes        bool           `json:"sizes"` // screen-size screenshots are available
}

type panelDrawing struct {
	Marks int      `json:"marks"`
	Lines []string `json:"lines"`
}

type panelRec struct {
	Line string `json:"line"`
}

type panelElement struct {
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

type panelRequest struct {
	ID   uint64 `json:"id"`
	Line string `json:"line"`
}

type panelConsole struct {
	Count  int    `json:"count"`
	Newest string `json:"newest"`
}

// PanelOpen builds the composer preview: what a moment would carry now.
func (s *Server) PanelOpen(ctx context.Context, tab string, att *moment.Attach) (any, error) {
	rep := &redact.Report{}
	el := att.El()
	p := panelPreview{Failed: []panelRequest{}, Screenshots: s.Cfg.Agent.ScreenshotMode()}
	p.ScreenshotOn = p.Screenshots == "always" || (p.Screenshots == "ask" && momentShots.Load())
	_, p.Sizes = s.Browser.(SizeShooter)
	p.Sizes = p.Sizes && p.Screenshots != "never"
	if d := att.Draw(); d != nil {
		p.Drawing = &panelDrawing{Marks: len(d.Marks), Lines: s.markLines(d.Marks, rep)}
	}
	if r := att.Rec(); r != nil {
		p.Recording = &panelRec{Line: recordingLine(s.recSteps(tab, r), int(r.End.Sub(r.Start).Round(time.Second)/time.Second), len(r.Shots), len(r.Notes))}
	}
	if t, ok := s.St.Tab(tab); ok {
		p.URL = s.Redactor.URL(t.URL, "page.url", rep)
	}
	if el != nil {
		p.Element = elementChip(el, s, rep)
	}
	since := time.Now().Add(-momentWindow)
	recs := s.St.All(store.Filter{Since: since, Tab: tab, OnlyErrors: true})
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		if r.IsCanceled() || !r.State.Terminal() {
			continue
		}
		switch r.ResourceType {
		case "fetch", "xhr", "document", "websocket", "eventsource":
		default:
			continue
		}
		p.FailedTotal++
		if len(p.Failed) < 3 {
			line := r.Method + " " + clipText(s.Redactor.URL(r.Path, "path", rep), 70)
			if r.Status > 0 {
				line += " → " + strconv.Itoa(r.Status)
			} else {
				line += " → failed"
			}
			p.Failed = append(p.Failed, panelRequest{ID: r.ID, Line: line})
		}
	}
	entries, _ := s.St.Console(since, tab, 200)
	for _, e := range entries {
		if e.Level == "error" {
			p.Console.Count++
			p.Console.Newest = clipText(s.Redactor.Text(e.Text, "console", rep), 120)
		}
	}
	acts := s.St.Actions(time.Now().Add(-10*time.Minute), tab, 0)
	p.Actions = min(len(acts), momentMaxActions)
	if n := len(acts); n > 0 {
		a := acts[n-1]
		p.ActionsLast = "last: " + clipText(s.Redactor.Text(capsule.ActionText(a), "action", rep), 80)
	}
	return p, nil
}

func elementChip(el *moment.Element, s *Server, rep *redact.Report) *panelElement {
	label := "<" + el.Tag
	if el.ID != "" {
		label += "#" + el.ID
	} else if len(el.Classes) > 0 {
		label += "." + strings.Join(el.Classes[:min(2, len(el.Classes))], ".")
	}
	label += ">"
	if t := s.Redactor.Text(el.Text, "element.text", rep); t != "" {
		label += " \"" + clipText(t, 50) + "\""
	}
	detail := "No component info: needs a development build of React, Vue or Svelte"
	if c := el.Component; c != nil {
		var parts []string
		if c.Name != "" {
			parts = append(parts, c.Name)
		}
		if loc := c.Location(); loc != "" {
			if c.Likely {
				loc += " (likely)"
			}
			parts = append(parts, loc)
		}
		parts = append(parts, map[string]string{"react": "React", "vue": "Vue", "svelte": "Svelte"}[c.Framework])
		detail = strings.Join(parts, " · ")
	}
	return &panelElement{Label: label, Detail: detail}
}

// PanelSend builds a moment from the panel and delivers it.
func (s *Server) PanelSend(ctx context.Context, tab string, in capture.PanelSend) (any, error) {
	if !s.momentsEnabled() {
		return nil, errors.New("moments are turned off")
	}
	dest := in.Dest
	if dest != moment.ToTerminal && dest != moment.ToReport {
		return nil, fmt.Errorf("unknown destination %q", dest)
	}
	mode := s.Cfg.Agent.ScreenshotMode()
	shot := in.Screenshot && mode != "never"
	if dest == moment.ToReport && strings.TrimSpace(in.Note) == "" && in.Attach.El() == nil {
		in.Note = "Bug report from the Devpeek panel"
	}
	m, img, err := s.buildMoment(ctx, momentInput{
		Tab: tab, Note: in.Note, Attach: in.Attach, Screenshot: shot && dest == moment.ToTerminal,
		Sizes: in.Sizes && dest == moment.ToTerminal, Exclude: in.Exclude, Source: "panel", Dest: dest,
	})
	if err != nil {
		return nil, err
	}
	if shot {
		momentShots.Store(true)
	}
	out := map[string]any{"dest": dest}
	if dest == moment.ToReport {
		path, md, err := s.momentReport(ctx, tab, m, shot)
		if err != nil {
			return nil, err
		}
		m.Capsule = path
		out["path"], out["markdown"] = path, md
	}
	if _, err := s.Moments.Add(m, img); err != nil {
		return nil, err
	}
	out["id"] = m.ID
	out["prompt"] = momentPrompt(*m)
	return out, nil
}

// momentPrompt is what the user pastes into an agent without the hook.
func momentPrompt(m moment.Moment) string {
	p := "Look at my Devpeek browser moment " + m.ID + " (call the devpeek MCP tool get_moment with id " + m.ID + ")"
	if note := strings.TrimSpace(m.Note); note != "" {
		p += ": " + strings.Join(strings.Fields(clipText(note, 300)), " ")
	}
	return p
}

// momentReport saves a bug-report capsule for the moment.
func (s *Server) momentReport(ctx context.Context, tab string, m *moment.Moment, shot bool) (string, string, error) {
	note := m.Note
	if e := m.Element; e != nil {
		line := "Element: " + e.Tag
		if e.Text != "" {
			line += " \"" + clipText(e.Text, 80) + "\""
		}
		if c := e.Component; c != nil && c.Location() != "" {
			line += " in " + c.Location()
			if c.Name != "" {
				line += " (" + c.Name + ")"
			}
		}
		note = strings.TrimSpace(note + "\n\n" + line)
	}
	if len(m.Marks) > 0 {
		note = strings.TrimSpace(note + "\n\nMarks drawn on the page:\n" + strings.Join(s.markLines(m.Marks, &redact.Report{}), "\n"))
	}
	if r := m.Recording; r != nil {
		var steps []string
		for _, st := range r.Steps {
			switch st.Kind {
			case moment.StepAction:
				steps = append(steps, fmt.Sprintf("%d. [%s] %s", len(steps)+1, offset(st.Time.Sub(r.Start)), st.Text))
			case moment.StepNote:
				steps = append(steps, fmt.Sprintf("   [%s] note: %s", offset(st.Time.Sub(r.Start)), st.Text))
			}
		}
		if len(steps) > 0 {
			note = strings.TrimSpace(note + "\n\nSteps to reproduce (recorded):\n" + strings.Join(steps, "\n"))
		}
	}
	title := strings.Fields(m.Note)
	t := strings.Join(title, " ")
	if t == "" {
		t = "Bug report from the Devpeek panel"
	}
	c := s.BuildCapsule(ctx, time.Now().Add(-5*time.Minute), CapsuleRequest{Tab: tab, Screenshots: shot, Title: clipText(t, 100), Note: note})
	dir := s.CapsuleDir
	if dir == "" {
		return "", "", errors.New("no folder for bug reports")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	path := filepath.Join(dir, capsule.DefaultName(time.Now()))
	if err := capsule.Write(path, c); err != nil {
		return "", "", err
	}
	return path, capsule.Markdown(c, filepath.Base(path)), nil
}

// ---- HTTP ----

func (s *Server) createMoment(w http.ResponseWriter, r *http.Request) {
	if !s.momentsEnabled() {
		writeErr(w, http.StatusNotImplemented, "moments are turned off")
		return
	}
	var in MomentRequest
	if r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil && err.Error() != "EOF" {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if in.Destination != "" && in.Destination != moment.ToTerminal {
		writeErr(w, http.StatusBadRequest, `destination must be "terminal" or empty`)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	mb, _ := s.Browser.(MomentBrowser)
	tab := in.Tab
	if tab == "" && mb != nil {
		tab = mb.ActiveTab()
	}
	var el *moment.Element
	if strings.TrimSpace(in.Element) != "" {
		if mb == nil {
			writeErr(w, http.StatusNotImplemented, "this browser connection can't look up elements")
			return
		}
		e, err := mb.ElementBySelector(ctx, tab, in.Element)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		el = e
	}
	shot := in.Screenshot && s.Cfg.Agent.ScreenshotMode() != "never"
	m, img, err := s.buildMoment(ctx, momentInput{Tab: tab, Note: in.Note, Element: el, Screenshot: shot, Source: "cli", Dest: in.Destination})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := s.Moments.Add(m, img); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, MomentResponse{Moment: *m, Markdown: moment.Markdown(*m, time.Now())})
}

func (s *Server) listMoments(w http.ResponseWriter, r *http.Request) {
	if !s.momentsEnabled() {
		writeJSON(w, http.StatusOK, ListResponse[moment.Moment]{Items: []moment.Moment{}, Redacted: []string{}})
		return
	}
	var items []moment.Moment
	if r.URL.Query().Get("pending") != "" {
		items = s.Moments.Pending(time.Now().Add(-momentPendingAge))
	} else {
		items = s.Moments.List()
	}
	if items == nil {
		items = []moment.Moment{}
	}
	writeJSON(w, http.StatusOK, ListResponse[moment.Moment]{
		Items: items, TotalMatched: len(items), Returned: len(items), Redacted: []string{}, UntrustedContent: true,
	})
}

func (s *Server) getMoment(w http.ResponseWriter, r *http.Request) {
	if !s.momentsEnabled() {
		writeErr(w, http.StatusNotFound, "no moments")
		return
	}
	m, ok := s.Moments.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "no such moment (they are kept in memory until Devpeek stops)")
		return
	}
	writeJSON(w, http.StatusOK, MomentResponse{Moment: m, Markdown: moment.Markdown(m, time.Now())})
}

func (s *Server) momentScreenshot(w http.ResponseWriter, r *http.Request) {
	if !s.momentsEnabled() {
		writeErr(w, http.StatusNotFound, "no moments")
		return
	}
	b, err := s.Moments.Screenshot(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) momentImage(w http.ResponseWriter, r *http.Request) {
	if !s.momentsEnabled() {
		writeErr(w, http.StatusNotFound, "no moments")
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid image number")
		return
	}
	b, _, err := s.Moments.Image(r.PathValue("id"), n)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) momentDelivered(w http.ResponseWriter, r *http.Request) {
	if !s.momentsEnabled() || !s.Moments.MarkDelivered(r.PathValue("id")) {
		writeErr(w, http.StatusNotFound, "no such moment")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "delivered"})
}

var _ capture.PanelHandler = (*Server)(nil)
