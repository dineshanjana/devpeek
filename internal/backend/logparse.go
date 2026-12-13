package backend

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ParseLine turns one line of a server's output into a Log. It understands
// JSON logs (slog, zap, zerolog, logrus, pino, bunyan), logfmt / slog text,
// Go's log package and common access-log formats; anything else is kept as
// plain text with a level guessed from keywords.
func ParseLine(line string, now time.Time) Log {
	clean := strings.TrimRight(StripANSI(line), "\r\n")
	l := Log{Time: now, Message: clean}
	trimmed := strings.TrimSpace(clean)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			fromFields(&l, flatten(obj), now)
			return l
		}
	}
	if kv := parseLogfmt(trimmed); len(kv) >= 2 && (kv["msg"] != "" || kv["level"] != "" || kv["message"] != "") {
		fromFields(&l, kv, now)
		return l
	}
	plain(&l, trimmed, now)
	return l
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// StripANSI removes terminal colour codes.
func StripANSI(s string) string {
	if !strings.Contains(s, "\x1b") {
		return s
	}
	return ansiRe.ReplaceAllString(s, "")
}

func flatten(obj map[string]any) map[string]string {
	out := map[string]string{}
	var walk func(prefix string, v any, depth int)
	walk = func(prefix string, v any, depth int) {
		switch x := v.(type) {
		case map[string]any:
			if depth >= 3 {
				b, _ := json.Marshal(x)
				out[prefix] = string(b)
				return
			}
			for k, vv := range x {
				key := k
				if prefix != "" {
					key = prefix + "." + k
				}
				walk(key, vv, depth+1)
			}
		case string:
			out[prefix] = x
		case float64:
			if x == math.Trunc(x) && math.Abs(x) < 1e15 {
				out[prefix] = strconv.FormatInt(int64(x), 10)
			} else {
				out[prefix] = strconv.FormatFloat(x, 'f', -1, 64)
			}
		case bool:
			out[prefix] = strconv.FormatBool(x)
		case nil:
		default:
			b, _ := json.Marshal(x)
			out[prefix] = string(b)
		}
	}
	walk("", obj, 0)
	return out
}

var (
	timeKeys    = []string{"time", "ts", "timestamp", "@timestamp", "t", "datetime", "date"}
	levelKeys   = []string{"level", "lvl", "severity", "log.level", "levelname", "loglevel"}
	msgKeys     = []string{"msg", "message", "event", "text"}
	traceKeys   = []string{"trace_id", "traceid", "traceId", "trace.id", "dd.trace_id", "otel.trace_id", "logging.googleapis.com/trace"}
	spanKeys    = []string{"span_id", "spanid", "spanId", "span.id", "dd.span_id", "otel.span_id"}
	methodKeys  = []string{"method", "http.method", "http.request.method", "req.method", "request.method", "http_method"}
	pathKeys    = []string{"path", "url.path", "http.path", "http.target", "uri", "url", "req.url", "request.url", "request.path", "http.url", "route"}
	statusKeys  = []string{"status", "status_code", "statusCode", "http.status_code", "http.response.status_code", "res.statusCode", "response.status", "http_status"}
	consumedSet = map[string]bool{}
)

func init() {
	for _, ks := range [][]string{timeKeys, levelKeys, msgKeys, traceKeys, spanKeys} {
		for _, k := range ks {
			consumedSet[k] = true
		}
	}
}

func pick(kv map[string]string, keys []string) (string, string) {
	for _, k := range keys {
		if v, ok := kv[k]; ok && v != "" {
			return k, v
		}
	}
	return "", ""
}

func fromFields(l *Log, kv map[string]string, now time.Time) {
	if _, v := pick(kv, timeKeys); v != "" {
		if t, ok := parseTime(v); ok {
			l.Time = t
		}
	}
	if _, v := pick(kv, levelKeys); v != "" {
		l.Level = NormalizeLevel(v)
	}
	if _, v := pick(kv, msgKeys); v != "" {
		l.Message = v
	} else {
		l.Message = ""
	}
	_, l.TraceID = pick(kv, traceKeys)
	_, l.SpanID = pick(kv, spanKeys)
	if _, m := pick(kv, methodKeys); isHTTPMethod(m) {
		l.Method = strings.ToUpper(m)
	}
	if _, p := pick(kv, pathKeys); p != "" {
		l.Path = pathOnly(p)
	}
	if _, s := pick(kv, statusKeys); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 100 && n <= 599 {
			l.Status = n
		}
	}
	attrs := map[string]string{}
	for k, v := range kv {
		if !consumedSet[k] {
			attrs[k] = v
		}
	}
	if len(attrs) > 0 {
		l.Attrs = attrs
	}
	if l.Message == "" {
		if e := attrs["error"]; e != "" {
			l.Message = e
		} else if e := attrs["err"]; e != "" {
			l.Message = e
		}
	}
	if l.Level == "" {
		l.Level = guessLevel(l.Message)
	}
}

// parseTime accepts RFC 3339 and common variants, and Unix seconds or
// milliseconds.
func parseTime(v string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999", "2006/01/02 15:04:05.999999"} {
		if t, err := time.Parse(layout, v); err == nil {
			if !strings.ContainsAny(layout, "Z") {
				t, _ = time.ParseInLocation(layout, v, time.Local)
			}
			return t, true
		}
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil && f > 1e9 {
		switch {
		case f > 1e17: // nanoseconds
			return time.Unix(0, int64(f)), true
		case f > 1e14: // microseconds
			return time.UnixMicro(int64(f)), true
		case f > 1e11: // milliseconds (pino, bunyan)
			return time.UnixMilli(int64(f)), true
		default: // seconds (zap)
			sec, frac := math.Modf(f)
			return time.Unix(int64(sec), int64(frac*1e9)), true
		}
	}
	return time.Time{}, false
}

// parseLogfmt parses a line made only of key=value pairs (values may be
// double-quoted). It returns nil for anything else.
func parseLogfmt(s string) map[string]string {
	kv := map[string]string{}
	i := 0
	for {
		for i < len(s) && s[i] == ' ' {
			i++
		}
		if i >= len(s) {
			return kv
		}
		start := i
		for i < len(s) && s[i] != '=' && s[i] != ' ' && s[i] != '"' {
			i++
		}
		if i >= len(s) || s[i] != '=' || i == start {
			return nil // a bare word: not logfmt
		}
		key := s[start:i]
		i++
		if i < len(s) && s[i] == '"' {
			i++
			var b strings.Builder
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) {
					i++
					switch s[i] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					default:
						b.WriteByte(s[i])
					}
				} else {
					b.WriteByte(s[i])
				}
				i++
			}
			if i >= len(s) {
				return nil // unterminated quote
			}
			i++
			kv[key] = b.String()
			continue
		}
		vs := i
		for i < len(s) && s[i] != ' ' {
			i++
		}
		kv[key] = s[vs:i]
	}
}

var (
	stdLogRe    = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)?)\s+(.*)$`)
	isoPrefixRe = regexp.MustCompile(`^\[?(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?)\]?\s+(.*)$`)
	levelWordRe = regexp.MustCompile(`(?i)^\[?(trace|debug|info|warn|warning|error|err|fatal|panic|crit|critical)\]?[:\s|-]+\s*(.*)$`)
	accessRe    = regexp.MustCompile(`\b(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b\s+"?(/[^\s"?]*)`)
	statusRe    = regexp.MustCompile(`(?:^|[\s|"(\[])([1-5]\d\d)(?:$|[\s|")\]])`)
)

func plain(l *Log, s string, now time.Time) {
	rest := s
	if m := stdLogRe.FindStringSubmatch(rest); m != nil {
		if t, err := time.ParseInLocation("2006/01/02 15:04:05.999999", m[1], time.Local); err == nil {
			l.Time = t
		}
		rest = m[2]
	} else if m := isoPrefixRe.FindStringSubmatch(rest); m != nil {
		if t, ok := parseTime(strings.Replace(m[1], ",", ".", 1)); ok {
			l.Time = t
		}
		rest = m[2]
	}
	if m := levelWordRe.FindStringSubmatch(rest); m != nil {
		l.Level = NormalizeLevel(m[1])
		rest = m[2]
	}
	l.Message = rest
	if l.Level == "" {
		l.Level = guessLevel(rest)
	}
	if m := accessRe.FindStringSubmatchIndex(rest); m != nil {
		l.Method = rest[m[2]:m[3]]
		l.Path = rest[m[4]:m[5]]
		// A status code anywhere else on the line (gin: "| 200 |", common
		// log: "\" 200 512").
		outside := rest[:m[0]] + " " + rest[m[1]:]
		if sm := statusRe.FindStringSubmatch(outside); sm != nil {
			l.Status, _ = strconv.Atoi(sm[1])
		}
		if l.Status >= 500 && l.Level == LevelInfo {
			l.Level = LevelError
		} else if l.Status >= 400 && l.Level == LevelInfo {
			l.Level = LevelWarn
		}
	}
}

var errWordRe = regexp.MustCompile(`(?i)\b(panic|fatal|exception|traceback|error|failed|failure)\b`)
var warnWordRe = regexp.MustCompile(`(?i)\b(warn|warning|deprecated)\b`)

func guessLevel(s string) string {
	switch {
	case strings.HasPrefix(s, "panic:") || strings.HasPrefix(s, "http: panic serving"):
		return LevelError
	case errWordRe.MatchString(s):
		return LevelError
	case warnWordRe.MatchString(s):
		return LevelWarn
	}
	return LevelInfo
}

func isHTTPMethod(m string) bool {
	switch strings.ToUpper(m) {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		return true
	}
	return false
}

// pathOnly reduces a URL or request target to its path.
func pathOnly(p string) string {
	if i := strings.Index(p, "://"); i >= 0 {
		rest := p[i+3:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			p = rest[j:]
		} else {
			p = "/"
		}
	}
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if !strings.HasPrefix(p, "/") {
		return ""
	}
	return p
}

// IsContinuation reports lines that belong to the previous entry: stack
// frames and the body of a Go panic, Java/Node/Python traces.
func IsContinuation(line string) bool {
	s := StripANSI(line)
	if s == "" {
		return false
	}
	if s[0] == ' ' || s[0] == '\t' {
		return true
	}
	for _, p := range []string{"goroutine ", "created by ", "Traceback (most recent call last)", "Caused by:", "[recovered]"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	// A Go stack frame's function line: "main.(*srv).handle({0x1, 0x2}, …)".
	if i := strings.IndexByte(s, '('); i > 0 && strings.HasSuffix(s, ")") {
		fn := s[:i]
		if j := strings.Index(fn, ".("); j > 0 {
			fn = fn[:j+1]
		}
		if fn == "panic" || (!strings.ContainsAny(fn, " :") && strings.Contains(fn, ".")) {
			return true
		}
	}
	return false
}
