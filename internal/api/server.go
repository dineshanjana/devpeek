package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/agentrun"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/doctor"
	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/har"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/moment"
	"github.com/dineshanjana/devpeek/internal/nextjs"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/sourcemap"
	"github.com/dineshanjana/devpeek/internal/store"
	"github.com/dineshanjana/devpeek/internal/version"
)

// Browser is the daemon's browser controller as seen by the API.
type Browser interface {
	Status() BrowserStatus
	OpenURL(ctx context.Context, url string) (string, error)
}

// Server serves the local API.
type Server struct {
	St        *store.Store
	Redactor  *redact.Redactor
	Resolver  *sourcemap.Resolver
	Actions   *nextjs.Index // maps Next.js server action IDs to functions; may be nil
	Browser   Browser
	Cfg       config.Config
	Token     string
	StartedAt time.Time
	// SnapshotDir is where named snapshots are saved (~/.devpeek/snapshots).
	SnapshotDir string
	// Backend holds spans and logs from servers (Go middleware, `devpeek
	// run`, OpenTelemetry). nil turns backend features off.
	Backend *backend.Store
	// OTLPAddr is where the OpenTelemetry receiver listens ("" if off).
	OTLPAddr string
	// HistorySession is the history session being recorded ("" = off).
	HistorySession string
	// Moments holds Agent Mode moments (nil = off); CapsuleDir is where the
	// panel saves bug reports.
	Moments    *moment.Store
	CapsuleDir string
	// Agent runs the user's coding agent for the panel chat (nil = off).
	Agent    *agentrun.Manager
	Shutdown func()

	shotMu    sync.Mutex
	shotStore *shotStore
	runCtl    *runControl
	ctlMu     sync.Mutex
	ctlLast   map[string]ctlNote // the latest agent-control banner per tab
	Log       *slog.Logger
}

// Handler returns the HTTP handler with security middleware applied.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", s.status)
	mux.HandleFunc("POST /v1/browser/{op}", s.browserOp)
	mux.HandleFunc("GET /v1/backend/control", s.runControlPoll)
	mux.HandleFunc("POST /v1/backend/control/ack", s.runControlAck)
	mux.HandleFunc("GET /v1/tabs", s.tabs)
	mux.HandleFunc("POST /v1/tabs/open", s.openTab)
	mux.HandleFunc("GET /v1/requests", s.requests)
	mux.HandleFunc("GET /v1/errors", s.errorsList)
	mux.HandleFunc("GET /v1/requests/{id}", s.requestDetail)
	mux.HandleFunc("GET /v1/requests/{id}/frames", s.frames)
	mux.HandleFunc("GET /v1/endpoints", s.endpointsList)
	mux.HandleFunc("GET /v1/console", s.consoleList)
	mux.HandleFunc("GET /v1/summary", s.summary)
	mux.HandleFunc("POST /v1/expect", s.expect)
	mux.HandleFunc("GET /v1/stream", s.stream)
	mux.HandleFunc("GET /v1/export", s.export)
	mux.HandleFunc("POST /v1/shutdown", s.shutdown)
	mux.HandleFunc("POST /v1/reset", s.reset)
	mux.HandleFunc("GET /v1/doctor", s.doctor)
	mux.HandleFunc("GET /v1/snapshots", s.listSnapshots)
	mux.HandleFunc("POST /v1/snapshots", s.saveSnapshot)
	mux.HandleFunc("DELETE /v1/snapshots/{name}", s.deleteSnapshot)
	mux.HandleFunc("GET /v1/diff", s.diff)
	mux.HandleFunc("POST /v1/ingest", s.ingest)
	mux.HandleFunc("GET /v1/backend/logs", s.backendLogs)
	mux.HandleFunc("GET /v1/backend/services", s.backendServices)
	mux.HandleFunc("GET /v1/requests/{id}/trace", s.requestTrace)
	mux.HandleFunc("POST /v1/capsule", s.capsule)
	mux.HandleFunc("GET /v1/actions", s.actionsList)
	mux.HandleFunc("POST /v1/screenshot", s.screenshot)
	mux.HandleFunc("POST /v1/moments", s.createMoment)
	mux.HandleFunc("GET /v1/moments", s.listMoments)
	mux.HandleFunc("GET /v1/moments/{id}", s.getMoment)
	mux.HandleFunc("GET /v1/moments/{id}/screenshot", s.momentScreenshot)
	mux.HandleFunc("GET /v1/moments/{id}/images/{n}", s.momentImage)
	mux.HandleFunc("POST /v1/moments/{id}/delivered", s.momentDelivered)
	mux.HandleFunc("GET /v1/agent/agents", s.agentsList)
	mux.HandleFunc("GET /v1/agent/chats", s.chatsList)
	mux.HandleFunc("GET /v1/agent/approvals", s.approvalsList)
	mux.HandleFunc("POST /v1/agent/approvals/request", s.approvalRequest)
	mux.HandleFunc("POST /v1/agent/approvals/{id}", s.approvalAnswer)
	return s.secure(mux)
}

// secure enforces: loopback Host header (DNS-rebinding defence), no
// browser-originated requests (CSRF defence), and the bearer token.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			writeErr(w, http.StatusForbidden, "forbidden host")
			return
		}
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Mode") != "" {
			writeErr(w, http.StatusForbidden, "browser requests are not allowed")
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
			writeErr(w, http.StatusUnauthorized, "missing or invalid token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, ErrorResponse{Error: msg})
}

func (s *Server) captureInfo() CaptureInfo {
	st := s.St.Stats()
	return CaptureInfo{Since: st.CapturingSince, DroppedOldest: st.DroppedOldest, Browser: s.Browser.Status().State}
}

// ---- handlers ----

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	resp := StatusResponse{
		Version: version.Version, PID: os.Getpid(), StartedAt: s.StartedAt,
		Browser: s.Browser.Status(), Store: s.St.Stats(),
	}
	for _, t := range s.St.Tabs() {
		if t.State == "open" {
			resp.TabsOpen++
		}
	}
	resp.History = s.HistorySession
	resp.Limits.MaxRequests = s.Cfg.Capture.MaxRequests
	resp.Limits.MaxMemoryMB = s.Cfg.Capture.MaxMemoryMB
	resp.Limits.MaxBodyKB = s.Cfg.Capture.MaxBodyKB
	if s.backendEnabled() {
		resp.Backend = &BackendStatus{OTLP: s.OTLPAddr, Services: nonNilSlice(s.Backend.Services())}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) tabs(w http.ResponseWriter, r *http.Request) {
	rep := &redact.Report{}
	tabs := s.St.Tabs()
	for i := range tabs {
		tabs[i].URL = s.Redactor.URL(tabs[i].URL, "tab.url", rep)
	}
	writeJSON(w, http.StatusOK, ListResponse[model.Tab]{
		Items: tabs, TotalMatched: len(tabs), Returned: len(tabs), Redacted: nonNil(rep.Paths()), Capture: s.captureInfo(),
	})
}

func (s *Server) openTab(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.URL == "" {
		writeErr(w, http.StatusBadRequest, `body must be {"url": "..."}`)
		return
	}
	u := NormalizeURL(body.URL)
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	id, err := s.Browser.OpenURL(ctx, u)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"tab_id": id, "url": u})
}

// NormalizeURL turns ":3000" or "localhost:3000/x" into a full URL.
func NormalizeURL(u string) string {
	u = strings.TrimSpace(u)
	if strings.HasPrefix(u, ":") {
		return "http://localhost" + u
	}
	if !strings.Contains(u, "://") && !strings.HasPrefix(u, "about:") {
		return "http://" + u
	}
	return u
}

// ParseFilter reads filter query parameters.
func ParseFilter(q map[string][]string, defLimit, maxLimit int) (store.Filter, error) {
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	f := store.Filter{
		Status: get("status"), Host: get("host"), Type: get("type"), Tab: get("tab"),
		URL: get("url"), URLRegex: get("url_regex"), Text: get("q"),
		OnlyErrors:      get("errors") == "true",
		IncludeCanceled: get("include_canceled") == "true",
	}
	if m := get("method"); m != "" {
		f.Methods = strings.Split(m, ",")
	}
	if _, _, _, err := store.ParseStatus(f.Status); err != nil {
		return f, err
	}
	if _, err := store.CompileURLRegex(f.URLRegex); err != nil {
		return f, err
	}
	var err error
	if f.Since, err = ParseSince(get("since")); err != nil {
		return f, err
	}
	if f.Until, err = ParseSince(get("until")); err != nil {
		return f, err
	}
	if a := get("after_id"); a != "" {
		if f.AfterID, err = strconv.ParseUint(a, 10, 64); err != nil {
			return f, fmt.Errorf("invalid after_id")
		}
	}
	f.Limit = defLimit
	if l := get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 0 {
			return f, fmt.Errorf("invalid limit %q", l)
		}
		f.Limit = n
	}
	if maxLimit > 0 && (f.Limit == 0 || f.Limit > maxLimit) {
		f.Limit = maxLimit
	}
	return f, nil
}

// ParseSince accepts a duration ("5m", "90s", "2h") meaning "that long
// ago", or an RFC 3339 timestamp.
func ParseSince(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(v); err == nil {
		return time.Now().Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid time %q (use 5m, 1h or RFC 3339)", v)
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, onlyErrors bool) {
	f, err := ParseFilter(r.URL.Query(), 50, 1000)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if onlyErrors {
		f.OnlyErrors = true
	}
	items, total := s.St.Query(f)
	rep := &redact.Report{}
	wantBackend, backendParts := backendParam(r.URL.Query().Get("backend"))
	out := make([]RequestSummary, len(items))
	for i, it := range items {
		var bs *backend.Summary
		if wantBackend && mayReachBackend(it.ResourceType) {
			bs = s.BackendSummary(&it, backendParts, false, rep)
		}
		s.enrich(&it)
		it.URL = s.Redactor.URL(it.URL, "url", rep)
		it.Path = s.Redactor.Text(it.Path, "path", rep)
		if it.Failure != nil {
			fc := *it.Failure
			fc.ErrorText = s.Redactor.Text(fc.ErrorText, "failure", rep)
			it.Failure = &fc
		}
		out[i] = Summarize(it)
		out[i].Backend = bs
		if it.ResourceType == "websocket" {
			st, _ := s.St.FrameStats(it.ID)
			out[i].WebSocket = &st
		}
	}
	writeJSON(w, http.StatusOK, ListResponse[RequestSummary]{
		Items: out, TotalMatched: total, Returned: len(out), Truncated: total > len(out),
		Redacted: nonNil(rep.Paths()), Capture: s.captureInfo(), Filter: &f,
	})
}

func (s *Server) requests(w http.ResponseWriter, r *http.Request)   { s.list(w, r, false) }
func (s *Server) errorsList(w http.ResponseWriter, r *http.Request) { s.list(w, r, true) }

func (s *Server) requestDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(strings.TrimPrefix(r.PathValue("id"), "#"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request id")
		return
	}
	q := r.URL.Query()
	opts := DetailOptions{
		Bodies:         q.Get("bodies") != "false",
		MaxBody:        atoiDefault(q.Get("max_body"), 0),
		Reveal:         q.Get("reveal") == "true",
		Source:         q.Get("source") != "false",
		Backend:        q.Get("backend") != "false",
		MaxBackendLogs: atoiDefault(q.Get("max_backend_logs"), 15),
	}
	d, ok := s.Detail(r.Context(), id, opts)
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("request #%d not found (it may have been evicted; oldest kept is #%d)", id, s.St.Stats().OldestID))
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func atoiDefault(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

// DetailOptions controls Detail.
type DetailOptions struct {
	Bodies  bool
	MaxBody int // characters; 0 = no extra limit
	Reveal  bool
	Source  bool
	// Backend adds the linked backend spans and logs, with at most
	// MaxBackendLogs log lines (0 = no limit).
	Backend        bool
	MaxBackendLogs int
}

// Detail builds the full (redacted unless Reveal) view of one request.
func (s *Server) Detail(ctx context.Context, id uint64, o DetailOptions) (*DetailResponse, bool) {
	rec, ok := s.St.Get(id)
	if !ok {
		return nil, false
	}
	if o.Source && rec.Initiator != nil && !rec.Initiator.Resolved && len(rec.Initiator.Stack) > 0 {
		rctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		resolved := s.Resolver.Resolve(rctx, rec.Initiator)
		cancel()
		if rctx.Err() == nil {
			s.St.Update(id, func(r *model.Request) { r.Initiator = resolved })
		}
		rec.Initiator = resolved
	}
	s.enrich(&rec)
	d := &DetailResponse{UntrustedContent: true, Capture: s.captureInfo(), Revealed: o.Reveal}
	rep := &redact.Report{}
	if !o.Reveal {
		rec = s.Redactor.Request(rec, rep)
	}
	d.Redacted = nonNil(rep.Paths())
	// Parse multipart forms before bodies are truncated below.
	if rec.RequestBody.State == model.BodyCaptured && !rec.RequestBody.Base64 {
		if parts, ok := redact.ParseMultipart(rec.RequestBody.Text); ok {
			isAction := rec.Kind() == model.KindServerAction
			for _, p := range parts {
				if isAction {
					// Drop Next.js plumbing ($ACTION_* refs, serialized args)
					// and show "_1_ifsc" as "ifsc".
					if nextjs.InternalField(p.Name) {
						continue
					}
					p.Name = nextjs.FieldName(p.Name)
				}
				if len(p.Value) > 500 {
					p.Value = truncateUTF8(p.Value, 500) + "…"
				}
				d.RequestForm = append(d.RequestForm, p)
			}
		}
	}
	for _, b := range []struct {
		field string
		body  *model.Body
	}{{"request.body", &rec.RequestBody}, {"response.body", &rec.ResponseBody}} {
		switch b.body.State {
		case model.BodyNone, model.BodyCaptured, model.BodyEmpty:
		default:
			reason := string(b.body.State)
			if b.body.Reason != "" {
				reason += ": " + b.body.Reason
			}
			d.Unavailable = append(d.Unavailable, Unavailable{Field: b.field, Reason: reason})
		}
		if !o.Bodies && b.body.Text != "" {
			b.body.Text = ""
			d.Unavailable = append(d.Unavailable, Unavailable{Field: b.field, Reason: "omitted (bodies=false)"})
		} else if o.MaxBody > 0 && len(b.body.Text) > o.MaxBody {
			cut := o.MaxBody
			for cut > 0 && cut < len(b.body.Text) && (b.body.Text[cut]&0xC0) == 0x80 {
				cut--
			}
			b.body.Text = b.body.Text[:cut]
			b.body.Truncated = true
		}
	}
	if d.Unavailable == nil {
		d.Unavailable = []Unavailable{}
	}
	if in := rec.Initiator; in != nil && in.SentBy != nil {
		d.SentBy = FormatFrame(in.SentBy)
		seen := false
		for i := range in.Stack {
			f := &in.Stack[i]
			if f.Library {
				continue
			}
			if !seen {
				seen = true // this is SentBy
				continue
			}
			if f.Function != in.SentBy.Function || FormatFrame(f) != d.SentBy {
				d.CalledFrom = FormatFrame(f)
				break
			}
		}
	}
	if fw := rec.Framework; fw != nil {
		d.ServerAction = FormatAction(fw.Action)
		if d.SentBy == "" {
			d.Unavailable = append(d.Unavailable, Unavailable{Field: "sent_by", Reason: frameworkNote(fw)})
		}
	}
	if rec.ResourceType == "websocket" {
		frames, _, stats := s.St.Frames(rec.ID, 0, "", 20)
		d.WebSocket = &WebSocketDetail{Stats: stats, RecentFrames: s.redactFrames(frames, o.Reveal, o.MaxBody, rep)}
		d.Redacted = nonNil(rep.Paths())
	}
	if o.Backend {
		d.Backend = s.backendDetail(&rec, o.Reveal, o.MaxBackendLogs, 20, rep)
		d.Redacted = nonNil(rep.Paths())
	}
	d.Item = rec
	return d, true
}

// redactFrames redacts text frames like bodies (JSON fields, secret
// patterns) and applies an optional per-frame character limit.
func (s *Server) redactFrames(frames []model.WSFrame, reveal bool, maxChars int, rep *redact.Report) []model.WSFrame {
	out := make([]model.WSFrame, 0, len(frames))
	for _, f := range frames {
		if !reveal && !f.Base64 && f.Text != "" {
			f.Text = s.Redactor.Body(model.Body{State: model.BodyCaptured, Text: f.Text, Truncated: f.Truncated},
				fmt.Sprintf("frames[%d]", f.Seq), rep).Text
		}
		if maxChars > 0 && len(f.Text) > maxChars {
			f.Text = truncateUTF8(f.Text, maxChars)
			f.Truncated = true
		}
		out = append(out, f)
	}
	return out
}

func (s *Server) frames(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(strings.TrimPrefix(r.PathValue("id"), "#"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request id")
		return
	}
	rec, ok := s.St.Get(id)
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("request #%d not found", id))
		return
	}
	if rec.ResourceType != "websocket" {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("request #%d is not a WebSocket connection (type %s)", id, rec.ResourceType))
		return
	}
	q := r.URL.Query()
	dir := q.Get("direction")
	if dir != "" && dir != "sent" && dir != "received" {
		writeErr(w, http.StatusBadRequest, "direction must be sent or received")
		return
	}
	limit := atoiDefault(q.Get("limit"), 50)
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	after, _ := strconv.ParseUint(q.Get("after_seq"), 10, 64)
	items, total, stats := s.St.Frames(id, after, dir, 0)
	if contains := strings.ToLower(q.Get("q")); contains != "" {
		kept := items[:0]
		for _, f := range items {
			if !f.Base64 && strings.Contains(strings.ToLower(f.Text), contains) {
				kept = append(kept, f)
			}
		}
		items, total = kept, len(kept)
	}
	if len(items) > limit {
		items = items[len(items)-limit:]
	}
	rep := &redact.Report{}
	reveal := q.Get("reveal") == "true"
	items = s.redactFrames(items, reveal, atoiDefault(q.Get("max_chars"), 0), rep)
	u := rec.URL
	if !reveal {
		u = s.Redactor.URL(u, "url", rep)
	}
	writeJSON(w, http.StatusOK, FramesResponse{
		RequestID: id, URL: u, Open: !rec.State.Terminal() && rec.Status == 101, Stats: stats,
		Items: items, TotalMatched: total, Returned: len(items), Truncated: total > len(items),
		Redacted: nonNil(rep.Paths()), UntrustedContent: true,
	})
}

// enrich fills in framework details that need the file system (the
// server action's function name and source). rec is a copy; shared
// pointers are replaced, never modified.
func (s *Server) enrich(rec *model.Request) {
	fw := rec.Framework
	if s.Actions == nil || fw == nil || fw.ActionID == "" || fw.Action != nil {
		return
	}
	var hints []string
	if rec.Initiator != nil {
		hints = nextjs.ProjectDirs(rec.Initiator.Stack)
	}
	if a := s.Actions.Lookup(fw.ActionID, hints); a != nil {
		c := *fw
		c.Action = a
		rec.Framework = &c
	}
}

func frameworkNote(fw *model.Framework) string {
	switch fw.Kind {
	case model.KindServerAction:
		msg := "Next.js server action: React runs it from a transition, so the browser's call stack ends inside Next.js."
		if fw.Action != nil {
			msg += " See server_action for the function, and item.framework.action.used_in for the code that calls it."
		} else {
			msg += " Its function couldn't be found: no .next/server/server-reference-manifest.json under the folder devpeek was started in."
		}
		return msg
	case model.KindRSC:
		if fw.Prefetch {
			return "Next.js router prefetch (React Server Components payload), sent by the framework, not by app code."
		}
		return "Next.js router navigation (React Server Components payload), sent by the framework, not by app code."
	}
	return ""
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

// enrichAll enriches server action records in place (the slice is a copy).
func (s *Server) enrichAll(recs []model.Request) []model.Request {
	for i := range recs {
		if recs[i].Framework != nil && recs[i].Framework.ActionID != "" {
			s.enrich(&recs[i])
		}
	}
	return recs
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Server) endpointsList(w http.ResponseWriter, r *http.Request) {
	f, err := ParseFilter(r.URL.Query(), 0, 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f.Limit = 0
	eps := endpoints.Group(s.enrichAll(s.St.All(f)), r.URL.Query().Get("all_types") == "true")
	rep := &redact.Report{}
	for i := range eps {
		for j, ex := range eps[i].Examples {
			eps[i].Examples[j] = s.Redactor.Text(ex, "endpoint.example", rep)
		}
	}
	if eps == nil {
		eps = []endpoints.Endpoint{}
	}
	writeJSON(w, http.StatusOK, EndpointsResponse{Items: eps, Redacted: nonNil(rep.Paths()), Capture: s.captureInfo()})
}

func (s *Server) consoleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since, err := ParseSince(q.Get("since"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	limit := atoiDefault(q.Get("limit"), 50)
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	items, total := s.St.Console(since, q.Get("tab"), limit)
	rep := &redact.Report{}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	for i := range items {
		items[i] = s.Redactor.Console(items[i], rep)
		if len(items[i].Stack) > 8 {
			items[i].Stack = items[i].Stack[:8]
		}
		if ctx.Err() == nil && len(items[i].Stack) > 0 {
			items[i].Stack = s.Resolver.ResolveFrames(ctx, items[i].Stack)
		}
	}
	if items == nil {
		items = []model.ConsoleEntry{}
	}
	writeJSON(w, http.StatusOK, ListResponse[model.ConsoleEntry]{
		Items: items, TotalMatched: total, Returned: len(items), Truncated: total > len(items),
		Redacted: nonNil(rep.Paths()), UntrustedContent: true, Capture: s.captureInfo(),
	})
}

func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	f, err := ParseFilter(r.URL.Query(), 0, 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if f.Since.IsZero() {
		f.Since = time.Now().Add(-15 * time.Minute)
	}
	all := s.enrichAll(s.St.All(f))
	resp := SummaryResponse{
		WindowStart: f.Since, Total: len(all), ByStatusClass: map[string]int{}, ByType: map[string]int{},
		Hosts: map[string]int{}, Capture: s.captureInfo(),
	}
	rep := &redact.Report{}
	var finished []model.Request
	for _, rq := range all {
		if k := rq.Kind(); k != "" {
			resp.ByType[k]++
		} else {
			resp.ByType[rq.ResourceType]++
		}
		resp.Hosts[rq.Host]++
		switch {
		case rq.IsCanceled():
			resp.Canceled++
			resp.ByStatusClass["canceled"]++
		case rq.State == model.StateFailed:
			resp.ByStatusClass["failed"]++
		case rq.Status > 0:
			resp.ByStatusClass[fmt.Sprintf("%dxx", rq.Status/100)]++
		default:
			resp.ByStatusClass["pending"]++
		}
		if rq.IsError() && !rq.IsCanceled() {
			resp.Errors++
		}
		if rq.State.Terminal() {
			finished = append(finished, rq)
		}
	}
	eps := endpoints.Group(all, false)
	sort.SliceStable(eps, func(i, j int) bool { return eps[i].Calls > eps[j].Calls })
	for _, e := range eps {
		b := EndpointBrief{Method: e.Method, Host: e.Host, Pattern: e.Pattern, Calls: e.Calls, Errors: e.Errors,
			AvgMs: e.AvgMs, LastStatus: e.LastStatus, LastID: e.LastID}
		if len(resp.TopEndpoints) < 10 {
			resp.TopEndpoints = append(resp.TopEndpoints, b)
		}
		if e.Errors > 0 {
			resp.FailingEndpoints = append(resp.FailingEndpoints, b)
		}
	}
	sort.SliceStable(finished, func(i, j int) bool { return finished[i].DurationMs > finished[j].DurationMs })
	for i := 0; i < len(finished) && i < 5; i++ {
		rq := finished[i]
		rq.URL = s.Redactor.URL(rq.URL, "url", rep)
		resp.Slowest = append(resp.Slowest, Summarize(rq))
	}
	_, resp.ConsoleErrors = s.St.Console(f.Since, f.Tab, 1)
	if resp.TopEndpoints == nil {
		resp.TopEndpoints = []EndpointBrief{}
	}
	if resp.FailingEndpoints == nil {
		resp.FailingEndpoints = []EndpointBrief{}
	}
	if resp.Slowest == nil {
		resp.Slowest = []RequestSummary{}
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---- expect ----

var paramRe = regexp.MustCompile(`:[A-Za-z_][A-Za-z0-9_]*`)

// URLMatcher builds a matcher for substring, glob (*) or route-pattern
// (/api/users/:id) expressions.
func URLMatcher(expr string) func(string) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return func(string) bool { return true }
	}
	if !strings.Contains(expr, "*") && !paramRe.MatchString(stripScheme(expr)) {
		low := strings.ToLower(expr)
		return func(u string) bool { return strings.Contains(strings.ToLower(u), low) }
	}
	parts := strings.Split(expr, "*")
	for i, p := range parts {
		q := regexp.QuoteMeta(p)
		parts[i] = paramRe.ReplaceAllString(q, `[^/?#]+`)
	}
	re := regexp.MustCompile("(?i)" + strings.Join(parts, ".*") + `(?:$|[?#])`)
	return re.MatchString
}

func stripScheme(s string) string {
	if i := strings.Index(s, "://"); i >= 0 {
		rest := s[i+3:]
		if j := strings.Index(rest, "/"); j >= 0 {
			return rest[j:]
		}
		return ""
	}
	return s
}

func (s *Server) expect(w http.ResponseWriter, r *http.Request) {
	var req ExpectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	resp, err := s.Expect(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// Expect waits for a request matching method+URL to complete and reports
// whether its status matched.
func (s *Server) Expect(ctx context.Context, req ExpectRequest) (*ExpectResponse, error) {
	lo, hi, wantFailed, err := store.ParseStatus(req.Status)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(req.TimeoutS) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	if timeout > 120*time.Second {
		timeout = 120 * time.Second
	}
	maxBody := req.MaxBodyChars
	if maxBody <= 0 {
		maxBody = s.Cfg.MCP.MaxBodyChars
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	matchURL := URLMatcher(req.URL)
	// "action:createAccountStep" waits for a Next.js server action by
	// function name (or action ID prefix) instead of URL.
	wantAction := ""
	if name, ok := strings.CutPrefix(strings.TrimSpace(req.URL), "action:"); ok {
		wantAction = strings.TrimSpace(name)
	}
	start := time.Now()
	since := start
	if req.IncludePast != "" {
		d, err := time.ParseDuration(req.IncludePast)
		if err != nil {
			return nil, fmt.Errorf("invalid include_past %q", req.IncludePast)
		}
		since = start.Add(-d)
	}
	matches := func(rq *model.Request) bool {
		if !rq.State.Terminal() || rq.StartedAt.Before(since) || rq.IsCanceled() {
			return false
		}
		if method != "" && rq.Method != method {
			return false
		}
		if wantAction != "" {
			if rq.Kind() != model.KindServerAction {
				return false
			}
			cp := *rq
			s.enrich(&cp)
			fw := cp.Framework
			return strings.EqualFold(fw.ActionID, wantAction) || strings.HasPrefix(fw.ActionID, wantAction) ||
				(fw.Action != nil && strings.EqualFold(fw.Action.Name, wantAction))
		}
		return matchURL(rq.URL)
	}
	statusOK := func(rq *model.Request) bool {
		switch {
		case wantFailed:
			return rq.State == model.StateFailed
		case hi > 0:
			return rq.State == model.StateFinished && rq.Status >= lo && rq.Status <= hi
		default:
			return true
		}
	}
	finish := func(rq model.Request) *ExpectResponse {
		// Give the body fetcher a moment so the agent sees the response body.
		for i := 0; i < 15; i++ {
			cur, ok := s.St.Get(rq.ID)
			if !ok || cur.ResponseBody.State != model.BodyPending {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if s.backendEnabled() && !s.Backend.Empty() {
			time.Sleep(400 * time.Millisecond) // let backends flush their spans and logs
		}
		d, _ := s.Detail(ctx, rq.ID, DetailOptions{Bodies: true, MaxBody: maxBody, Source: true, Backend: true, MaxBackendLogs: 10})
		out := &ExpectResponse{Matched: true, OK: statusOK(&rq), WaitedMs: time.Since(start).Milliseconds(), Request: d}
		if out.OK {
			out.Reason = fmt.Sprintf("request #%d %s %s completed with status %d", rq.ID, rq.Method, rq.Path, rq.Status)
		} else {
			got := strconv.Itoa(rq.Status)
			if rq.State == model.StateFailed {
				got = "failed: " + ErrorText(rq)
			}
			out.Reason = fmt.Sprintf("request #%d %s %s completed but status was %s (expected %s)", rq.ID, rq.Method, rq.Path, got, req.Status)
		}
		return out
	}

	sub := s.St.Subscribe(4096)
	defer sub.Close()
	if req.IncludePast != "" {
		for _, rq := range s.St.All(store.Filter{Since: since}) {
			if matches(&rq) {
				return finish(rq), nil
			}
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			out := &ExpectResponse{TimedOut: true, WaitedMs: time.Since(start).Milliseconds(),
				Reason: fmt.Sprintf("no matching request completed within %s", timeout)}
			items, _ := s.St.Query(store.Filter{Since: start.Add(-5 * time.Minute), Limit: 5, URL: ""})
			for _, it := range items {
				if matchURL(it.URL) {
					it.URL = s.Redactor.URL(it.URL, "url", nil)
					out.Similar = append(out.Similar, Summarize(it))
				}
			}
			return out, nil
		case ev, ok := <-sub.C():
			if !ok {
				// Lagged: resubscribe and scan the store instead.
				sub = s.St.Subscribe(4096)
				for _, rq := range s.St.All(store.Filter{Since: since}) {
					if matches(&rq) {
						return finish(rq), nil
					}
				}
				continue
			}
			if ev.Kind == store.KindRequest && ev.Request != nil && matches(ev.Request) {
				return finish(*ev.Request), nil
			}
		}
	}
}

// ---- stream (SSE) ----

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	f, err := ParseFilter(r.URL.Query(), 0, 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f.Limit = 0
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	wantConsole := r.URL.Query().Get("console") == "true"
	wantRequests := r.URL.Query().Get("requests") != "false"
	wantFrames := r.URL.Query().Get("frames") == "true"
	frameReq, _ := strconv.ParseUint(r.URL.Query().Get("frames_of"), 10, 64)
	revealFrames := r.URL.Query().Get("reveal") == "true"
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	sub := s.St.Subscribe(2048)
	defer sub.Close()
	var logCh <-chan backend.Log
	logFilter, _ := ParseLogFilter(r.URL.Query(), 0, 0)
	if r.URL.Query().Get("logs") == "true" && s.backendEnabled() {
		ch, stop := s.Backend.Follow(1024)
		defer stop()
		logCh = ch
	}
	matcher := f
	sent := map[uint64]bool{}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	send := func(event string, v any) error {
		b, _ := json.Marshal(v)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	// With backend=true each request waits (up to "wait") for its backend
	// data, which arrives a little after the browser sees the response.
	// Requests are released in order.
	wantBackend, backendParts := backendParam(r.URL.Query().Get("backend"))
	wait := time.Second
	if v := r.URL.Query().Get("wait"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 && d <= 30*time.Second {
			wait = d
		}
	}
	var queue []pendingRequest
	var tick <-chan time.Time
	if wantBackend {
		t := time.NewTicker(50 * time.Millisecond)
		defer t.Stop()
		tick = t.C
	}
	hosts := backendHosts{s: s}
	emit := func(rec model.Request) error {
		var bs *backend.Summary
		if wantBackend {
			bs = s.BackendSummary(&rec, backendParts, revealFrames, nil)
		}
		s.enrich(&rec)
		rec.URL = s.Redactor.URL(rec.URL, "url", nil)
		sum := Summarize(rec)
		sum.Backend = bs
		return send("request", sum)
	}
	release := func(now time.Time) error {
		for len(queue) > 0 {
			p := &queue[0]
			if now.Before(p.deadline) && !s.BackendSummary(&p.rec, false, true, nil).HasServer() {
				return nil
			}
			if err := emit(p.rec); err != nil {
				return err
			}
			queue = queue[1:]
		}
		return nil
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case now := <-tick:
			if err := release(now); err != nil {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case l := <-logCh:
			if !logFilter.Match(&l) {
				continue
			}
			if err := send("log", s.redactLog(l, revealFrames, nil)); err != nil {
				return
			}
		case ev, ok := <-sub.C():
			if !ok {
				_ = send("lagged", map[string]string{"error": "client too slow; some events were dropped"})
				return
			}
			switch ev.Kind {
			case store.KindRequest:
				rq := ev.Request
				opened := rq.ResourceType == "websocket" && rq.Status == 101 // show sockets when they open
				if !wantRequests || (!rq.State.Terminal() && !opened) || sent[rq.ID] || !matchFilter(&matcher, rq) {
					continue
				}
				sent[rq.ID] = true
				if len(sent) > 20000 {
					sent = map[uint64]bool{rq.ID: true}
				}
				if !wantBackend {
					if err := emit(*rq); err != nil {
						return
					}
					continue
				}
				now := time.Now()
				queue = append(queue, pendingRequest{rec: *rq, deadline: now.Add(hosts.waitFor(rq, wait, now))})
				if err := release(now); err != nil {
					return
				}
			case store.KindFrame:
				if !wantFrames || (frameReq != 0 && ev.FrameReq != frameReq) {
					continue
				}
				fr := s.redactFrames([]model.WSFrame{*ev.Frame}, revealFrames, 2000, &redact.Report{})[0]
				if err := send("frame", map[string]any{"request_id": ev.FrameReq, "frame": fr}); err != nil {
					return
				}
			case store.KindReset:
				clear(sent)
				queue = nil
				if err := send("reset", map[string]string{"status": "cleared"}); err != nil {
					return
				}
			case store.KindConsole:
				if !wantConsole {
					continue
				}
				if err := send("console", s.Redactor.Console(*ev.Console, nil)); err != nil {
					return
				}
			}
		}
	}
}

type pendingRequest struct {
	rec      model.Request
	deadline time.Time
}

// backendHosts decides how long a streamed request should wait for its
// backend data. Hosts that no instrumented backend has served (a CDN, a
// Next.js server in front of the API) don't wait, so they don't hold up the
// stream; log lines from `devpeek run` get a short grace period.
type backendHosts struct {
	s       *Server
	checked time.Time
	hosts   map[string]bool
	anyHost bool // a server span without a Host: it could be any host
	spans   bool
	logOnly bool // a service that sends only log lines
}

// logGrace covers `devpeek run`, which ships log lines every 250ms.
const logGrace = 700 * time.Millisecond

func (h *backendHosts) waitFor(rq *model.Request, max time.Duration, now time.Time) time.Duration {
	s := h.s
	if !s.backendEnabled() || s.Backend.Empty() || rq.FromCache || !mayReachBackend(rq.ResourceType) {
		return 0
	}
	if now.Sub(h.checked) > time.Second {
		h.checked, h.hosts, h.anyHost, h.spans, h.logOnly = now, map[string]bool{}, false, false, false
		for _, sp := range s.Backend.Spans(backend.SpanFilter{Kind: backend.KindServer, From: now.Add(-30 * time.Minute)}) {
			h.spans = true
			if sp.Host == "" {
				h.anyHost = true
			} else {
				h.hosts[strings.ToLower(sp.Host)] = true
			}
		}
		for _, svc := range s.Backend.Services() {
			if svc.Spans == 0 && svc.Logs > 0 {
				h.logOnly = true
			}
		}
	}
	if h.spans && (h.anyHost || h.hosts[strings.ToLower(rq.Host)]) {
		return max
	}
	if h.logOnly || !h.spans {
		return min(max, logGrace)
	}
	return 0
}

// mayReachBackend reports resource types that can be served by an app's own
// backend (static assets usually aren't worth waiting for).
func mayReachBackend(resourceType string) bool {
	switch strings.ToLower(resourceType) {
	case "stylesheet", "image", "media", "font", "script", "texttrack", "manifest", "websocket", "signedexchange", "cspviolationreport":
		return false
	}
	return true
}

func matchFilter(f *store.Filter, r *model.Request) bool {
	return store.MatchOne(*f, r)
}

// ---- export ----

func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	f, err := ParseFilter(r.URL.Query(), 0, 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f.Limit = 0
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "jsonl" && format != "har" {
		writeErr(w, http.StatusBadRequest, "format must be json, jsonl or har")
		return
	}
	reveal := r.URL.Query().Get("reveal") == "true"
	recs := s.St.All(f)
	if format == "har" {
		items := make([]model.Request, 0, len(recs))
		for _, rec := range recs {
			if d, ok := s.Detail(r.Context(), rec.ID, DetailOptions{Bodies: true, Reveal: reveal, Source: false}); ok {
				items = append(items, d.Item)
			}
		}
		title := func(id string) string {
			t, _ := s.St.Tab(id)
			return s.Redactor.Text(t.Title, "tab.title", nil)
		}
		note := "Exported by devpeek. Secrets are redacted (‹redacted›)."
		if reveal {
			note = "Exported by devpeek with --reveal: contains real cookies and tokens. Do not share."
		}
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(har.Build(items, version.Version, title, note))
		return
	}
	meta := map[string]any{
		"type": "meta", "tool": "devpeek", "version": version.Version, "exported_at": time.Now().UTC(),
		"redacted": !reveal, "capture": s.captureInfo(), "count": len(recs),
		"note": "Devpeek only sees traffic from browsers it is attached to, from the moment it attached. Bodies may be missing; see body.state.",
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if format == "jsonl" {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_ = enc.Encode(meta)
		for _, rec := range recs {
			d, ok := s.Detail(r.Context(), rec.ID, DetailOptions{Bodies: true, Reveal: reveal, Source: false})
			if !ok {
				continue
			}
			_ = enc.Encode(map[string]any{"type": "request", "request": d.Item, "redacted": d.Redacted, "unavailable": d.Unavailable})
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	type row struct {
		Request     model.Request `json:"request"`
		Redacted    []string      `json:"redacted"`
		Unavailable []Unavailable `json:"unavailable"`
	}
	rows := make([]row, 0, len(recs))
	for _, rec := range recs {
		if d, ok := s.Detail(r.Context(), rec.ID, DetailOptions{Bodies: true, Reveal: reveal, Source: false}); ok {
			rows = append(rows, row{d.Item, d.Redacted, d.Unavailable})
		}
	}
	delete(meta, "type")
	meta["requests"] = rows
	enc.SetIndent("", "  ")
	_ = enc.Encode(meta)
}

// DoctorReport runs the doctor checks over the requests matching f.
func (s *Server) DoctorReport(f store.Filter) doctor.Report {
	f.Limit = 0
	reqs := s.enrichAll(s.St.All(f))
	console, _ := s.St.Console(f.Since, f.Tab, 0)
	var sensitive []string
	for _, p := range s.Cfg.Redaction.QueryParams {
		switch strings.ToLower(p) {
		case "key", "signature", "sig": // signed URLs and browser API keys belong in URLs
		default:
			sensitive = append(sensitive, p)
		}
	}
	return doctor.Run(reqs, doctor.Options{
		SensitiveQuery: sensitive, Console: console, WindowStart: f.Since,
		RedactURL:  func(u string) string { return s.Redactor.URL(u, "doctor", nil) },
		RedactText: func(t string) string { return s.Redactor.Text(t, "doctor", nil) },
		Custom:     customRules(s.Cfg.Doctor.Rules),
	})
}

func customRules(in []config.DoctorRule) []doctor.CustomRule {
	out := make([]doctor.CustomRule, 0, len(in))
	for _, r := range in {
		out = append(out, doctor.CustomRule{Name: r.Name, Severity: r.Severity, Message: r.Message, Fix: r.Fix,
			Method: r.Method, URL: r.URL, Status: r.Status, SlowerMs: r.SlowerMs, LargerKB: r.LargerKB, MissingHeader: r.Header})
	}
	return out
}

func (s *Server) doctor(w http.ResponseWriter, r *http.Request) {
	f, err := ParseFilter(r.URL.Query(), 0, 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.DoctorReport(f))
}

func (s *Server) reset(w http.ResponseWriter, r *http.Request) {
	before := s.St.Stats()
	s.St.Reset()
	if s.backendEnabled() {
		s.Backend.Reset()
	}
	moments := 0
	if s.momentsEnabled() {
		moments = s.Moments.Reset()
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "cleared", "requests_removed": before.Requests, "console_removed": before.Console, "moments_removed": moments})
}

func (s *Server) shutdown(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "shutting down"})
	if s.Shutdown != nil {
		go func() {
			time.Sleep(100 * time.Millisecond)
			s.Shutdown()
		}()
	}
}

// ErrNotFound is returned by helpers when a record does not exist.
var ErrNotFound = errors.New("not found")
