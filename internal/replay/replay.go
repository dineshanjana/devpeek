// Package replay rebuilds a captured request so it can be copied as a curl
// command or sent again (optionally edited) from the terminal.
//
// Replays are sent by the devpeek CLI process, not the browser, so they
// carry the captured cookies and headers but don't go through the page
// (no CORS, no service worker) and aren't captured by the daemon.
package replay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Header is one request header, kept in order.
type Header struct {
	Name, Value string
}

// Spec is a request to send.
type Spec struct {
	Method  string
	URL     string
	Headers []Header
	Body    string
}

// Get returns the first value of a header (case-insensitive).
func (s *Spec) Get(name string) string {
	for _, h := range s.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

// Set replaces (or adds) a header.
func (s *Spec) Set(name, value string) {
	out := s.Headers[:0:0]
	for _, h := range s.Headers {
		if !strings.EqualFold(h.Name, name) {
			out = append(out, h)
		}
	}
	s.Headers = append(out, Header{name, value})
}

// Del removes a header.
func (s *Spec) Del(name string) {
	out := s.Headers[:0:0]
	for _, h := range s.Headers {
		if !strings.EqualFold(h.Name, name) {
			out = append(out, h)
		}
	}
	s.Headers = out
}

// skipHeaders are set by the HTTP client itself or only make sense inside
// the browser.
var skipHeaders = map[string]bool{
	"host": true, "content-length": true, "connection": true, "keep-alive": true,
	"accept-encoding": true, "transfer-encoding": true, "upgrade": true, "te": true,
	"trailer": true, "proxy-connection": true, "priority": true,
	"sec-ch-ua": true, "sec-ch-ua-mobile": true, "sec-ch-ua-platform": true,
}

// FromRequest builds a Spec from a captured request. Use an unredacted
// record to get a working replay; a redacted one keeps the ‹redacted›
// placeholders. It fails if the request had a body that wasn't captured.
func FromRequest(r model.Request) (Spec, error) {
	s := Spec{Method: r.Method, URL: r.URL}
	if s.Method == "" {
		s.Method = http.MethodGet
	}
	names := make([]string, 0, len(r.RequestHeaders))
	for k := range r.RequestHeaders {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	for _, k := range names {
		lk := strings.ToLower(k)
		if skipHeaders[lk] || strings.HasPrefix(lk, ":") {
			continue
		}
		s.Headers = append(s.Headers, Header{k, r.RequestHeaders[k]})
	}
	b := r.RequestBody
	switch b.State {
	case model.BodyNone, model.BodyEmpty:
	case model.BodyCaptured:
		if b.Base64 {
			return s, errors.New("the request body is binary; replaying binary bodies isn't supported yet")
		}
		if b.Truncated {
			return s, errors.New("the request body was truncated when captured, so it can't be replayed as is (use --edit or --data)")
		}
		s.Body = b.Text
	default:
		return s, fmt.Errorf("the request body wasn't captured (%s), so a replay would send no body (use --edit or --data)", b.State)
	}
	return s, nil
}

// ---- editable text format ----

// Format renders a Spec as an editable HTTP message:
//
//	PATCH http://localhost:8080/api/profile
//	Content-Type: application/json
//
//	{"dob": "1995-12-10"}
func Format(s Spec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", s.Method, s.URL)
	for _, h := range s.Headers {
		fmt.Fprintf(&b, "%s: %s\n", h.Name, h.Value)
	}
	b.WriteString("\n")
	b.WriteString(s.Body)
	return b.String()
}

// Parse reads the Format text back. Lines starting with "#" before the
// request line are comments.
func Parse(text string) (Spec, error) {
	text = strings.TrimPrefix(text, "\ufeff") // editors like Notepad may add a BOM
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64*1024), 64<<20)
	var s Spec
	// request line
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		method, rest, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.TrimSpace(rest) == "" {
			return s, fmt.Errorf("first line must be \"METHOD URL\", got %q", line)
		}
		s.Method = strings.ToUpper(method)
		s.URL = strings.TrimSpace(rest)
		if u, err := url.Parse(s.URL); err != nil || u.Scheme == "" || u.Host == "" {
			return s, fmt.Errorf("invalid URL %q", s.URL)
		}
		break
	}
	if s.Method == "" {
		return s, errors.New("the request is empty")
	}
	// headers until a blank line
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return s, fmt.Errorf("invalid header line %q (expected \"Name: value\")", line)
		}
		s.Headers = append(s.Headers, Header{strings.TrimSpace(name), strings.TrimSpace(value)})
	}
	// The body is everything after the blank line, byte for byte (so CRLF in
	// multipart bodies survives); find it in the original text.
	if i := bodyOffset(text); i >= 0 {
		s.Body = text[i:]
	}
	return s, nil
}

// bodyOffset returns the index just after the first blank line that follows
// the request line, or -1.
func bodyOffset(text string) int {
	pos := 0
	seenRequestLine := false
	for pos < len(text) {
		end := strings.IndexByte(text[pos:], '\n')
		var line string
		next := len(text)
		if end >= 0 {
			line = text[pos : pos+end]
			next = pos + end + 1
		} else {
			line = text[pos:]
		}
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if !seenRequestLine {
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				seenRequestLine = true
			}
		} else if trimmed == "" {
			return next
		}
		pos = next
	}
	return -1
}

// ---- sending ----

// Result is the outcome of a replay.
type Result struct {
	Status     int
	StatusText string
	Proto      string
	Headers    http.Header
	Body       []byte
	Truncated  bool
	Duration   time.Duration
}

// MaxResponseBytes caps how much of a replayed response is read.
const MaxResponseBytes = 10 << 20

// Send performs the request. Redirects are not followed, so the result
// matches what the browser's request got first.
func Send(ctx context.Context, s Spec, timeout time.Duration) (*Result, error) {
	var body io.Reader
	if s.Body != "" {
		body = strings.NewReader(s.Body)
	}
	req, err := http.NewRequestWithContext(ctx, s.Method, s.URL, body)
	if err != nil {
		return nil, err
	}
	for _, h := range s.Headers {
		if strings.EqualFold(h.Name, "host") {
			req.Host = h.Value
			continue
		}
		req.Header.Add(h.Name, h.Value)
	}
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	res := &Result{
		Status: resp.StatusCode, StatusText: strings.TrimSpace(strings.TrimPrefix(resp.Status, fmt.Sprint(resp.StatusCode))),
		Proto: resp.Proto, Headers: resp.Header, Duration: time.Since(start),
	}
	if len(data) > MaxResponseBytes {
		data, res.Truncated = data[:MaxResponseBytes], true
	}
	res.Body = data
	if err != nil && !errors.Is(err, io.EOF) {
		return res, fmt.Errorf("reading response: %w", err)
	}
	return res, nil
}

// SafeMethod reports whether re-sending the method should have no side
// effects (so no confirmation is needed).
func SafeMethod(m string) bool {
	switch strings.ToUpper(m) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// IsText reports whether a body is worth printing as text.
func IsText(contentType string, body []byte) bool {
	ct := strings.ToLower(contentType)
	for _, t := range []string{"json", "text/", "xml", "javascript", "x-www-form-urlencoded", "x-component", "graphql"} {
		if strings.Contains(ct, t) {
			return true
		}
	}
	if ct != "" {
		return false
	}
	return !bytes.ContainsRune(body, 0)
}
