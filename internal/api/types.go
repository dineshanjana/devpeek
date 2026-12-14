// Package api is the daemon's local HTTP API (loopback only, token
// protected). The CLI, TUI and MCP server are all clients of this API.
package api

import (
	"fmt"
	"time"

	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/store"
)

// BrowserStatus describes the browser connection.
type BrowserStatus struct {
	State    string `json:"state"` // starting, connected, disconnected
	Exe      string `json:"exe,omitempty"`
	Managed  bool   `json:"managed"`
	Headless bool   `json:"headless"`
	Error    string `json:"error,omitempty"`
	Mode     string `json:"mode,omitempty"`  // managed, attached
	Scope    string `json:"scope,omitempty"` // all tabs, local dev tabs
}

// CaptureInfo is attached to every result so clients know how complete it is.
type CaptureInfo struct {
	Since         time.Time `json:"since"`
	DroppedOldest uint64    `json:"dropped_oldest"`
	Browser       string    `json:"browser"`
}

// Unavailable explains a field that has no data.
type Unavailable struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// RequestSummary is the compact form used in lists.
type RequestSummary struct {
	ID         uint64      `json:"id"`
	Time       time.Time   `json:"time"`
	Method     string      `json:"method"`
	URL        string      `json:"url"`
	Host       string      `json:"host"`
	Path       string      `json:"path"`
	Type       string      `json:"type"`
	Status     int         `json:"status"`
	StatusText string      `json:"status_text,omitempty"`
	State      model.State `json:"state"`
	DurationMs float64     `json:"duration_ms"`
	Size       int64       `json:"size,omitempty"`
	TabID      string      `json:"tab_id"`
	Error      string      `json:"error,omitempty"`
	FromCache  bool        `json:"from_cache,omitempty"`
	Kind       string      `json:"kind,omitempty"`   // "action" (Next.js server action) or "rsc"
	Action     string      `json:"action,omitempty"` // server action function name, when known
	// WebSocket holds frame counts for websocket connections.
	WebSocket *model.WSStats `json:"websocket,omitempty"`
	// Backend condenses the server-side work behind the request (server and
	// database time, slowest part, errors). Only filled when asked for.
	Backend *backend.Summary `json:"backend,omitempty"`
}

// ListResponse wraps every list result.
type ListResponse[T any] struct {
	Items            []T           `json:"items"`
	TotalMatched     int           `json:"total_matched"`
	Returned         int           `json:"returned"`
	Truncated        bool          `json:"truncated"`
	Redacted         []string      `json:"redacted"`
	UntrustedContent bool          `json:"untrusted_content,omitempty"`
	Capture          CaptureInfo   `json:"capture"`
	Filter           *store.Filter `json:"filter,omitempty"`
}

// DetailResponse wraps one request's full details.
type DetailResponse struct {
	Item       model.Request `json:"item"`
	SentBy     string        `json:"sent_by,omitempty"`     // "src/components/ProfileForm.tsx:58 (handleSave)"
	CalledFrom string        `json:"called_from,omitempty"` // next frame of the user's own code (the caller of a fetch wrapper)
	// ServerAction is "createAccountStep (src/features/onboarding/actions.ts:76)"
	// for a Next.js server action whose build manifest was found.
	ServerAction string `json:"server_action,omitempty"`
	// RequestForm lists the fields of a multipart/form-data request body
	// (after redaction). Next.js's "_1_" field prefixes are removed.
	RequestForm []redact.FormPart `json:"request_form,omitempty"`
	// WebSocket has the connection\'s frame counts and its newest frames.
	WebSocket *WebSocketDetail `json:"websocket,omitempty"`
	// Backend is the server side: the span that handled the request, its
	// database queries and log lines (when a backend is connected).
	Backend          *BackendDetail `json:"backend,omitempty"`
	Redacted         []string       `json:"redacted"`
	Unavailable      []Unavailable  `json:"unavailable"`
	UntrustedContent bool           `json:"untrusted_content"`
	Revealed         bool           `json:"revealed,omitempty"`
	Capture          CaptureInfo    `json:"capture"`
}

// EndpointsResponse lists discovered endpoints.
type EndpointsResponse struct {
	Items    []endpoints.Endpoint `json:"items"`
	Redacted []string             `json:"redacted"`
	Capture  CaptureInfo          `json:"capture"`
}

// StatusResponse is returned by /v1/status.
type StatusResponse struct {
	Version   string         `json:"version"`
	PID       int            `json:"pid"`
	StartedAt time.Time      `json:"started_at"`
	Browser   BrowserStatus  `json:"browser"`
	TabsOpen  int            `json:"tabs_open"`
	Store     store.Stats    `json:"store"`
	Backend   *BackendStatus `json:"backend,omitempty"`
	History   string         `json:"history,omitempty"` // session being recorded
	Limits    struct {
		MaxRequests int `json:"max_requests"`
		MaxMemoryMB int `json:"max_memory_mb"`
		MaxBodyKB   int `json:"max_body_kb"`
	} `json:"limits"`
}

// ExpectRequest is the body of POST /v1/expect.
type ExpectRequest struct {
	Method       string `json:"method,omitempty"`
	URL          string `json:"url,omitempty"`    // substring, glob (*), pattern (/api/users/:id) or action:<name>
	Status       string `json:"status,omitempty"` // 2xx, 200, 400-499, failed (empty = any)
	TimeoutS     int    `json:"timeout_s,omitempty"`
	IncludePast  string `json:"include_past,omitempty"` // e.g. "10s": also accept requests started this long ago
	MaxBodyChars int    `json:"max_body_chars,omitempty"`
}

// ExpectResponse is the result of an expectation.
type ExpectResponse struct {
	Matched  bool             `json:"matched"` // a request with matching method+URL completed
	OK       bool             `json:"ok"`      // ...and its status matched
	TimedOut bool             `json:"timed_out,omitempty"`
	Reason   string           `json:"reason"`
	WaitedMs int64            `json:"waited_ms"`
	Request  *DetailResponse  `json:"request,omitempty"`
	Similar  []RequestSummary `json:"recent_similar,omitempty"`
}

// SummaryResponse is the network summary for a time window.
type SummaryResponse struct {
	WindowStart      time.Time        `json:"window_start"`
	Total            int              `json:"total"`
	ByStatusClass    map[string]int   `json:"by_status_class"`
	ByType           map[string]int   `json:"by_type"`
	Errors           int              `json:"errors"`
	Canceled         int              `json:"canceled"`
	ConsoleErrors    int              `json:"console_errors"`
	Hosts            map[string]int   `json:"hosts"`
	TopEndpoints     []EndpointBrief  `json:"top_endpoints"`
	FailingEndpoints []EndpointBrief  `json:"failing_endpoints"`
	Slowest          []RequestSummary `json:"slowest"`
	Capture          CaptureInfo      `json:"capture"`
}

// EndpointBrief is a compact endpoint line for summaries.
type EndpointBrief struct {
	Method     string  `json:"method"`
	Host       string  `json:"host"`
	Pattern    string  `json:"pattern"`
	Calls      int     `json:"calls"`
	Errors     int     `json:"errors"`
	AvgMs      float64 `json:"avg_ms"`
	LastStatus int     `json:"last_status"`
	LastID     uint64  `json:"last_request_id"`
}

// ErrorResponse is returned with non-2xx statuses.
type ErrorResponse struct {
	Error string `json:"error"`
}

// Summarize converts a record to its compact form. The record should be
// URL-redacted already.
func Summarize(r model.Request) RequestSummary {
	s := RequestSummary{
		ID: r.ID, Time: r.StartedAt, Method: r.Method, URL: r.URL, Host: r.Host, Path: r.Path,
		Type: r.ResourceType, Status: r.Status, StatusText: r.StatusText, State: r.State,
		DurationMs: r.DurationMs, Size: r.EncodedSize, TabID: r.TabID, FromCache: r.FromCache,
		Kind: r.Kind(),
	}
	if fw := r.Framework; fw != nil && fw.Action != nil {
		s.Action = fw.Action.Name
	}
	s.Error = ErrorText(r)
	return s
}

// ErrorText is a short human description of what went wrong, if anything.
func ErrorText(r model.Request) string {
	if f := r.Failure; f != nil {
		msg := f.ErrorText
		if f.CORSError != "" {
			cors := "CORS " + f.CORSError
			if f.CORSParameter != "" {
				cors += " (" + f.CORSParameter + ")"
			}
			msg = cors + " · " + f.ErrorText
		}
		if f.BlockedReason != "" {
			msg += " (blocked: " + f.BlockedReason + ")"
		}
		return msg
	}
	if r.Status >= 400 {
		if r.StatusText != "" {
			return fmt.Sprintf("%d %s", r.Status, r.StatusText)
		}
		return fmt.Sprintf("HTTP %d", r.Status)
	}
	return ""
}

// FormatAction renders "name (file:line)" for a resolved server action.
func FormatAction(a *model.ServerAction) string {
	if a == nil {
		return ""
	}
	loc := a.File
	if a.Line > 0 {
		loc = fmt.Sprintf("%s:%d", a.File, a.Line)
	}
	if a.Name == "" {
		return loc
	}
	return a.Name + " (" + loc + ")"
}

// FormatFrame renders "file:line (function)".
func FormatFrame(f *model.StackFrame) string {
	if f == nil {
		return ""
	}
	file, line := f.Location()
	s := fmt.Sprintf("%s:%d", file, line)
	if f.Function != "" {
		s += " (" + f.Function + ")"
	}
	return s
}

// WebSocketDetail is attached to a websocket connection's details.
type WebSocketDetail struct {
	Stats        model.WSStats   `json:"stats"`
	RecentFrames []model.WSFrame `json:"recent_frames"` // newest last
}

// FramesResponse lists a connection's frames.
type FramesResponse struct {
	RequestID        uint64          `json:"request_id"`
	URL              string          `json:"url"`
	Open             bool            `json:"open"`
	Stats            model.WSStats   `json:"stats"`
	Items            []model.WSFrame `json:"items"`
	TotalMatched     int             `json:"total_matched"`
	Returned         int             `json:"returned"`
	Truncated        bool            `json:"truncated"`
	Redacted         []string        `json:"redacted"`
	UntrustedContent bool            `json:"untrusted_content"`
}

// BackendStatus lists connected backends.
type BackendStatus struct {
	OTLP     string            `json:"otlp,omitempty"` // OpenTelemetry receiver address
	Services []backend.Service `json:"services"`
}
