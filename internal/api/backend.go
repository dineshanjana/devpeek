package api

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/store"
)

// IngestRequest is the body of POST /v1/ingest, sent by the Go middleware
// and `devpeek run`.
type IngestRequest struct {
	Spans []backend.Span `json:"spans,omitempty"`
	Logs  []backend.Log  `json:"logs,omitempty"`
}

// BackendDetail is the backend side of one browser request, part of the
// request details.
type BackendDetail struct {
	// ServedBy is the handler that served the request: "handlers/profile.go:112 (main.updateProfile)".
	ServedBy string               `json:"served_by,omitempty"`
	Spans    []backend.LinkedSpan `json:"spans"`
	Logs     []backend.LinkedLog  `json:"logs"`
	// Notes explain how links were made and what may be missing.
	Notes []string `json:"notes,omitempty"`
}

// TimelineItem is one row of a request's full-stack timeline.
type TimelineItem struct {
	OffsetMs   float64 `json:"offset_ms"` // from the browser request's start
	DurationMs float64 `json:"duration_ms,omitempty"`
	Kind       string  `json:"kind"` // browser, server, db, client, internal, log
	Depth      int     `json:"depth"`
	Label      string  `json:"label"`
	Service    string  `json:"service,omitempty"`
	Status     int     `json:"status,omitempty"`
	Level      string  `json:"level,omitempty"`
	Error      string  `json:"error,omitempty"`
	Match      string  `json:"match,omitempty"`
	Where      string  `json:"where,omitempty"` // handler or source location
}

// TraceResponse is GET /v1/requests/{id}/trace.
type TraceResponse struct {
	Request          RequestSummary `json:"request"`
	SentBy           string         `json:"sent_by,omitempty"`
	Backend          *BackendDetail `json:"backend"`
	Timeline         []TimelineItem `json:"timeline"`
	Redacted         []string       `json:"redacted"`
	UntrustedContent bool           `json:"untrusted_content"`
}

const maxIngestBytes = 16 << 20

func (s *Server) backendEnabled() bool { return s.Backend != nil }

// ---- ingest ----

func (s *Server) ingest(w http.ResponseWriter, r *http.Request) {
	if !s.backendEnabled() {
		writeErr(w, http.StatusServiceUnavailable, "backend capture is off")
		return
	}
	body, err := readBody(w, r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var req IngestRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	s.Backend.AddSpans(req.Spans)
	s.Backend.AddLogs(req.Logs)
	writeJSON(w, http.StatusOK, map[string]int{"spans": len(req.Spans), "logs": len(req.Logs)})
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	var rd io.Reader = http.MaxBytesReader(w, r.Body, maxIngestBytes)
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(rd)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		rd = io.LimitReader(gz, maxIngestBytes)
	}
	return io.ReadAll(rd)
}

// ---- OpenTelemetry (OTLP/HTTP) receiver ----

// OTLPHandler accepts OTLP/HTTP traces and logs (JSON or protobuf) on its
// own loopback port. OTel exporters can't send Devpeek's token, so instead
// it accepts only loopback Host headers and refuses anything a browser sent.
func (s *Server) OTLPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Mode") != "" {
			http.Error(w, "browser requests are not allowed", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		protobuf := strings.Contains(r.Header.Get("Content-Type"), "protobuf")
		body, err := readBody(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v1/traces":
			spans, err := backend.DecodeTraces(body, protobuf)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			s.Backend.AddSpans(spans)
		case "/v1/logs":
			logs, err := backend.DecodeLogs(body, protobuf)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			s.Backend.AddLogs(logs)
		case "/v1/metrics":
			// Accepted and ignored, so exporters configured for all
			// signals don't log errors.
		default:
			http.NotFound(w, r)
			return
		}
		if protobuf {
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})
}

// ---- queries ----

func (s *Server) backendServices(w http.ResponseWriter, r *http.Request) {
	var items []backend.Service
	if s.backendEnabled() {
		items = s.Backend.Services()
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNilSlice(items)})
}

// ParseLogFilter reads ?service=&level=&since=&until=&q=&trace=&span=&after_seq=&limit=.
func ParseLogFilter(q map[string][]string, defLimit, maxLimit int) (backend.LogFilter, error) {
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	f := backend.LogFilter{Service: get("service"), Text: get("q"), TraceID: get("trace"), SpanID: get("span"), Limit: defLimit}
	if lv := get("level"); lv != "" {
		f.MinLevel = backend.NormalizeLevel(lv)
	}
	for _, p := range []struct {
		key string
		dst *time.Time
	}{{"since", &f.Since}, {"until", &f.Until}} {
		if v := get(p.key); v != "" {
			t, err := ParseSince(v)
			if err != nil {
				return f, err
			}
			*p.dst = t
		}
	}
	if v := get("after_seq"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return f, errors.New("after_seq must be a number")
		}
		f.AfterSeq = n
	}
	if v := get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return f, errors.New("limit must be a positive number")
		}
		f.Limit = n
	}
	if maxLimit > 0 && (f.Limit == 0 || f.Limit > maxLimit) {
		f.Limit = maxLimit
	}
	return f, nil
}

func (s *Server) backendLogs(w http.ResponseWriter, r *http.Request) {
	f, err := ParseLogFilter(r.URL.Query(), 100, 5000)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var items []backend.Log
	total := 0
	if s.backendEnabled() {
		items, total = s.Backend.Logs(f)
	}
	reveal := r.URL.Query().Get("reveal") == "true"
	rep := &redact.Report{}
	for i := range items {
		items[i] = s.redactLog(items[i], reveal, rep)
	}
	writeJSON(w, http.StatusOK, ListResponse[backend.Log]{
		Items: nonNilSlice(items), TotalMatched: total, Returned: len(items), Truncated: total > len(items),
		Redacted: nonNil(rep.Paths()), UntrustedContent: true, Capture: s.captureInfo(),
	})
}

// ---- linking ----

func (s *Server) browserRequest(rec *model.Request) backend.BrowserRequest {
	br := backend.BrowserRequest{
		Method: rec.Method, Host: rec.Host, Path: rec.Path, Start: rec.StartedAt,
		End:    rec.StartedAt.Add(time.Duration(rec.DurationMs * float64(time.Millisecond))),
		SpanID: headerValue(rec.ResponseHeaders, backend.SpanHeader),
	}
	if tp := headerValue(rec.RequestHeaders, "traceparent"); tp != "" {
		if parts := strings.Split(tp, "-"); len(parts) >= 3 && len(parts[1]) == 32 {
			br.TraceID = parts[1]
		}
	}
	if i := strings.IndexByte(br.Path, '?'); i >= 0 {
		br.Path = br.Path[:i]
	}
	return br
}

// Link returns the backend work behind a captured request (unredacted).
func (s *Server) Link(rec *model.Request) backend.Link {
	if !s.backendEnabled() || s.Backend.Empty() {
		return backend.Link{}
	}
	br := s.browserRequest(rec)
	// Spans that match some other captured browser request are not "during".
	nearby := s.St.All(store.Filter{Since: br.Start.Add(-5 * time.Second), Until: br.End.Add(5 * time.Second)})
	claimed := func(sp backend.Span) bool {
		for i := range nearby {
			o := &nearby[i]
			if o.ID == rec.ID {
				continue
			}
			ob := s.browserRequest(o)
			if ob.SpanID != "" && ob.SpanID == sp.ID {
				return true
			}
			if strings.EqualFold(ob.Method, sp.Method) && ob.Path == sp.Path && (sp.Host == "" || strings.EqualFold(ob.Host, sp.Host)) {
				if d := sp.Start.Sub(ob.Start); d > -time.Second && d < time.Second+ob.End.Sub(ob.Start) {
					return true
				}
			}
		}
		return false
	}
	return s.Backend.Link(br, claimed)
}

// BackendSummary condenses the backend work behind a captured request:
// server and database time, the slowest part, repeated queries and errors.
// Text from the backend is redacted unless reveal is set. It returns nil when
// no backend data is linked.
func (s *Server) BackendSummary(rec *model.Request, parts, reveal bool, rep *redact.Report) *backend.Summary {
	if !s.backendEnabled() || s.Backend.Empty() {
		return nil
	}
	sum := backend.Summarize(s.Link(rec), parts)
	if sum == nil || reveal {
		return sum
	}
	rd := s.Redactor
	part := func(p *backend.Part, path string) {
		if p.Kind == backend.KindDB {
			p.Label = rd.LogText(p.Label, path+".query", rep)
		} else {
			p.Label = rd.LogText(p.Label, path+".label", rep)
		}
		p.Error = rd.LogText(p.Error, path+".error", rep)
	}
	sum.Error = rd.LogText(sum.Error, "backend.error", rep)
	if sum.Slowest != nil {
		part(sum.Slowest, "backend.slowest")
	}
	if sum.Repeated != nil {
		sum.Repeated.Query = rd.LogText(sum.Repeated.Query, "backend.repeated.query", rep)
	}
	for i := range sum.Parts {
		part(&sum.Parts[i], "backend.parts")
	}
	return sum
}

// backendParam reads the "backend" query parameter: "true" adds backend
// summaries, "parts" also lists every query and code section.
func backendParam(v string) (want, parts bool) {
	switch v {
	case "true", "1":
		return true, false
	case "parts":
		return true, true
	}
	return false, false
}

func (s *Server) backendDetail(rec *model.Request, reveal bool, maxLogs, maxChildren int, rep *redact.Report) *BackendDetail {
	if !s.backendEnabled() || s.Backend.Empty() {
		return nil
	}
	l := s.Link(rec)
	d := &BackendDetail{ServedBy: l.ServedBy(), Spans: nonNilSlice(l.Spans), Logs: nonNilSlice(l.Logs)}
	for i := range d.Spans {
		d.Spans[i].Span = s.redactSpan(d.Spans[i].Span, reveal, rep)
		ch := d.Spans[i].Children
		if maxChildren > 0 && len(ch) > maxChildren {
			d.Notes = append(d.Notes, strconv.Itoa(len(ch)-maxChildren)+" more child spans; see devpeek trace")
			ch = ch[:maxChildren]
		}
		for j := range ch {
			ch[j] = s.redactSpan(ch[j], reveal, rep)
		}
		d.Spans[i].Children = ch
	}
	if maxLogs > 0 && len(d.Logs) > maxLogs {
		d.Notes = append(d.Notes, strconv.Itoa(len(d.Logs)-maxLogs)+" more log lines; see devpeek trace")
		d.Logs = d.Logs[:maxLogs]
	}
	for i := range d.Logs {
		d.Logs[i].Log = s.redactLog(d.Logs[i].Log, reveal, rep)
	}
	for _, sp := range d.Spans {
		if sp.Match == backend.MatchDuring {
			d.Notes = append(d.Notes, "\"during\" spans ran on a backend while this request was in flight (for example a Next.js server calling your API); they are likely, not certainly, related")
			break
		}
	}
	if len(d.Spans) == 0 && len(d.Logs) == 0 {
		d.Notes = append(d.Notes, "no backend activity matched this request (only backends started with `devpeek run`, the Go middleware or OpenTelemetry are visible)")
	}
	return d
}

func (s *Server) requestTrace(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	d, ok := s.Detail(r.Context(), id, DetailOptions{Source: true, Bodies: false})
	if !ok {
		writeErr(w, http.StatusNotFound, "request not found (it may have been dropped from memory)")
		return
	}
	reveal := r.URL.Query().Get("reveal") == "true"
	rec, _ := s.St.Get(id)
	rep := &redact.Report{}
	bd := s.backendDetail(&rec, reveal, 200, 500, rep)
	resp := TraceResponse{Request: Summarize(d.Item), SentBy: d.SentBy, Backend: bd, UntrustedContent: true}
	resp.Timeline = buildTimeline(d.Item, d.SentBy, bd)
	resp.Redacted = nonNil(append(d.Redacted, rep.Paths()...))
	writeJSON(w, http.StatusOK, resp)
}

func buildTimeline(rec model.Request, sentBy string, bd *BackendDetail) []TimelineItem {
	start := rec.StartedAt
	off := func(t time.Time) float64 { return float64(t.Sub(start)) / float64(time.Millisecond) }
	label := rec.Method + " " + rec.Host + rec.Path
	items := []TimelineItem{{Kind: "browser", Label: label, DurationMs: rec.DurationMs, Status: rec.Status, Where: sentBy}}
	if rec.Failure != nil {
		items[0].Error = rec.Failure.ErrorText
	}
	if bd == nil {
		return items
	}
	for _, sp := range bd.Spans {
		items = append(items, spanItem(sp.Span, off(sp.Start), 1, sp.Match))
		for _, ch := range sp.Children {
			items = append(items, spanItem(ch, off(ch.Start), 2, ""))
		}
	}
	for _, l := range bd.Logs {
		depth := 1
		items = append(items, TimelineItem{OffsetMs: off(l.Time), Kind: "log", Depth: depth, Label: firstLineOf(l.Message), Service: l.Service, Level: l.Level, Status: l.Status, Match: l.Match})
	}
	sort.SliceStable(items[1:], func(i, j int) bool { return items[1+i].OffsetMs < items[1+j].OffsetMs })
	return items
}

func spanItem(sp backend.Span, offset float64, depth int, match string) TimelineItem {
	label := sp.Name
	switch sp.Kind {
	case backend.KindServer:
		label = strings.TrimSpace(sp.Method + " " + sp.Host + sp.Path)
		if label == "" {
			label = sp.Name
		}
	case backend.KindDB:
		if sp.Query != "" {
			label = sp.Query
		}
	}
	it := TimelineItem{OffsetMs: offset, DurationMs: sp.DurationMs, Kind: sp.Kind, Depth: depth, Label: firstLineOf(label),
		Service: sp.Service, Status: sp.Status, Error: sp.Error, Match: match, Where: sp.Handler}
	if it.Error == "" && sp.Stack != "" {
		it.Error = "panic"
	}
	return it
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}

// ---- redaction ----

func (s *Server) redactSpan(sp backend.Span, reveal bool, rep *redact.Report) backend.Span {
	if reveal {
		return sp
	}
	rd := s.Redactor
	sp.Error = rd.LogText(sp.Error, "backend.span.error", rep)
	sp.Stack = rd.LogText(sp.Stack, "backend.span.stack", rep)
	sp.Query = rd.LogText(sp.Query, "backend.span.query", rep)
	if sp.ErrorBody != "" {
		sp.ErrorBody = rd.Body(model.Body{State: model.BodyCaptured, Text: sp.ErrorBody}, "backend.span.error_body", rep).Text
	}
	if len(sp.Attrs) > 0 {
		a := make(map[string]string, len(sp.Attrs))
		for k, v := range sp.Attrs {
			a[k] = rd.Field(k, v, "backend.span.attributes."+k, rep)
		}
		sp.Attrs = a
	}
	return sp
}

func (s *Server) redactLog(l backend.Log, reveal bool, rep *redact.Report) backend.Log {
	if reveal {
		return l
	}
	l.Message = s.Redactor.LogText(l.Message, "backend.log.message", rep)
	if len(l.Attrs) > 0 {
		a := make(map[string]string, len(l.Attrs))
		for k, v := range l.Attrs {
			a[k] = s.Redactor.Field(k, v, "backend.log.attributes."+k, rep)
		}
		l.Attrs = a
	}
	return l
}

func headerValue(h model.Headers, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
