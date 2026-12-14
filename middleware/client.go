package devpeek

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client sends spans and logs to the local Devpeek daemon in the
// background. It never blocks the request path and never fails your app:
// when no daemon is running, data is kept for up to a minute (in case the
// daemon is restarting) and then dropped.
type Client struct {
	service string

	mu       sync.Mutex
	spans    []span
	logs     []logRecord
	endpoint string
	token    string
	lastFind time.Time
	wake     chan struct{}
	http     *http.Client
	disabled bool
}

const (
	flushEvery = 200 * time.Millisecond
	maxQueue   = 4096
	retryEvery = time.Second // resend after a failed flush
	maxAge     = time.Minute // give up on items older than this
)

var (
	defaultOnce   sync.Once
	defaultClient *Client
)

// DefaultClient is the client used when no WithClient option is given. Its
// service name comes from DEVPEEK_SERVICE, OTEL_SERVICE_NAME or the
// executable name.
func DefaultClient() *Client {
	defaultOnce.Do(func() { defaultClient = NewClient("") })
	return defaultClient
}

// NewClient creates a client for a service. An empty name uses
// DEVPEEK_SERVICE, OTEL_SERVICE_NAME or the executable name.
func NewClient(service string) *Client {
	if service == "" {
		service = defaultService()
	}
	c := &Client{service: service, wake: make(chan struct{}, 1), http: &http.Client{Timeout: 3 * time.Second}}
	if envDisabled() {
		c.disabled = true
		return c
	}
	go c.loop()
	return c
}

// Service is the name the client reports.
func (c *Client) Service() string { return c.service }

func defaultService() string {
	for _, k := range []string{"DEVPEEK_SERVICE", "OTEL_SERVICE_NAME"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "backend"
	}
	name := strings.TrimSuffix(filepath.Base(exe), ".exe")
	if name == "main" || name == "" {
		if wd, err := os.Getwd(); err == nil {
			name = filepath.Base(wd)
		}
	}
	return name
}

func (c *Client) addSpan(s span) {
	if c.disabled {
		return
	}
	s.Service, s.Source = c.service, "middleware"
	c.mu.Lock()
	if len(c.spans) < maxQueue {
		c.spans = append(c.spans, s)
	}
	c.mu.Unlock()
	c.kick()
}

func (c *Client) addLog(l logRecord) {
	if c.disabled {
		return
	}
	l.Service, l.Source = c.service, "middleware"
	c.mu.Lock()
	if len(c.logs) < maxQueue {
		c.logs = append(c.logs, l)
	}
	c.mu.Unlock()
	c.kick()
}

func (c *Client) kick() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Client) loop() {
	for range c.wake {
		time.Sleep(flushEvery) // batch whatever arrives meanwhile
		c.Flush(context.Background())
	}
}

// Flush sends everything queued now. Useful in tests and before exit.
// What can't be delivered is queued again and retried.
func (c *Client) Flush(ctx context.Context) {
	c.mu.Lock()
	spans, logs := c.spans, c.logs
	c.spans, c.logs = nil, nil
	c.mu.Unlock()
	if len(spans) == 0 && len(logs) == 0 {
		return
	}
	if !c.send(ctx, spans, logs) {
		c.requeue(spans, logs)
	}
}

func (c *Client) send(ctx context.Context, spans []span, logs []logRecord) bool {
	body, err := json.Marshal(map[string]any{"spans": spans, "logs": logs})
	if err != nil {
		return true // can't ever succeed: drop
	}
	// Attempt 0 uses the known daemon; attempt 1 looks it up again in case
	// it restarted with a new port or token.
	for attempt := 0; attempt < 2; attempt++ {
		endpoint, token := c.daemon(attempt > 0)
		if endpoint == "" {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/ingest", bytes.NewReader(body))
		if err != nil {
			return true
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := c.http.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 300 {
				return true
			}
			if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusRequestEntityTooLarge {
				return true // the daemon rejected the data itself: resending won't help
			}
		}
	}
	return false
}

// requeue puts undelivered items back in front of newer ones and schedules
// a retry. Items older than maxAge are dropped.
func (c *Client) requeue(spans []span, logs []logRecord) {
	cutoff := time.Now().Add(-maxAge)
	keptS := spans[:0]
	for _, s := range spans {
		if s.Start.IsZero() || s.Start.After(cutoff) {
			keptS = append(keptS, s)
		}
	}
	keptL := logs[:0]
	for _, l := range logs {
		if l.Time.IsZero() || l.Time.After(cutoff) {
			keptL = append(keptL, l)
		}
	}
	if len(keptS) == 0 && len(keptL) == 0 {
		return
	}
	c.mu.Lock()
	c.spans = append(keptS, c.spans...)
	if over := len(c.spans) - maxQueue; over > 0 {
		c.spans = c.spans[over:]
	}
	c.logs = append(keptL, c.logs...)
	if over := len(c.logs) - maxQueue; over > 0 {
		c.logs = c.logs[over:]
	}
	c.mu.Unlock()
	time.AfterFunc(retryEvery, c.kick)
}

// daemon returns the API address and token, from DEVPEEK_ENDPOINT and
// DEVPEEK_TOKEN (set by `devpeek run`) or ~/.devpeek/daemon.json.
func (c *Client) daemon(refresh bool) (string, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.endpoint != "" && !refresh {
		return c.endpoint, c.token
	}
	if time.Since(c.lastFind) < 2*time.Second && !refresh && c.endpoint == "" {
		return "", ""
	}
	c.lastFind = time.Now()
	c.endpoint, c.token = "", ""
	if !refresh {
		if ep, tok := os.Getenv("DEVPEEK_ENDPOINT"), os.Getenv("DEVPEEK_TOKEN"); ep != "" && tok != "" {
			c.endpoint, c.token = strings.TrimSuffix(ep, "/"), tok
			return c.endpoint, c.token
		}
	}
	dir := os.Getenv("DEVPEEK_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", ""
		}
		dir = filepath.Join(home, ".devpeek")
	}
	data, err := os.ReadFile(filepath.Join(dir, "daemon.json"))
	if err != nil {
		return "", ""
	}
	var info struct {
		Port  int    `json:"port"`
		Token string `json:"token"`
	}
	if json.Unmarshal(data, &info) != nil || info.Port == 0 || info.Token == "" {
		return "", ""
	}
	c.endpoint, c.token = "http://127.0.0.1:"+strconv.Itoa(info.Port), info.Token
	return c.endpoint, c.token
}

// ---- wire types (match Devpeek's backend.Span and backend.Log) ----

type span struct {
	ID         string            `json:"id"`
	TraceID    string            `json:"trace_id,omitempty"`
	ParentID   string            `json:"parent_id,omitempty"`
	Service    string            `json:"service"`
	Kind       string            `json:"kind"`
	Name       string            `json:"name"`
	Method     string            `json:"method,omitempty"`
	Host       string            `json:"host,omitempty"`
	Path       string            `json:"path,omitempty"`
	Route      string            `json:"route,omitempty"`
	Status     int               `json:"status,omitempty"`
	Start      time.Time         `json:"start"`
	DurationMs float64           `json:"duration_ms"`
	Handler    string            `json:"handler,omitempty"`
	Error      string            `json:"error,omitempty"`
	ErrorBody  string            `json:"error_body,omitempty"`
	Stack      string            `json:"stack,omitempty"`
	Query      string            `json:"query,omitempty"`
	Attrs      map[string]string `json:"attributes,omitempty"`
	Source     string            `json:"source"`
}

type logRecord struct {
	Time    time.Time         `json:"time"`
	Service string            `json:"service"`
	Level   string            `json:"level,omitempty"`
	Message string            `json:"message"`
	Attrs   map[string]string `json:"attributes,omitempty"`
	TraceID string            `json:"trace_id,omitempty"`
	SpanID  string            `json:"span_id,omitempty"`
	Source  string            `json:"source"`
}

// envDisabled reports DEVPEEK_DISABLE=1 (or true): Devpeek stays out of the way.
func envDisabled() bool {
	v := os.Getenv("DEVPEEK_DISABLE")
	return v == "1" || strings.EqualFold(v, "true")
}
