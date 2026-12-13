// Package devpeek connects a Go HTTP server to Devpeek, so each request
// captured in the browser shows what happened on the server: the handler
// that served it ("served by handlers/profile.go:112"), status, timing,
// errors, panics, database queries and log lines.
//
//	mux := http.NewServeMux()
//	mux.HandleFunc("PATCH /api/profile", updateProfile)
//	http.ListenAndServe(":8080", devpeek.Handler(mux))
//
// It is meant for local development. It sends data only to the Devpeek
// daemon on 127.0.0.1 and does nothing when Devpeek isn't running. Set
// DEVPEEK_DISABLE=1 to turn it off completely.
package devpeek

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// SpanHeader is set on every response. Devpeek reads it from the browser's
// capture to link the request to its server span exactly. It is a response
// header, so it never triggers a CORS preflight.
const SpanHeader = "X-Devpeek-Span"

// Option configures Handler and SlogHandler.
type Option func(*options)

type options struct {
	client *Client
}

// WithService names the service shown in Devpeek (default: the executable
// name, DEVPEEK_SERVICE or OTEL_SERVICE_NAME).
func WithService(name string) Option {
	return func(o *options) { o.client = NewClient(name) }
}

// WithClient uses an existing client (e.g. shared with SlogHandler).
func WithClient(c *Client) Option {
	return func(o *options) { o.client = c }
}

func buildOptions(opts []Option) options {
	var o options
	for _, f := range opts {
		f(&o)
	}
	if o.client == nil {
		o.client = DefaultClient()
	}
	return o
}

type ctxKey struct{}

// reqSpan is the server span of the request being handled.
type reqSpan struct {
	mu sync.Mutex
	span
	client *Client
}

func fromContext(ctx context.Context) *reqSpan {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(ctxKey{}).(*reqSpan)
	return s
}

// Handler wraps your router or handler. With an *http.ServeMux, Devpeek
// also reports the matched route and the handler function's file and line.
func Handler(next http.Handler, opts ...Option) http.Handler {
	o := buildOptions(opts)
	mux, _ := next.(*http.ServeMux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rs := &reqSpan{client: o.client, span: span{
			ID: newID(8), Kind: "server", Method: r.Method, Host: r.Host, Path: r.URL.Path, Start: start,
		}}
		rs.TraceID, rs.ParentID = parseTraceparent(r.Header.Get("traceparent"))
		if rs.TraceID == "" {
			rs.TraceID = newID(16)
		}
		if mux != nil {
			if h, pattern := mux.Handler(r); pattern != "" {
				rs.Route = pattern
				rs.Handler = handlerLocation(h)
			}
		}
		w.Header().Set(SpanHeader, rs.ID)
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		ctx := context.WithValue(r.Context(), ctxKey{}, rs)
		r2 := r.WithContext(ctx)

		defer func() {
			p := recover()
			rs.mu.Lock()
			if p != nil {
				if p == http.ErrAbortHandler {
					rs.Error = "aborted"
				} else {
					rs.Error = fmt.Sprintf("panic: %v", p)
					rs.Stack = string(debug.Stack())
					if loc := panicSite(); loc != "" && rs.Handler == "" {
						rs.Handler = loc
					}
					rec.status = http.StatusInternalServerError
				}
			} else if !rec.wrote && !rec.hijacked {
				rec.status = http.StatusOK
			}
			if r2.Pattern != "" {
				rs.Route = r2.Pattern
			}
			rs.Status = rec.status
			if rec.hijacked {
				rs.Status = http.StatusSwitchingProtocols
			}
			if rec.status >= 400 && rec.body.Len() > 0 {
				rs.ErrorBody = rec.body.String()
			}
			rs.Name = strings.TrimSpace(rs.Method + " " + firstNonEmpty(rs.Route, rs.Path))
			rs.DurationMs = float64(time.Since(start)) / float64(time.Millisecond)
			sp := rs.span
			rs.mu.Unlock()
			o.client.addSpan(sp)
			if p != nil {
				panic(p) // keep net/http's own panic handling
			}
		}()
		next.ServeHTTP(rec, r2)
	})
}

// RecordError attaches an error to the request being handled (shown next
// to the request in Devpeek). It is a no-op outside a wrapped handler.
func RecordError(ctx context.Context, err error) {
	rs := fromContext(ctx)
	if rs == nil || err == nil {
		return
	}
	rs.mu.Lock()
	if rs.Error == "" {
		rs.Error = err.Error()
	} else {
		rs.Error += "; " + err.Error()
	}
	if rs.Handler == "" {
		rs.Handler = callerLocation(2)
	}
	rs.mu.Unlock()
}

// Span is a unit of work inside a request: a database query, an outgoing
// call, a slow computation.
type Span struct {
	s      span
	client *Client
	once   sync.Once
}

// Span kinds for StartSpan.
const (
	KindDB       = "db"
	KindClient   = "client"
	KindInternal = "internal"
)

// StartSpan starts a child span of the current request. Call End when done:
//
//	sp := devpeek.StartSpan(ctx, devpeek.KindDB, "load user")
//	sp.SetQuery(query)
//	row := db.QueryRowContext(ctx, query, id)
//	sp.End(err)
//
// Outside a wrapped handler the span is still reported, without a parent.
func StartSpan(ctx context.Context, kind, name string) *Span {
	sp := &Span{s: span{ID: newID(8), Kind: kind, Name: name, Start: time.Now(), Handler: callerLocation(2)}}
	if rs := fromContext(ctx); rs != nil {
		rs.mu.Lock()
		sp.s.TraceID, sp.s.ParentID = rs.TraceID, rs.ID
		rs.mu.Unlock()
		sp.client = rs.client
	} else {
		sp.client = DefaultClient()
	}
	return sp
}

// SetQuery records a database statement.
func (s *Span) SetQuery(q string) { s.s.Query = q }

// SetAttr adds a key/value shown with the span.
func (s *Span) SetAttr(key, value string) {
	if s.s.Attrs == nil {
		s.s.Attrs = map[string]string{}
	}
	s.s.Attrs[key] = value
}

// End finishes the span; err (may be nil) is recorded as its error.
func (s *Span) End(err error) {
	s.once.Do(func() {
		s.s.DurationMs = float64(time.Since(s.s.Start)) / float64(time.Millisecond)
		if err != nil && !errors.Is(err, context.Canceled) {
			s.s.Error = err.Error()
		}
		s.client.addSpan(s.s)
	})
}

// Traceparent returns a W3C traceparent header value for an outgoing call
// made while handling ctx, so a downstream service using Devpeek or
// OpenTelemetry joins the same trace. Empty outside a wrapped handler.
func Traceparent(ctx context.Context) string {
	rs := fromContext(ctx)
	if rs == nil {
		return ""
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return "00-" + rs.TraceID + "-" + rs.ID + "-01"
}

// Transport wraps an http.RoundTripper (nil = http.DefaultTransport): each
// outgoing request made with a handler's context is reported as a client
// span and carries a traceparent header.
func Transport(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return roundTripper{rt}
}

type roundTripper struct{ next http.RoundTripper }

func (t roundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	rs := fromContext(r.Context())
	if rs == nil {
		return t.next.RoundTrip(r)
	}
	sp := StartSpan(r.Context(), KindClient, r.Method+" "+r.URL.Host+r.URL.Path)
	sp.s.Method, sp.s.Host, sp.s.Path = r.Method, r.URL.Host, r.URL.Path
	if r.Header.Get("traceparent") == "" {
		r = r.Clone(r.Context())
		r.Header.Set("traceparent", "00-"+sp.s.TraceID+"-"+sp.s.ID+"-01")
	}
	resp, err := t.next.RoundTrip(r)
	if resp != nil {
		sp.s.Status = resp.StatusCode
	}
	sp.End(err)
	return resp, err
}

// ---- response recorder ----

const maxErrorBody = 2048

type recorder struct {
	http.ResponseWriter
	status   int
	wrote    bool
	hijacked bool
	body     strings.Builder
}

func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.status, r.wrote = http.StatusOK, true
	}
	if r.status >= 400 && r.body.Len() < maxErrorBody {
		n := min(len(b), maxErrorBody-r.body.Len())
		r.body.Write(b[:n])
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("devpeek: underlying ResponseWriter does not support hijacking")
	}
	r.hijacked = true
	return h.Hijack()
}

// ---- helpers ----

func newID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func parseTraceparent(v string) (trace, parent string) {
	parts := strings.Split(strings.TrimSpace(v), "-")
	if len(parts) < 4 || len(parts[1]) != 32 || len(parts[2]) != 16 {
		return "", ""
	}
	return parts[1], parts[2]
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

var cwd, _ = os.Getwd()

func shortPath(file string) string {
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, file); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(file)
}

// handlerLocation returns "file.go:line (pkg.Func)" for a handler.
func handlerLocation(h http.Handler) string {
	var pc uintptr
	switch f := h.(type) {
	case http.HandlerFunc:
		pc = reflect.ValueOf(f).Pointer()
	default:
		if h == nil {
			return ""
		}
		if m, ok := reflect.TypeOf(h).MethodByName("ServeHTTP"); ok {
			pc = m.Func.Pointer()
		}
	}
	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return ""
	}
	file, line := fn.FileLine(fn.Entry())
	if strings.Contains(file, "<autogenerated>") || strings.Contains(file, filepath.Join("net", "http")) || strings.Contains(file, "net/http/") {
		return ""
	}
	return fmt.Sprintf("%s:%d (%s)", shortPath(file), line, shortFunc(fn.Name()))
}

func shortFunc(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// panicSite finds the first stack frame in your code below the panic.
func panicSite() string {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if !libraryFrame(f.Function) {
			return fmt.Sprintf("%s:%d (%s)", shortPath(f.File), f.Line, shortFunc(f.Function))
		}
		if !more {
			return ""
		}
	}
}

func callerLocation(skip int) string {
	pcs := make([]uintptr, 16)
	n := runtime.Callers(skip+1, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if !libraryFrame(f.Function) {
			return fmt.Sprintf("%s:%d (%s)", shortPath(f.File), f.Line, shortFunc(f.Function))
		}
		if !more {
			return ""
		}
	}
}

func libraryFrame(fn string) bool {
	for _, p := range []string{"runtime.", "net/http.", "github.com/dineshanjana/devpeek/middleware.", "log/slog.", "reflect.", "sync."} {
		if strings.HasPrefix(fn, p) {
			return true
		}
	}
	return fn == ""
}
