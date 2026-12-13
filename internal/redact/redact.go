// Package redact hides secrets in captured data before it leaves the
// daemon, while keeping as much diagnostic value as possible (e.g. a JWT's
// expiry stays visible, its signature does not).
package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Options configures a Redactor.
type Options struct {
	Headers     []string
	JSONFields  []string
	QueryParams []string
	JWTSummary  bool
	Now         func() time.Time
	// Patterns are custom rules applied to every text value.
	Patterns []Pattern
}

// Pattern hides every match of Re as ‹redacted Name›.
type Pattern struct {
	Name string
	Re   *regexp.Regexp
}

// CompilePattern checks and compiles a custom rule.
func CompilePattern(name, expr string) (Pattern, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "custom"
	}
	if strings.ContainsAny(name, "‹›") || len(name) > 40 {
		return Pattern{}, fmt.Errorf("redaction pattern name %q: at most 40 characters, no ‹›", name)
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return Pattern{}, fmt.Errorf("redaction pattern %q: %w", name, err)
	}
	if re.MatchString("") {
		return Pattern{}, fmt.Errorf("redaction pattern %q matches empty text; it would hide nothing useful", name)
	}
	return Pattern{Name: name, Re: re}, nil
}

// Redactor applies redaction rules. It is safe for concurrent use.
type Redactor struct {
	headers  map[string]bool
	fields   map[string]bool
	params   map[string]bool
	jwt      bool
	now      func() time.Time
	patterns []Pattern
}

// New creates a Redactor.
func New(o Options) *Redactor {
	r := &Redactor{headers: set(o.Headers), fields: set(o.JSONFields), params: set(o.QueryParams), jwt: o.JWTSummary, now: o.Now, patterns: o.Patterns}
	if r.now == nil {
		r.now = time.Now
	}
	return r
}

func set(list []string) map[string]bool {
	m := map[string]bool{}
	for _, v := range list {
		m[normalizeKey(v)] = true
	}
	return m
}

func normalizeKey(k string) string {
	return strings.ToLower(strings.NewReplacer("-", "_").Replace(strings.TrimSpace(k)))
}

// Report collects the paths of redacted fields.
type Report struct{ paths map[string]bool }

func (rep *Report) add(path string) {
	if rep == nil {
		return
	}
	if rep.paths == nil {
		rep.paths = map[string]bool{}
	}
	rep.paths[path] = true
}

// Paths returns the sorted list of redacted field paths.
func (rep *Report) Paths() []string {
	if rep == nil {
		return nil
	}
	out := make([]string, 0, len(rep.paths))
	for p := range rep.paths {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Request returns a redacted copy of r. prefix is prepended to report paths
// (e.g. "" or "items[3].").
func (rd *Redactor) Request(r model.Request, rep *Report) model.Request {
	r.URL = rd.URL(r.URL, "url", rep)
	if len(r.Query) > 0 {
		q := make(map[string][]string, len(r.Query))
		for k, vals := range r.Query {
			nv := make([]string, len(vals))
			for i, v := range vals {
				if rd.params[normalizeKey(k)] {
					nv[i] = mask(v)
					rep.add("query." + k)
				} else {
					nv[i] = rd.Text(v, "query."+k, rep)
				}
			}
			q[k] = nv
		}
		r.Query = q
	}
	r.RequestHeaders = rd.Headers(r.RequestHeaders, "request.headers", rep)
	r.ResponseHeaders = rd.Headers(r.ResponseHeaders, "response.headers", rep)
	r.RequestBody = rd.Body(r.RequestBody, "request.body", rep)
	r.ResponseBody = rd.Body(r.ResponseBody, "response.body", rep)
	if len(r.Redirects) > 0 {
		reds := make([]model.Redirect, len(r.Redirects))
		for i, h := range r.Redirects {
			p := fmt.Sprintf("redirects[%d]", i)
			h.URL = rd.URL(h.URL, p+".url", rep)
			h.Location = rd.URL(h.Location, p+".location", rep)
			h.ResponseHeaders = rd.Headers(h.ResponseHeaders, p+".response_headers", rep)
			reds[i] = h
		}
		r.Redirects = reds
	}
	if r.Failure != nil {
		f := *r.Failure
		f.ErrorText = rd.Text(f.ErrorText, "failure", rep)
		r.Failure = &f
	}
	return r
}

// Console returns a redacted copy of a console entry.
func (rd *Redactor) Console(e model.ConsoleEntry, rep *Report) model.ConsoleEntry {
	e.Text = rd.Text(e.Text, "console.text", rep)
	e.URL = rd.URL(e.URL, "console.url", rep)
	return e
}

// Headers redacts sensitive headers and secret patterns in other headers.
func (rd *Redactor) Headers(h model.Headers, path string, rep *Report) model.Headers {
	if len(h) == 0 {
		return h
	}
	out := make(model.Headers, len(h))
	for k, v := range h {
		lk := strings.ToLower(k)
		p := path + "." + lk
		switch {
		case lk == "cookie":
			out[k] = redactCookieHeader(v)
			rep.add(p)
		case lk == "set-cookie":
			out[k] = redactSetCookie(v)
			rep.add(p)
		case lk == "authorization" || lk == "proxy-authorization":
			out[k] = rd.authValue(v)
			rep.add(p)
		case rd.headers[normalizeKey(k)] || rd.headers[lk]:
			out[k] = rd.secretValue(v)
			rep.add(p)
		case lk == "location" || lk == "referer" || lk == "content-location":
			out[k] = rd.URL(v, p, rep)
		default:
			out[k] = rd.Text(v, p, rep)
		}
	}
	return out
}

// URL redacts sensitive query parameters and secret patterns in a URL.
func (rd *Redactor) URL(raw, path string, rep *Report) string {
	if raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		if u != nil && u.User != nil {
			if _, hasPw := u.User.Password(); hasPw {
				u.User = url.UserPassword(u.User.Username(), "redacted")
				rep.add(path)
				return u.String()
			}
		}
		return rd.Text(raw, path, rep)
	}
	changed := false
	if u.User != nil {
		if _, hasPw := u.User.Password(); hasPw {
			u.User = url.UserPassword(u.User.Username(), "redacted")
			changed = true
		}
	}
	// Rewrite the raw query manually to keep parameter order.
	parts := strings.Split(u.RawQuery, "&")
	for i, part := range parts {
		name, _, found := strings.Cut(part, "=")
		dn, _ := url.QueryUnescape(name)
		if found && rd.params[normalizeKey(dn)] {
			parts[i] = name + "=" + url.QueryEscape("‹redacted›")
			changed = true
		}
	}
	if changed {
		u.RawQuery = strings.Join(parts, "&")
		rep.add(path)
	}
	return rd.Text(u.String(), path, rep)
}

// Body redacts JSON, form and multipart fields and secret patterns in a
// captured body.
func (rd *Redactor) Body(b model.Body, path string, rep *Report) model.Body {
	if b.State != model.BodyCaptured || b.Base64 || b.Text == "" {
		return b
	}
	trim := strings.TrimSpace(b.Text)
	if (strings.HasPrefix(trim, "{") || strings.HasPrefix(trim, "[")) && !b.Truncated {
		if out, ok := rd.jsonBody(trim, path, rep); ok {
			b.Text = out
			return b
		}
	}
	if strings.HasPrefix(b.Text, "--") {
		if out, ok := rd.multipartBody(b.Text, path, rep); ok {
			b.Text = out
			return b
		}
	}
	if strings.Contains(b.Text, "=") && !strings.ContainsAny(trim[:min(len(trim), 1)], "<{[") {
		if out, ok := rd.formBody(b.Text, path, rep); ok {
			b.Text = out
			return b
		}
	}
	b.Text = rd.Text(b.Text, path, rep)
	return b
}

func (rd *Redactor) formBody(s, path string, rep *Report) (string, bool) {
	if strings.ContainsAny(s, "\n{}") {
		return "", false
	}
	parts := strings.Split(s, "&")
	changed := false
	for i, part := range parts {
		name, _, found := strings.Cut(part, "=")
		dn, _ := url.QueryUnescape(name)
		if found && rd.fields[normalizeKey(dn)] {
			parts[i] = name + "=" + url.QueryEscape("‹redacted›")
			rep.add(path + "." + dn)
			changed = true
		}
	}
	if !changed {
		return "", false
	}
	return rd.Text(strings.Join(parts, "&"), path, rep), true
}

// ---- secret patterns ----

var (
	jwtRe    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{8,}`)
	bearerRe = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{12,}`)
	keyRes   = []*regexp.Regexp{
		regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}`),
		regexp.MustCompile(`\b[sr]k_(?:live|test)_[0-9A-Za-z]{16,}`),
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{30,}`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
		regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	}
)

// Text redacts known secret patterns (JWTs, bearer tokens, API keys).
func (rd *Redactor) Text(s, path string, rep *Report) string {
	if s == "" {
		return s
	}
	orig := s
	s = bearerRe.ReplaceAllStringFunc(s, func(m string) string {
		return "Bearer " + rd.tokenSummary(strings.TrimSpace(m[len("bearer"):]))
	})
	s = jwtRe.ReplaceAllStringFunc(s, func(m string) string { return rd.jwtSummary(m) })
	for _, re := range keyRes {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			return fmt.Sprintf("‹redacted key · %s… · %d chars›", m[:min(len(m), 4)], len(m))
		})
	}
	if len(rd.patterns) > 0 {
		s = outsideMarkers(s, func(part string) string {
			for _, p := range rd.patterns {
				part = p.Re.ReplaceAllString(part, "‹redacted "+strings.ReplaceAll(p.Name, "$", "$$")+"›")
			}
			return part
		})
	}
	if s != orig {
		rep.add(path)
	}
	return s
}

// outsideMarkers applies fn to the text between ‹…› redaction markers, so
// custom patterns never rewrite an earlier redaction.
func outsideMarkers(s string, fn func(string) string) string {
	const open = "‹redacted"
	if !strings.Contains(s, open) {
		return fn(s)
	}
	var b strings.Builder
	for s != "" {
		i := strings.Index(s, open)
		j := -1
		if i >= 0 {
			j = strings.Index(s[i:], "›")
		}
		if i < 0 || j < 0 {
			b.WriteString(fn(s)) // no (complete) marker left: everything is plain text
			break
		}
		j += i + len("›")
		b.WriteString(fn(s[:i]))
		b.WriteString(s[i:j])
		s = s[j:]
	}
	return b.String()
}

func (rd *Redactor) authValue(v string) string {
	scheme, cred, found := strings.Cut(strings.TrimSpace(v), " ")
	if !found {
		return rd.secretValue(v)
	}
	switch strings.ToLower(scheme) {
	case "bearer":
		return scheme + " " + rd.tokenSummary(strings.TrimSpace(cred))
	case "basic":
		if dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cred)); err == nil {
			if user, _, ok := strings.Cut(string(dec), ":"); ok {
				return fmt.Sprintf("Basic ‹redacted · user %q›", user)
			}
		}
		return "Basic ‹redacted›"
	default:
		return scheme + " " + mask(cred)
	}
}

func (rd *Redactor) secretValue(v string) string {
	if jwtRe.MatchString(v) {
		return jwtRe.ReplaceAllStringFunc(v, rd.jwtSummary)
	}
	return mask(v)
}

func (rd *Redactor) tokenSummary(tok string) string {
	if jwtRe.MatchString(tok) {
		return rd.jwtSummary(tok)
	}
	return mask(tok)
}

func mask(v string) string {
	if v == "" {
		return v
	}
	return fmt.Sprintf("‹redacted · %d chars›", len(v))
}

// jwtSummary replaces a JWT with its non-secret, diagnostic claims.
func (rd *Redactor) jwtSummary(tok string) string {
	if !rd.jwt {
		return "‹redacted JWT›"
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return "‹redacted JWT›"
	}
	var header struct {
		Alg string `json:"alg"`
	}
	var claims map[string]any
	if b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[0], "=")); err == nil {
		_ = json.Unmarshal(b, &header)
	}
	if b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "=")); err == nil {
		_ = json.Unmarshal(b, &claims)
	}
	items := []string{"redacted JWT"}
	if header.Alg != "" {
		items = append(items, "alg "+header.Alg)
	}
	if iss, ok := claims["iss"].(string); ok && len(iss) <= 80 {
		items = append(items, "iss "+iss)
	}
	switch aud := claims["aud"].(type) {
	case string:
		items = append(items, "aud "+aud)
	case []any:
		var a []string
		for _, x := range aud {
			if s, ok := x.(string); ok {
				a = append(a, s)
			}
		}
		items = append(items, "aud "+strings.Join(a, ","))
	}
	if exp, ok := claims["exp"].(float64); ok {
		t := time.Unix(int64(exp), 0).UTC()
		status := "valid"
		if rd.now().After(t) {
			status = "EXPIRED"
		}
		items = append(items, "exp "+t.Format(time.RFC3339), status)
	}
	return "‹" + strings.Join(items, " · ") + "›"
}

func redactCookieHeader(v string) string {
	parts := strings.Split(v, ";")
	for i, p := range parts {
		name, val, found := strings.Cut(strings.TrimSpace(p), "=")
		if !found {
			parts[i] = " " + mask(strings.TrimSpace(p))
			continue
		}
		parts[i] = " " + name + "=" + mask(val)
	}
	return strings.TrimSpace(strings.Join(parts, ";"))
}

// redactSetCookie hides cookie values but keeps names and attributes
// (Path, SameSite, Secure, Expires...), which are what cookie bugs are about.
func redactSetCookie(v string) string {
	lines := strings.Split(v, "\n")
	for i, line := range lines {
		attrs := strings.Split(line, ";")
		if name, val, found := strings.Cut(strings.TrimSpace(attrs[0]), "="); found {
			attrs[0] = name + "=" + mask(val)
		} else {
			attrs[0] = mask(attrs[0])
		}
		lines[i] = strings.Join(attrs, ";")
	}
	return strings.Join(lines, "\n")
}

// ---- order-preserving JSON redaction ----

func (rd *Redactor) jsonBody(s, path string, rep *Report) (string, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var buf bytes.Buffer
	if err := rd.walk(dec, &buf, path, false, rep); err != nil {
		return "", false
	}
	if dec.More() {
		return "", false
	}
	return buf.String(), true
}

func writeJSON(buf *bytes.Buffer, v any) {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	buf.Truncate(buf.Len() - 1) // drop newline added by Encode
}

// walk copies one JSON value from dec to buf, redacting as it goes. If
// secret is true the value belongs to a sensitive key and is masked.
func (rd *Redactor) walk(dec *json.Decoder, buf *bytes.Buffer, path string, secret bool, rep *Report) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			buf.WriteByte('{')
			first := true
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k, _ := kt.(string)
				if !first {
					buf.WriteByte(',')
				}
				first = false
				writeJSON(buf, k)
				buf.WriteByte(':')
				child := path + "." + k
				sensitive := rd.fields[normalizeKey(k)]
				if err := rd.walk(dec, buf, child, secret || sensitive, rep); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil { // '}'
				return err
			}
			buf.WriteByte('}')
		case '[':
			buf.WriteByte('[')
			i := 0
			for dec.More() {
				if i > 0 {
					buf.WriteByte(',')
				}
				if err := rd.walk(dec, buf, fmt.Sprintf("%s[%d]", path, i), secret, rep); err != nil {
					return err
				}
				i++
			}
			if _, err := dec.Token(); err != nil { // ']'
				return err
			}
			buf.WriteByte(']')
		}
	case string:
		if secret {
			writeJSON(buf, rd.secretValue(t))
			rep.add(path)
		} else {
			writeJSON(buf, rd.Text(t, path, rep))
		}
	case json.Number:
		if secret {
			writeJSON(buf, mask(t.String()))
			rep.add(path)
		} else {
			buf.WriteString(t.String())
		}
	case bool:
		writeJSON(buf, t)
	case nil:
		buf.WriteString("null")
	}
	return nil
}

// Field redacts one structured log attribute: the whole value if its key is
// a sensitive field name (password, token…), otherwise secret patterns in it.
func (rd *Redactor) Field(key, value, path string, rep *Report) string {
	if value == "" {
		return value
	}
	if rd.fields[normalizeKey(key)] || rd.headers[strings.ToLower(key)] {
		rep.add(path)
		return rd.secretValue(value)
	}
	return rd.LogText(value, path, rep)
}

// kvSecretRe finds "password=…", "token: …" and similar pairs in free text
// such as plain log lines.
var kvSecretRe = regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|client_secret|token|access_token|refresh_token|api[_-]?key|apikey|authorization|cookie|session)(["']?\s*[=:]\s*["']?)([^\s"',;&]+)`)

// LogText redacts a free-text log line: secret patterns plus key=value pairs
// whose key looks sensitive.
func (rd *Redactor) LogText(s, path string, rep *Report) string {
	s = rd.Text(s, path, rep)
	out := kvSecretRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := kvSecretRe.FindStringSubmatch(m)
		if strings.HasPrefix(sub[3], "‹redacted") || strings.EqualFold(sub[3], "Bearer") {
			return m
		}
		return sub[1] + sub[2] + "‹redacted›"
	})
	if out != s {
		rep.add(path)
	}
	return out
}
