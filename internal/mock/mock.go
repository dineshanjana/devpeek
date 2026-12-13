// Package mock serves captured responses as a local mock API, so a
// frontend keeps working while the backend is down, and so loading and
// error states can be tested with injected latency and failures.
package mock

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/apispec"
	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/schema"
)

// Options control the mock server.
type Options struct {
	Latency    time.Duration // added to every response
	Jitter     time.Duration // plus a random 0..Jitter
	FailRate   float64       // 0..1: share of requests answered with FailStatus
	FailStatus int           // default 500
	// Force serves a status for a route: "PATCH /api/profile" -> 503.
	// Routes use Devpeek patterns (/api/users/:id) or concrete paths.
	Force map[string]int
	Log   io.Writer
	// Rand returns a number in [0,1); tests replace it.
	Rand func() float64
}

type entry struct {
	id       uint64
	method   string
	pattern  string
	path     string
	query    string
	gqlOp    string // GraphQL operationName, if any
	status   int
	ctype    string
	body     []byte
	captured bool
}

// Server is an http.Handler serving captured responses.
type Server struct {
	o       Options
	entries map[string][]*entry // method + " " + pattern -> newest last
	mu      sync.Mutex
}

// Route is one mocked endpoint.
type Route struct {
	Method   string `json:"method"`
	Pattern  string `json:"pattern"`
	Statuses []int  `json:"statuses"`
	Calls    int    `json:"recorded"`
}

// New builds a mock from captured requests (oldest first).
func New(reqs []model.Request, o Options) *Server {
	if o.FailStatus == 0 {
		o.FailStatus = http.StatusInternalServerError
	}
	if o.Rand == nil {
		o.Rand = rand.Float64
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	s := &Server{o: o, entries: map[string][]*entry{}}
	for i := range reqs {
		r := &reqs[i]
		if ok, _ := apispec.Usable(r); !ok {
			continue
		}
		e := &entry{id: r.ID, method: r.Method, pattern: endpoints.Pattern(r.Path), path: r.Path, status: r.Status, gqlOp: gqlOperation(r.RequestBody.Text)}
		if u := strings.SplitN(r.URL, "?", 2); len(u) == 2 {
			e.query = u[1]
		}
		e.ctype = apispec.Header(r.ResponseHeaders, "Content-Type")
		if e.ctype == "" {
			e.ctype = r.MIMEType
		}
		b := r.ResponseBody
		if b.State == model.BodyCaptured && !b.Truncated {
			e.captured = true
			if b.Base64 {
				e.body, _ = base64.StdEncoding.DecodeString(b.Text)
			} else {
				e.body = []byte(b.Text)
			}
		} else if b.State == model.BodyEmpty {
			e.captured = true
		}
		k := e.method + " " + e.pattern
		s.entries[k] = append(s.entries[k], e)
	}
	return s
}

// gqlOperation returns the operationName of a GraphQL request body, so
// different queries to /graphql get different responses.
func gqlOperation(body string) string {
	if !strings.Contains(body, "operationName") {
		return ""
	}
	var v struct {
		OperationName string `json:"operationName"`
	}
	_ = json.Unmarshal([]byte(body), &v)
	return v.OperationName
}

// Routes lists the mocked endpoints.
func (s *Server) Routes() []Route {
	var out []Route
	for _, es := range s.entries {
		r := Route{Method: es[0].method, Pattern: es[0].pattern, Calls: len(es)}
		seen := map[int]bool{}
		for _, e := range es {
			if !seen[e.status] {
				seen[e.status] = true
				r.Statuses = append(r.Statuses, e.status)
			}
		}
		sort.Ints(r.Statuses)
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pattern != out[j].Pattern {
			return out[i].Pattern < out[j].Pattern
		}
		return out[i].Method < out[j].Method
	})
	return out
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	cors(w, r)
	if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pattern := endpoints.Pattern(r.URL.Path)
	route := r.Method + " " + pattern
	es := s.entries[route]

	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
	}
	if op := gqlOperation(string(body)); op != "" {
		var same []*entry
		for _, e := range es {
			if e.gqlOp == op {
				same = append(same, e)
			}
		}
		if len(same) > 0 {
			es = same
		}
	}
	if len(es) == 0 {
		s.notFound(w, r, start)
		return
	}

	if !s.wait(r.Context()) {
		return
	}
	status, forced := s.forced(r.Method, r.URL.Path, pattern)
	var e *entry
	switch {
	case forced:
		e = pick(es, r, func(x *entry) bool { return x.status == status })
		if e == nil {
			s.synthetic(w, r, status, "forced by --fail", start)
			return
		}
	case s.o.FailRate > 0 && s.rand() < s.o.FailRate:
		e = pick(es, r, func(x *entry) bool { return x.status == s.o.FailStatus })
		if e == nil {
			s.synthetic(w, r, s.o.FailStatus, "injected failure (--fail-rate)", start)
			return
		}
	default:
		e = pick(es, r, func(x *entry) bool { return x.status >= 200 && x.status < 300 })
		if e == nil {
			e = pick(es, r, func(*entry) bool { return true }) // only failures were captured
		}
	}
	if e.ctype != "" {
		w.Header().Set("Content-Type", e.ctype)
	}
	w.Header().Set("X-Devpeek-Mock", "request #"+strconv.FormatUint(e.id, 10))
	if !e.captured {
		w.Header().Set("X-Devpeek-Mock-Note", "the response body was not captured")
	}
	w.WriteHeader(e.status)
	if r.Method != http.MethodHead && e.status != http.StatusNoContent && e.status != http.StatusNotModified {
		_, _ = w.Write(e.body)
	}
	s.logf("%s %s → %d  (#%d)  %s", r.Method, r.URL.RequestURI(), e.status, e.id, time.Since(start).Round(time.Millisecond))
}

// pick prefers an entry for the exact path and query, then the exact
// path, then the newest for the pattern.
func pick(es []*entry, r *http.Request, ok func(*entry) bool) *entry {
	var byPath, newest *entry
	for i := len(es) - 1; i >= 0; i-- {
		e := es[i]
		if !ok(e) {
			continue
		}
		if e.path == r.URL.Path && e.query == r.URL.RawQuery {
			return e
		}
		if byPath == nil && e.path == r.URL.Path {
			byPath = e
		}
		if newest == nil {
			newest = e
		}
	}
	if byPath != nil {
		return byPath
	}
	return newest
}

func (s *Server) forced(method, path, pattern string) (int, bool) {
	for k, st := range s.o.Force {
		m, p, ok := strings.Cut(strings.TrimSpace(k), " ")
		if !ok {
			continue
		}
		if !strings.EqualFold(m, method) && m != "*" {
			continue
		}
		p = strings.TrimSpace(p)
		if p == path || p == pattern || endpoints.Pattern(p) == pattern || openAPIToPattern(p) == pattern {
			return st, true
		}
	}
	return 0, false
}

// openAPIToPattern: /api/users/{userId} -> /api/users/:id.
func openAPIToPattern(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") || strings.HasPrefix(s, ":") {
			segs[i] = ":id"
		}
	}
	return strings.Join(segs, "/")
}

func (s *Server) wait(ctx context.Context) bool {
	d := s.o.Latency
	if s.o.Jitter > 0 {
		d += time.Duration(s.rand() * float64(s.o.Jitter))
	}
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *Server) rand() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.o.Rand()
}

func (s *Server) synthetic(w http.ResponseWriter, r *http.Request, status int, why string, start time.Time) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Devpeek-Mock", why)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(status), "devpeek_mock": why})
	s.logf("%s %s → %d  (%s)  %s", r.Method, r.URL.RequestURI(), status, why, time.Since(start).Round(time.Millisecond))
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request, start time.Time) {
	var known []string
	for _, rt := range s.Routes() {
		known = append(known, rt.Method+" "+rt.Pattern)
		if len(known) >= 30 {
			break
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Devpeek-Mock", "no recorded response")
	w.WriteHeader(http.StatusNotFound)
	b, _ := json.Marshal(schema.NewMap().
		Set("error", fmt.Sprintf("devpeek mock: no recorded response for %s %s", r.Method, r.URL.Path)).
		Set("hint", "use this endpoint in the browser while Devpeek records, then restart the mock").
		Set("known_routes", known))
	_, _ = w.Write(b)
	s.logf("%s %s → 404  (not recorded)  %s", r.Method, r.URL.RequestURI(), time.Since(start).Round(time.Millisecond))
}

func (s *Server) logf(format string, args ...any) {
	fmt.Fprintf(s.o.Log, format+"\n", args...)
}

// cors allows any local frontend to call the mock, with credentials.
func cors(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	if o := r.Header.Get("Origin"); o != "" {
		h.Set("Access-Control-Allow-Origin", o)
		h.Set("Access-Control-Allow-Credentials", "true")
		h.Add("Vary", "Origin")
	} else {
		h.Set("Access-Control-Allow-Origin", "*")
	}
	if m := r.Header.Get("Access-Control-Request-Method"); m != "" {
		h.Set("Access-Control-Allow-Methods", m)
	}
	if hs := r.Header.Get("Access-Control-Request-Headers"); hs != "" {
		h.Set("Access-Control-Allow-Headers", hs)
	}
	h.Set("Access-Control-Expose-Headers", "*")
	h.Set("Access-Control-Max-Age", "600")
}
