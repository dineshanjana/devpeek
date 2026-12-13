// Package correlate turns the stream of CDP Network events into one clean
// model.Request per request. It is pure logic (no I/O): feed it events,
// it writes records to the store and asks for bodies via a callback. That
// makes it testable by replaying recorded event streams.
//
// A Correlator is NOT safe for concurrent use; one goroutine owns it.
package correlate

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dineshanjana/devpeek/internal/cdp"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/nextjs"
	"github.com/dineshanjana/devpeek/internal/store"
)

// BodyKind says which body a job should fetch.
type BodyKind string

const (
	ResponseBody BodyKind = "response"
	RequestBody  BodyKind = "request"
)

// BodyJob asks the body fetcher to retrieve a body from the browser.
type BodyJob struct {
	Kind         BodyKind
	ID           uint64
	SessionID    string
	CDPRequestID string
	MIMEType     string
}

// Options configures a Correlator.
type Options struct {
	IgnoreURLs   []string // glob patterns, '*' wildcard
	BodyTypes    []string // resource types whose response bodies are fetched
	MaxBodyBytes int
	// TabOf maps a CDP session to its tab ID.
	TabOf func(sessionID string) string
	// NavigationOf returns the current navigation counter of a tab.
	NavigationOf func(tabID string) uint64
	// RequestBody is called when a body should be fetched. It must not block.
	RequestBody func(BodyJob)
	// Now is the clock (tests override it).
	Now func() time.Time
}

const (
	stallAfter     = 5 * time.Minute
	keepRecent     = 30 * time.Second
	keepPendingXtr = time.Minute
)

type entry struct {
	id                uint64
	session           string
	startTS           float64 // monotonic seconds
	requestTime       float64 // ResourceTiming.requestTime
	receiveHeadersEnd float64
	responded         bool
	needPostData      bool
	extraRespHeaders  model.Headers
	createdAt         time.Time
	doneAt            time.Time
}

type pendingHeaders struct {
	headers model.Headers
	at      time.Time
}

// Correlator merges CDP events into request records.
type Correlator struct {
	st        *store.Store
	opts      Options
	ignore    []*regexp.Regexp
	bodyTypes map[string]bool

	inflight map[string]*entry
	recent   map[string]*entry
	extraReq map[string]pendingHeaders
	ignored  map[string]time.Time
	sockets  map[string]*wsEntry
}

// New creates a Correlator writing to st.
func New(st *store.Store, opts Options) *Correlator {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.TabOf == nil {
		opts.TabOf = func(s string) string { return s }
	}
	if opts.NavigationOf == nil {
		opts.NavigationOf = func(string) uint64 { return 0 }
	}
	if opts.RequestBody == nil {
		opts.RequestBody = func(BodyJob) {}
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = 1 << 20
	}
	c := &Correlator{
		st:        st,
		opts:      opts,
		bodyTypes: map[string]bool{},
		inflight:  map[string]*entry{},
		recent:    map[string]*entry{},
		extraReq:  map[string]pendingHeaders{},
		ignored:   map[string]time.Time{},
		sockets:   map[string]*wsEntry{},
	}
	for _, t := range opts.BodyTypes {
		c.bodyTypes[strings.ToLower(t)] = true
	}
	for _, g := range opts.IgnoreURLs {
		c.ignore = append(c.ignore, globToRegexp(g))
	}
	return c
}

func globToRegexp(g string) *regexp.Regexp {
	parts := strings.Split(g, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile("(?i)^" + strings.Join(parts, ".*") + "$")
}

func (c *Correlator) isIgnored(u string) bool {
	if strings.HasPrefix(u, "data:") || strings.HasPrefix(u, "blob:") ||
		strings.HasPrefix(u, "chrome-extension:") || strings.HasPrefix(u, "chrome:") ||
		strings.HasPrefix(u, "devtools:") {
		return true
	}
	for _, re := range c.ignore {
		if re.MatchString(u) {
			return true
		}
	}
	return false
}

// InFlight returns how many requests are being tracked (for status/tests).
func (c *Correlator) InFlight() int { return len(c.inflight) }

func key(session, requestID string) string { return session + "|" + requestID }

// Handle processes one CDP event. Non-Network events are ignored.
func (c *Correlator) Handle(ev cdp.Event) {
	if strings.HasPrefix(ev.Method, "Network.webSocket") {
		c.handleWebSocket(ev)
		return
	}
	var err error
	switch ev.Method {
	case "Network.requestWillBeSent":
		var p cdp.RequestWillBeSent
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.requestWillBeSent(ev.SessionID, &p)
		}
	case "Network.requestWillBeSentExtraInfo":
		var p cdp.RequestWillBeSentExtraInfo
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.requestExtraInfo(ev.SessionID, &p)
		}
	case "Network.responseReceived":
		var p cdp.ResponseReceived
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.responseReceived(ev.SessionID, &p)
		}
	case "Network.responseReceivedExtraInfo":
		var p cdp.ResponseReceivedExtraInfo
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.responseExtraInfo(ev.SessionID, &p)
		}
	case "Network.loadingFinished":
		var p cdp.LoadingFinished
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.loadingFinished(ev.SessionID, &p)
		}
	case "Network.loadingFailed":
		var p cdp.LoadingFailed
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.loadingFailed(ev.SessionID, &p)
		}
	case "Network.requestServedFromCache":
		var p cdp.RequestServedFromCache
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			if e := c.inflight[key(ev.SessionID, p.RequestID)]; e != nil {
				c.st.Update(e.id, func(r *model.Request) { r.FromCache = true })
			}
		}
	}
}

func (c *Correlator) requestWillBeSent(sess string, p *cdp.RequestWillBeSent) {
	k := key(sess, p.RequestID)
	now := c.opts.Now()

	if p.RedirectResponse != nil {
		if e := c.inflight[k]; e != nil {
			c.redirect(e, p)
			return
		}
		if _, ign := c.ignored[k]; ign {
			if c.isIgnored(p.Request.URL) {
				return
			}
			delete(c.ignored, k) // redirected from ignored URL to a real one
		}
	}
	if c.isIgnored(p.Request.URL) {
		c.ignored[k] = now
		return
	}

	tab := c.opts.TabOf(sess)
	rec := model.Request{
		TabID:        tab,
		SessionID:    sess,
		CDPRequestID: p.RequestID,
		NavigationID: c.opts.NavigationOf(tab),
		State:        model.StatePending,
		StartedAt:    wallTime(p.WallTime, now),
		Method:       p.Request.Method,
		ResourceType: strings.ToLower(p.Type),
		Initiator:    convertInitiator(p.Initiator),
	}
	if p.Initiator.Type == "preflight" {
		rec.ResourceType = "preflight"
	}
	setURL(&rec, p.Request.URL)
	rec.RequestHeaders = convertHeaders(p.Request.Headers)
	if pe, ok := c.extraReq[k]; ok {
		rec.RequestHeaders = pe.headers
		delete(c.extraReq, k)
	}
	rec.Framework = nextjs.Classify(rec.Method, rec.URL, rec.RequestHeaders)
	e := &entry{session: sess, startTS: p.Timestamp, createdAt: now}
	rec.RequestBody, e.needPostData = c.requestBody(&p.Request)
	e.id = c.st.Add(rec)
	c.inflight[k] = e
}

func (c *Correlator) requestBody(r *cdp.NetRequest) (model.Body, bool) {
	if !r.HasPostData && r.PostData == "" {
		return model.Body{}, false
	}
	if r.PostData != "" {
		return c.textBody(r.PostData), false
	}
	if len(r.PostDataEntries) > 0 {
		var buf []byte
		for _, pe := range r.PostDataEntries {
			b, err := base64.StdEncoding.DecodeString(pe.Bytes)
			if err != nil {
				return model.Body{State: model.BodyPending}, true
			}
			buf = append(buf, b...)
		}
		if utf8.Valid(buf) {
			return c.textBody(string(buf)), false
		}
		return model.Body{State: model.BodyCaptured, Size: int64(len(buf)), Base64: true,
			Text:      base64.StdEncoding.EncodeToString(truncBytes(buf, c.opts.MaxBodyBytes)),
			Truncated: len(buf) > c.opts.MaxBodyBytes}, false
	}
	return model.Body{State: model.BodyPending}, true
}

// TextBody builds a captured body from text, truncating to the limit.
func (c *Correlator) textBody(s string) model.Body {
	b := model.Body{State: model.BodyCaptured, Size: int64(len(s))}
	if s == "" {
		b.State = model.BodyEmpty
		return b
	}
	b.Text, b.Truncated = TruncateUTF8(s, c.opts.MaxBodyBytes)
	return b
}

// TruncateUTF8 cuts s to at most n bytes without splitting a rune.
func TruncateUTF8(s string, n int) (string, bool) {
	if n <= 0 || len(s) <= n {
		return s, false
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

func truncBytes(b []byte, n int) []byte {
	if n > 0 && len(b) > n {
		return b[:n]
	}
	return b
}

func (c *Correlator) redirect(e *entry, p *cdp.RequestWillBeSent) {
	rr := p.RedirectResponse
	respHeaders := convertHeaders(rr.Headers)
	if e.extraRespHeaders != nil {
		respHeaders = e.extraRespHeaders
		e.extraRespHeaders = nil
	}
	e.responded = false
	newURL := p.Request.URL
	newHeaders := convertHeaders(p.Request.Headers)
	newBody, needPost := c.requestBody(&p.Request)
	e.needPostData = needPost
	c.st.Update(e.id, func(r *model.Request) {
		hop := model.Redirect{
			URL: r.URL, Method: r.Method, Status: rr.Status, StatusText: rr.StatusText,
			Location: headerValue(respHeaders, "location"), ResponseHeaders: respHeaders,
		}
		r.Redirects = append(slices.Clip(r.Redirects), hop)
		setURL(r, newURL)
		r.Method = p.Request.Method
		r.RequestHeaders = newHeaders
		r.RequestBody = newBody
		r.Status, r.StatusText, r.ResponseHeaders = 0, "", nil
		r.State = model.StatePending
	})
}

func (c *Correlator) requestExtraInfo(sess string, p *cdp.RequestWillBeSentExtraInfo) {
	k := key(sess, p.RequestID)
	h := convertHeaders(p.Headers)
	e := c.inflight[k]
	if e == nil {
		e = c.recent[k]
	}
	if e == nil {
		if _, ign := c.ignored[k]; !ign {
			c.extraReq[k] = pendingHeaders{headers: h, at: c.opts.Now()}
		}
		return
	}
	c.st.Update(e.id, func(r *model.Request) {
		r.RequestHeaders = h
		if r.Framework == nil {
			r.Framework = nextjs.Classify(r.Method, r.URL, h)
		}
	})
}

func (c *Correlator) responseReceived(sess string, p *cdp.ResponseReceived) {
	e := c.inflight[key(sess, p.RequestID)]
	if e == nil {
		return
	}
	resp := &p.Response
	headers := convertHeaders(resp.Headers)
	if e.extraRespHeaders != nil {
		headers = e.extraRespHeaders
		e.extraRespHeaders = nil
	}
	e.responded = true
	var timing *model.Timing
	if t := resp.Timing; t != nil {
		e.requestTime = t.RequestTime
		e.receiveHeadersEnd = t.ReceiveHeadersEnd
		timing = &model.Timing{
			DNSMs:     span(t.DNSStart, t.DNSEnd),
			ConnectMs: span(t.ConnectStart, t.ConnectEnd),
			SSLMs:     span(t.SSLStart, t.SSLEnd),
			SendMs:    span(t.SendStart, t.SendEnd),
			WaitMs:    span(t.SendEnd, t.ReceiveHeadersEnd),
			ReceiveMs: -1,
		}
	}
	remote := ""
	if resp.RemoteIPAddress != "" {
		// Chrome reports IPv6 addresses already bracketed ("[::1]").
		ip := strings.Trim(resp.RemoteIPAddress, "[]")
		remote = net.JoinHostPort(ip, strconv.Itoa(resp.RemotePort))
	}
	k := key(sess, p.RequestID)
	finishNow := false
	c.st.Update(e.id, func(r *model.Request) {
		finishNow = r.ResourceType == "preflight"
		r.Status = resp.Status
		r.StatusText = resp.StatusText
		r.ResponseHeaders = headers
		r.MIMEType = resp.MimeType
		r.Protocol = resp.Protocol
		r.RemoteAddress = remote
		r.FromCache = r.FromCache || resp.FromDiskCache || resp.FromPrefetchCache
		r.FromSW = resp.FromServiceWorker
		if r.ResourceType == "" {
			r.ResourceType = strings.ToLower(p.Type)
		}
		if timing != nil {
			r.Timing = timing
		}
		r.State = model.StateResponded
		if finishNow {
			// Chrome often sends no loadingFinished for CORS preflights.
			r.State = model.StateFinished
			r.DurationMs = round2((p.Timestamp - e.startTS) * 1000)
			r.ResponseBody = model.Body{State: model.BodyEmpty}
		}
	})
	if finishNow {
		delete(c.inflight, k)
		e.doneAt = c.opts.Now()
		c.recent[k] = e
	}
}

func span(a, b float64) float64 {
	if a < 0 || b < 0 {
		return -1
	}
	return round2(b - a)
}

func round2(f float64) float64 { return float64(int64(f*100+0.5)) / 100 }

func (c *Correlator) responseExtraInfo(sess string, p *cdp.ResponseReceivedExtraInfo) {
	k := key(sess, p.RequestID)
	h := convertHeaders(p.Headers)
	if e := c.inflight[k]; e != nil {
		if e.responded {
			c.st.Update(e.id, func(r *model.Request) { r.ResponseHeaders = h })
		} else {
			e.extraRespHeaders = h
		}
		return
	}
	if e := c.recent[k]; e != nil {
		c.st.Update(e.id, func(r *model.Request) { r.ResponseHeaders = h })
	}
}

func (c *Correlator) loadingFinished(sess string, p *cdp.LoadingFinished) {
	k := key(sess, p.RequestID)
	e := c.inflight[k]
	if e == nil {
		delete(c.ignored, k)
		return
	}
	delete(c.inflight, k)
	e.doneAt = c.opts.Now()
	c.recent[k] = e

	dur := round2((p.Timestamp - e.startTS) * 1000)
	receive := -1.0
	if e.requestTime > 0 {
		receive = round2((p.Timestamp-e.requestTime)*1000 - e.receiveHeadersEnd)
	}
	var job *BodyJob
	c.st.Update(e.id, func(r *model.Request) {
		r.State = model.StateFinished
		r.DurationMs = dur
		r.EncodedSize = int64(p.EncodedDataLength)
		if r.Timing != nil && receive >= 0 {
			t := *r.Timing
			t.ReceiveMs = receive
			r.Timing = &t
		}
		r.ResponseBody = c.responseBodyPolicy(r, p.EncodedDataLength)
		if r.ResponseBody.State == model.BodyPending {
			job = &BodyJob{Kind: ResponseBody, ID: r.ID, SessionID: sess, CDPRequestID: p.RequestID, MIMEType: r.MIMEType}
		}
	})
	if job != nil {
		c.opts.RequestBody(*job)
	}
	if e.needPostData {
		e.needPostData = false
		c.opts.RequestBody(BodyJob{Kind: RequestBody, ID: e.id, SessionID: sess, CDPRequestID: p.RequestID})
	}
}

func (c *Correlator) responseBodyPolicy(r *model.Request, encoded float64) model.Body {
	switch {
	case !c.bodyTypes[r.ResourceType]:
		return model.Body{State: model.BodySkippedPolicy,
			Reason: fmt.Sprintf("%q bodies are not captured (capture.body_types)", r.ResourceType)}
	case r.Method == "HEAD" || r.Status == 204 || r.Status == 304 || (r.Status >= 100 && r.Status < 200):
		return model.Body{State: model.BodyEmpty}
	case encoded > float64(4*c.opts.MaxBodyBytes):
		return model.Body{State: model.BodyTooLarge, Size: int64(encoded),
			Reason: fmt.Sprintf("larger than capture.max_body_kb (%d KB)", c.opts.MaxBodyBytes/1024)}
	default:
		return model.Body{State: model.BodyPending}
	}
}

func (c *Correlator) loadingFailed(sess string, p *cdp.LoadingFailed) {
	k := key(sess, p.RequestID)
	e := c.inflight[k]
	if e == nil {
		delete(c.ignored, k)
		return
	}
	delete(c.inflight, k)
	e.doneAt = c.opts.Now()
	c.recent[k] = e
	f := &model.Failure{ErrorText: p.ErrorText, Canceled: p.Canceled, BlockedReason: p.BlockedReason}
	if p.CorsErrorStatus != nil {
		f.CORSError = p.CorsErrorStatus.CorsError
		f.CORSParameter = p.CorsErrorStatus.FailedParameter
	}
	dur := round2((p.Timestamp - e.startTS) * 1000)
	responded := e.responded
	c.st.Update(e.id, func(r *model.Request) {
		r.State = model.StateFailed
		r.Failure = f
		r.DurationMs = dur
		if responded {
			r.ResponseBody = model.Body{State: model.BodyNotAvailable, Reason: "request failed while loading the body"}
		}
		if r.ResourceType == "" {
			r.ResourceType = strings.ToLower(p.Type)
		}
		if r.RequestBody.State == model.BodyPending {
			r.RequestBody = model.Body{State: model.BodyNotAvailable, Reason: "request failed"}
		}
	})
}

// SessionClosed fails pending requests of a closed tab/target.
func (c *Correlator) SessionClosed(sess string) {
	c.sessionEnded(sess, "tab closed", "tab closed before the response finished")
}

// SessionStopped finishes a session's in-flight requests when recording of
// that tab stops (for example it left local dev pages in attach mode).
func (c *Correlator) SessionStopped(sess, why string) {
	c.sessionEnded(sess, "recording stopped: "+why, "recording stopped before the response finished: "+why)
}

func (c *Correlator) sessionEnded(sess, failText, bodyReason string) {
	c.closeSessionSockets(sess)
	for k, e := range c.inflight {
		if e.session != sess {
			continue
		}
		delete(c.inflight, k)
		if e.responded {
			c.st.Update(e.id, func(r *model.Request) {
				r.ResponseBody = model.Body{State: model.BodyNotAvailable, Reason: bodyReason}
			})
			continue
		}
		c.st.Update(e.id, func(r *model.Request) {
			r.State = model.StateFailed
			r.Failure = &model.Failure{ErrorText: failText, Canceled: true}
		})
	}
	for k, e := range c.recent {
		if e.session == sess {
			delete(c.recent, k)
		}
	}
}

// Sweep expires stale state. Call it periodically.
func (c *Correlator) Sweep() {
	now := c.opts.Now()
	for k, e := range c.inflight {
		if now.Sub(e.createdAt) < stallAfter {
			continue
		}
		delete(c.inflight, k)
		if e.responded {
			// Long-lived streams (SSE, long polling): keep as responded.
			c.st.Update(e.id, func(r *model.Request) {
				r.ResponseBody = model.Body{State: model.BodyNotAvailable,
					Reason: "response still streaming after 5m (SSE / long polling)"}
			})
			continue
		}
		c.st.Update(e.id, func(r *model.Request) {
			r.State = model.StateFailed
			r.Failure = &model.Failure{ErrorText: "stalled: no response after 5m"}
		})
	}
	for k, e := range c.recent {
		if now.Sub(e.doneAt) > keepRecent {
			delete(c.recent, k)
		}
	}
	for k, p := range c.extraReq {
		if now.Sub(p.at) > keepPendingXtr {
			delete(c.extraReq, k)
		}
	}
	for k, t := range c.ignored {
		if now.Sub(t) > 10*time.Minute {
			delete(c.ignored, k)
		}
	}
	// Sockets that never started a handshake. (Ignored dev-server sockets
	// stay, so their frames keep being dropped.)
	for k, w := range c.sockets {
		if w.id == 0 && !w.ignored && now.Sub(w.createdAt) > stallAfter {
			delete(c.sockets, k)
		}
	}
}

// ---- helpers ----

func wallTime(w float64, fallback time.Time) time.Time {
	if w <= 0 {
		return fallback
	}
	return time.UnixMicro(int64(w * 1e6))
}

func setURL(r *model.Request, raw string) {
	r.URL = raw
	u, err := url.Parse(raw)
	if err != nil {
		r.Host, r.Path, r.Query = "", raw, nil
		return
	}
	r.Host = u.Host
	r.Path = u.EscapedPath()
	if r.Path == "" {
		r.Path = "/"
	}
	if q := u.Query(); len(q) > 0 {
		r.Query = q
	} else {
		r.Query = nil
	}
}

func convertHeaders(h map[string]any) model.Headers {
	if len(h) == 0 {
		return nil
	}
	out := make(model.Headers, len(h))
	for k, v := range h {
		switch s := v.(type) {
		case string:
			out[k] = s
		default:
			out[k] = fmt.Sprint(v)
		}
	}
	return out
}

func headerValue(h model.Headers, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

const maxFrames = 40

func convertInitiator(in cdp.NetInitiator) *model.Initiator {
	out := &model.Initiator{Type: in.Type, URL: in.URL}
	if in.LineNumber != nil {
		out.Line = int(*in.LineNumber) + 1
	}
	out.Stack = ConvertStack(in.Stack)
	if out.Type == "" && out.URL == "" && len(out.Stack) == 0 {
		return nil
	}
	return out
}

// ConvertStack flattens a CDP stack trace (including async parents) into
// model frames with 1-based line/column numbers.
func ConvertStack(st *cdp.StackTrace) []model.StackFrame {
	var frames []model.StackFrame
	async := ""
	for s := st; s != nil && len(frames) < maxFrames; s = s.Parent {
		for i, cf := range s.CallFrames {
			if len(frames) >= maxFrames {
				break
			}
			f := model.StackFrame{
				Function: cf.FunctionName,
				URL:      cf.URL,
				Line:     cf.LineNumber + 1,
				Column:   cf.ColumnNumber + 1,
			}
			if i == 0 && async != "" {
				f.Async = async
			}
			frames = append(frames, f)
		}
		async = "async"
		if s.Parent != nil && s.Parent.Description != "" {
			async = s.Parent.Description
		}
	}
	return frames
}
