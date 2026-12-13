package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/capsule"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/store"
	"github.com/dineshanjana/devpeek/internal/version"
)

// Screenshotter is implemented by browsers that can take screenshots.
type Screenshotter interface {
	ScreenshotTab(ctx context.Context, tab, reason string) (model.Screenshot, error)
}

// Versioner is implemented by browsers that report their version.
type Versioner interface {
	BrowserVersion(ctx context.Context) (product, userAgent string)
}

// CapsuleRequest is the body of POST /v1/capsule.
type CapsuleRequest struct {
	Since       string `json:"since"` // "2m" (default)
	Tab         string `json:"tab,omitempty"`
	Screenshots bool   `json:"screenshots"`
	Title       string `json:"title,omitempty"`
	Note        string `json:"note,omitempty"`
	Reveal      bool   `json:"reveal,omitempty"`
}

const (
	maxCapsuleRequests = 400
	maxCapsuleBody     = 64 << 10
	maxCapsuleLogs     = 1000
)

// staticTypes are left out of capsules unless they failed.
var staticTypes = map[string]bool{"script": true, "stylesheet": true, "image": true, "font": true, "media": true, "manifest": true, "texttrack": true}

func (s *Server) capsule(w http.ResponseWriter, r *http.Request) {
	var in CapsuleRequest
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		if err := dec.Decode(&in); err != nil && err.Error() != "EOF" {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if in.Since == "" {
		in.Since = "2m"
	}
	since, err := ParseSince(in.Since)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	c := s.BuildCapsule(r.Context(), since, in)
	writeJSON(w, http.StatusOK, c)
}

// BuildCapsule collects the capsule for a time window.
func (s *Server) BuildCapsule(ctx context.Context, since time.Time, in CapsuleRequest) *capsule.Capsule {
	now := time.Now()
	c := &capsule.Capsule{
		Tool: "devpeek " + version.Version, Created: now.UTC(), From: since.UTC(), To: now.UTC(),
		Title: clipText(in.Title, 200), Note: clipText(in.Note, 4000), Redacted: !in.Reveal,
	}
	st := s.Browser.Status()
	c.Environment = capsule.Environment{OS: runtime.GOOS + "/" + runtime.GOARCH, Mode: st.Mode}
	if v, ok := s.Browser.(Versioner); ok {
		vc, cancel := context.WithTimeout(ctx, 2*time.Second)
		c.Environment.Browser, c.Environment.UserAgent = v.BrowserVersion(vc)
		cancel()
	}
	rep := &redact.Report{}

	// A screenshot of the moment the capsule was made.
	if in.Screenshots {
		if sh, ok := s.Browser.(Screenshotter); ok {
			sc, cancel := context.WithTimeout(ctx, 8*time.Second)
			if _, err := sh.ScreenshotTab(sc, in.Tab, "when the capsule was created"); err != nil {
				s.Log.Debug("capsule screenshot", "err", err)
			}
			cancel()
		}
		c.Screenshots = s.St.Screenshots(since, in.Tab, true)
	}

	tabs := map[string]bool{}
	recs := s.St.All(store.Filter{Since: since, Tab: in.Tab, IncludeCanceled: false})
	var picked []model.Request
	for _, q := range recs {
		if staticTypes[q.ResourceType] && !q.IsError() {
			continue
		}
		picked = append(picked, q)
	}
	if len(picked) > maxCapsuleRequests {
		picked = picked[len(picked)-maxCapsuleRequests:]
	}
	for _, q := range picked {
		if ctx.Err() != nil {
			break
		}
		d, ok := s.Detail(ctx, q.ID, DetailOptions{Bodies: true, MaxBody: maxCapsuleBody, Reveal: in.Reveal, Source: true, Backend: true, MaxBackendLogs: 30})
		if !ok {
			continue
		}
		cr := capsule.Request{Request: d.Item, SentBy: d.SentBy, CalledFrom: d.CalledFrom, ServerAction: d.ServerAction, Redacted: d.Redacted}
		if d.Backend != nil {
			if b, err := json.Marshal(d.Backend); err == nil {
				cr.Backend = b
			}
		}
		c.Requests = append(c.Requests, cr)
		tabs[q.TabID] = true
	}

	console, _ := s.St.Console(since, in.Tab, 500)
	for i := range console {
		if !in.Reveal {
			console[i] = s.Redactor.Console(console[i], rep)
		}
		tabs[console[i].TabID] = true
	}
	c.Console = console

	for _, a := range s.St.Actions(since, in.Tab, 0) {
		if !in.Reveal {
			a.Target = s.Redactor.Text(a.Target, "action.target", rep)
			a.Detail = s.Redactor.Text(a.Detail, "action.detail", rep)
			a.URL = s.Redactor.URL(a.URL, "action.url", rep)
		}
		c.Actions = append(c.Actions, a)
		tabs[a.TabID] = true
	}

	if s.backendEnabled() {
		logs, _ := s.Backend.Logs(backend.LogFilter{Since: since, Limit: maxCapsuleLogs})
		for _, l := range logs {
			l = s.redactLog(l, in.Reveal, rep)
			if b, err := json.Marshal(l); err == nil {
				c.Logs = append(c.Logs, b)
			}
		}
	}

	for _, t := range s.St.Tabs() {
		if !tabs[t.ID] && t.ID != in.Tab {
			continue
		}
		if !in.Reveal {
			t.Title = s.Redactor.Text(t.Title, "tab.title", rep)
			t.URL = s.Redactor.URL(t.URL, "tab.url", rep)
		}
		c.Tabs = append(c.Tabs, t)
	}
	for i := range c.Screenshots {
		if !in.Reveal {
			c.Screenshots[i].URL = s.Redactor.URL(c.Screenshots[i].URL, "screenshot.url", rep)
		}
	}
	c.Finish()
	return c
}

func clipText(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// actionsList serves GET /v1/actions.
func (s *Server) actionsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since, err := ParseSince(q.Get("since"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	limit := atoiDefault(q.Get("limit"), 100)
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rep := &redact.Report{}
	items := s.St.Actions(since, q.Get("tab"), limit)
	for i := range items {
		items[i].Target = s.Redactor.Text(items[i].Target, "action.target", rep)
		items[i].Detail = s.Redactor.Text(items[i].Detail, "action.detail", rep)
		items[i].URL = s.Redactor.URL(items[i].URL, "action.url", rep)
	}
	writeJSON(w, http.StatusOK, ListResponse[model.Action]{
		Items: nonNilSlice(items), TotalMatched: len(items), Returned: len(items),
		Redacted: nonNil(rep.Paths()), UntrustedContent: true, Capture: s.captureInfo(),
	})
}

// screenshot serves POST /v1/screenshot: take one now.
func (s *Server) screenshot(w http.ResponseWriter, r *http.Request) {
	sh, ok := s.Browser.(Screenshotter)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "this browser connection can't take screenshots")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	shot, err := sh.ScreenshotTab(ctx, r.URL.Query().Get("tab"), "requested")
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Sprintf("screenshot failed: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, shot)
}
