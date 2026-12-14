// Package model defines Devpeek's normalized records.
//
// Records are treated as immutable values once handed out by the store:
// updates replace maps and slices instead of mutating them in place, so a
// shallow copy is always safe to read without holding a lock.
package model

import "time"

// State is the lifecycle state of a request.
type State string

const (
	StatePending   State = "pending"
	StateResponded State = "responded"
	StateFinished  State = "finished"
	StateFailed    State = "failed"
)

// Terminal reports whether the request will not change state again
// (bodies may still arrive afterwards).
func (s State) Terminal() bool { return s == StateFinished || s == StateFailed }

// BodyState explains why a body is or is not present. "Missing" is never
// silently reported as "empty".
type BodyState string

const (
	BodyNone          BodyState = ""                   // no body expected (e.g. GET request)
	BodyCaptured      BodyState = "captured"           // saved (maybe truncated)
	BodyEmpty         BodyState = "empty"              // genuinely empty
	BodyPending       BodyState = "pending"            // in flight or fetch queued
	BodySkippedPolicy BodyState = "skipped_policy"     // type not captured by config
	BodyTooLarge      BodyState = "too_large"          // bigger than max_body_kb
	BodyEvicted       BodyState = "evicted_by_browser" // Chrome dropped it before we could fetch
	BodyNotAvailable  BodyState = "not_available"      // CDP cannot provide it
)

// Body is a request or response payload.
type Body struct {
	State     BodyState `json:"state"`
	Size      int64     `json:"size,omitempty"` // original size in bytes when known
	Truncated bool      `json:"truncated,omitempty"`
	Base64    bool      `json:"base64,omitempty"` // Text holds base64 of binary data
	Text      string    `json:"text,omitempty"`
	Reason    string    `json:"reason,omitempty"` // detail for non-captured states
}

// Headers maps header names (as sent) to values. Multiple values are joined
// with "\n" as Chrome reports them.
type Headers map[string]string

// Timing breaks a request's duration into phases, in milliseconds.
// A value of -1 means the phase did not happen (e.g. reused connection).
type Timing struct {
	DNSMs     float64 `json:"dns_ms"`
	ConnectMs float64 `json:"connect_ms"`
	SSLMs     float64 `json:"ssl_ms"`
	SendMs    float64 `json:"send_ms"`
	WaitMs    float64 `json:"wait_ms"` // time to first byte after sending
	ReceiveMs float64 `json:"receive_ms"`
}

// Redirect is one hop of a redirect chain.
type Redirect struct {
	URL             string  `json:"url"`
	Method          string  `json:"method"`
	Status          int     `json:"status"`
	StatusText      string  `json:"status_text,omitempty"`
	Location        string  `json:"location,omitempty"`
	ResponseHeaders Headers `json:"response_headers,omitempty"`
}

// Failure describes why a request failed.
type Failure struct {
	ErrorText     string `json:"error_text"`
	Canceled      bool   `json:"canceled,omitempty"`
	BlockedReason string `json:"blocked_reason,omitempty"`
	CORSError     string `json:"cors_error,omitempty"`
	CORSParameter string `json:"cors_parameter,omitempty"`
}

// StackFrame is one JavaScript call frame. Line and Column are 1-based for
// display. Source* fields are filled in when a source map resolves the frame.
type StackFrame struct {
	Function     string `json:"function,omitempty"`
	URL          string `json:"url"`
	Line         int    `json:"line"`
	Column       int    `json:"column"`
	SourceFile   string `json:"source_file,omitempty"`
	SourceLine   int    `json:"source_line,omitempty"`
	SourceColumn int    `json:"source_column,omitempty"`
	Async        string `json:"async,omitempty"` // async boundary description, if any
	Library      bool   `json:"library,omitempty"`
}

// Location returns the best human-readable location of the frame.
func (f StackFrame) Location() (file string, line int) {
	if f.SourceFile != "" {
		return f.SourceFile, f.SourceLine
	}
	return f.URL, f.Line
}

// Initiator describes what caused the request.
type Initiator struct {
	Type   string       `json:"type"` // parser, script, preload, preflight, other
	URL    string       `json:"url,omitempty"`
	Line   int          `json:"line,omitempty"`
	Stack  []StackFrame `json:"stack,omitempty"`
	SentBy *StackFrame  `json:"sent_by,omitempty"` // first frame from the user's own code
	// Resolved is true once source maps have been applied to Stack.
	Resolved bool `json:"resolved,omitempty"`
}

// Request is one network request, correlated from many CDP events.
type Request struct {
	ID           uint64 `json:"id"`
	TabID        string `json:"tab_id"`
	SessionID    string `json:"-"`
	CDPRequestID string `json:"-"`
	NavigationID uint64 `json:"navigation_id"`
	State        State  `json:"state"`

	StartedAt    time.Time           `json:"started_at"`
	Method       string              `json:"method"`
	URL          string              `json:"url"`
	Host         string              `json:"host"`
	Path         string              `json:"path"`
	Query        map[string][]string `json:"query,omitempty"`
	ResourceType string              `json:"type"`

	RequestHeaders  Headers `json:"request_headers,omitempty"`
	RequestBody     Body    `json:"request_body"`
	Status          int     `json:"status,omitempty"`
	StatusText      string  `json:"status_text,omitempty"`
	Protocol        string  `json:"protocol,omitempty"`
	RemoteAddress   string  `json:"remote_address,omitempty"`
	ResponseHeaders Headers `json:"response_headers,omitempty"`
	ResponseBody    Body    `json:"response_body"`
	MIMEType        string  `json:"mime_type,omitempty"`

	Timing      *Timing    `json:"timing,omitempty"`
	DurationMs  float64    `json:"duration_ms"`
	EncodedSize int64      `json:"encoded_size,omitempty"`
	FromCache   bool       `json:"from_cache,omitempty"`
	FromSW      bool       `json:"from_service_worker,omitempty"`
	Redirects   []Redirect `json:"redirects,omitempty"`
	Failure     *Failure   `json:"failure,omitempty"`
	Initiator   *Initiator `json:"initiator,omitempty"`

	// Framework is set when the request is recognised as framework plumbing,
	// e.g. a Next.js server action or React Server Components fetch.
	Framework *Framework `json:"framework,omitempty"`
}

// Framework request kinds.
const (
	KindServerAction = "action" // Next.js server action (POST with a Next-Action header)
	KindRSC          = "rsc"    // React Server Components payload (Next.js router navigation/prefetch)
)

// Framework describes what a framework-generated request is.
type Framework struct {
	Name     string `json:"name"`                // "nextjs"
	Kind     string `json:"kind"`                // KindServerAction, KindRSC
	ActionID string `json:"action_id,omitempty"` // server action ID from the Next-Action header
	Prefetch bool   `json:"prefetch,omitempty"`  // RSC prefetch rather than a navigation
	// Action is filled in when the request is read, from the app's build
	// manifest. It stays nil when the manifest can't be found.
	Action *ServerAction `json:"action,omitempty"`
}

// ServerAction is the source of a Next.js server action.
type ServerAction struct {
	Name   string   `json:"name"`              // exported function name, e.g. createAccountStep
	File   string   `json:"file"`              // absolute path when found, else as in the manifest
	Line   int      `json:"line,omitempty"`    // line of the definition (0 = unknown)
	Pages  []string `json:"pages,omitempty"`   // routes that use it, e.g. /onboarding
	UsedIn []string `json:"used_in,omitempty"` // "file:line" of client code that references it
}

// Kind returns the framework kind ("action", "rsc") or "".
func (r *Request) Kind() string {
	if r.Framework == nil {
		return ""
	}
	return r.Framework.Kind
}

// IsError reports whether the request failed or got a 4xx/5xx response.
func (r *Request) IsError() bool {
	return r.State == StateFailed || r.Status >= 400
}

// IsCanceled reports whether the request was canceled (often harmless:
// navigation aborts, React StrictMode double-fetch cleanup, etc.).
func (r *Request) IsCanceled() bool {
	return r.Failure != nil && r.Failure.Canceled
}

// Tab is a browser target that produces traffic: a page, or a worker that
// has no parent page.
type Tab struct {
	ID       string    `json:"id"`
	Type     string    `json:"type"` // page, service_worker, shared_worker...
	Title    string    `json:"title"`
	URL      string    `json:"url"`
	State    string    `json:"state"` // open, closed, paused (left local pages in attach mode)
	OpenedAt time.Time `json:"opened_at"`
	Requests int       `json:"requests"`
}

// ConsoleEntry is a console error/warning, an uncaught exception or a
// browser log message (CORS errors, network errors...).
type ConsoleEntry struct {
	ID     uint64       `json:"id"`
	TabID  string       `json:"tab_id"`
	Time   time.Time    `json:"time"`
	Level  string       `json:"level"`  // error, warning
	Source string       `json:"source"` // console, exception, browser
	Text   string       `json:"text"`
	URL    string       `json:"url,omitempty"`
	Line   int          `json:"line,omitempty"`
	Stack  []StackFrame `json:"stack,omitempty"`
}

// WSFrame is one WebSocket message.
type WSFrame struct {
	Seq       uint64    `json:"seq"` // per-connection sequence number, from 1
	Time      time.Time `json:"time"`
	Direction string    `json:"direction"` // "sent" or "received"
	Opcode    int       `json:"opcode"`    // 1 text, 2 binary, 8 close, 9 ping, 10 pong
	Text      string    `json:"text,omitempty"`
	Base64    bool      `json:"base64,omitempty"` // Text holds base64 (binary frame)
	Size      int       `json:"size"`             // payload size before truncation
	Truncated bool      `json:"truncated,omitempty"`
	Error     string    `json:"error,omitempty"` // set for frame errors
}

// WSStats summarises a WebSocket connection's traffic.
type WSStats struct {
	Sent          int       `json:"sent"`
	Received      int       `json:"received"`
	BytesSent     int64     `json:"bytes_sent"`
	BytesReceived int64     `json:"bytes_received"`
	Errors        int       `json:"errors"`
	Dropped       int       `json:"dropped"` // oldest frames dropped to stay within limits
	LastFrameAt   time.Time `json:"last_frame_at,omitempty"`
}

// Action is something the user did in a recorded tab: a click, typing into
// a field (never the value), a form submit, a key like Enter, or a
// navigation. Used to show the steps that led to a bug.
type Action struct {
	ID     uint64    `json:"id"`
	TabID  string    `json:"tab_id"`
	Time   time.Time `json:"time"`
	Type   string    `json:"type"`             // click, input, change, submit, key, navigate
	Target string    `json:"target,omitempty"` // human description: button "Save profile"
	// Selector is a CSS selector for the element, as specific as the page
	// allows (id, name, data-testid, then a short path).
	Selector string `json:"selector,omitempty"`
	URL      string `json:"url,omitempty"`    // page URL at the time
	Detail   string `json:"detail,omitempty"` // "Enter", "12 characters", "→ /settings"
	// By is "agent" when an agent caused the action through Devpeek's
	// browser tools; empty for the user.
	By string `json:"by,omitempty"`
}

// Screenshot is a JPEG of a tab, taken when something failed or for a capsule.
type Screenshot struct {
	ID     uint64    `json:"id"`
	TabID  string    `json:"tab_id"`
	Time   time.Time `json:"time"`
	Reason string    `json:"reason"` // "request #42 failed (500)", "capsule"
	URL    string    `json:"url,omitempty"`
	Format string    `json:"format"` // "jpeg"
	Data   []byte    `json:"data"`   // base64 in JSON
}
