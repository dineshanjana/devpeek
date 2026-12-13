// Package har converts captured requests to HAR 1.2, the format DevTools,
// Charles, Fiddler and most HTTP tools can import.
package har

import (
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Log is the top-level HAR document ({"log": ...}).
type Log struct {
	Log Body `json:"log"`
}

// Body is the HAR "log" object.
type Body struct {
	Version string  `json:"version"`
	Creator Creator `json:"creator"`
	Pages   []Page  `json:"pages"`
	Entries []Entry `json:"entries"`
	Comment string  `json:"comment,omitempty"`
}

type Creator struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type Page struct {
	StartedDateTime string      `json:"startedDateTime"`
	ID              string      `json:"id"`
	Title           string      `json:"title"`
	PageTimings     PageTimings `json:"pageTimings"`
}

type PageTimings struct {
	OnContentLoad float64 `json:"onContentLoad"`
	OnLoad        float64 `json:"onLoad"`
}

type Entry struct {
	Pageref         string   `json:"pageref,omitempty"`
	StartedDateTime string   `json:"startedDateTime"`
	Time            float64  `json:"time"`
	Request         Request  `json:"request"`
	Response        Response `json:"response"`
	Cache           struct{} `json:"cache"`
	Timings         Timings  `json:"timings"`
	ServerIPAddress string   `json:"serverIPAddress,omitempty"`
	Comment         string   `json:"comment,omitempty"`
	// Extensions used by Chrome DevTools.
	ResourceType string `json:"_resourceType,omitempty"`
	DevpeekID    uint64 `json:"_devpeekId,omitempty"`
}

type NV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type Request struct {
	Method      string    `json:"method"`
	URL         string    `json:"url"`
	HTTPVersion string    `json:"httpVersion"`
	Cookies     []NV      `json:"cookies"`
	Headers     []NV      `json:"headers"`
	QueryString []NV      `json:"queryString"`
	PostData    *PostData `json:"postData,omitempty"`
	HeadersSize int       `json:"headersSize"`
	BodySize    int64     `json:"bodySize"`
}

type PostData struct {
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
	Comment  string `json:"comment,omitempty"`
}

type Response struct {
	Status      int     `json:"status"`
	StatusText  string  `json:"statusText"`
	HTTPVersion string  `json:"httpVersion"`
	Cookies     []NV    `json:"cookies"`
	Headers     []NV    `json:"headers"`
	Content     Content `json:"content"`
	RedirectURL string  `json:"redirectURL"`
	HeadersSize int     `json:"headersSize"`
	BodySize    int64   `json:"bodySize"`
	Error       string  `json:"_error,omitempty"`
}

type Content struct {
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text,omitempty"`
	Encoding string `json:"encoding,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

// Timings follow HAR: -1 means "not applicable".
type Timings struct {
	Blocked float64 `json:"blocked"`
	DNS     float64 `json:"dns"`
	Connect float64 `json:"connect"`
	Send    float64 `json:"send"`
	Wait    float64 `json:"wait"`
	Receive float64 `json:"receive"`
	SSL     float64 `json:"ssl"`
}

// TabTitle supplies a page title for a tab ID (may return "").
type TabTitle func(tabID string) string

// Build converts requests (chronological, already redacted if wanted) to a
// HAR log. Each redirect hop becomes its own entry, like in DevTools.
func Build(reqs []model.Request, creatorVersion string, title TabTitle, comment string) Log {
	l := Log{Log: Body{Version: "1.2", Creator: Creator{Name: "devpeek", Version: creatorVersion}, Comment: comment,
		Pages: []Page{}, Entries: []Entry{}}}
	pages := map[string]bool{}
	for _, r := range reqs {
		if r.State == model.StatePending {
			continue
		}
		pageID := ""
		if r.TabID != "" {
			pageID = "tab_" + r.TabID
			if !pages[pageID] {
				pages[pageID] = true
				t := ""
				if title != nil {
					t = title(r.TabID)
				}
				l.Log.Pages = append(l.Log.Pages, Page{StartedDateTime: ts(r.StartedAt), ID: pageID, Title: t,
					PageTimings: PageTimings{OnContentLoad: -1, OnLoad: -1}})
			}
		}
		for _, h := range r.Redirects {
			l.Log.Entries = append(l.Log.Entries, redirectEntry(r, h, pageID))
		}
		l.Log.Entries = append(l.Log.Entries, entry(r, pageID))
	}
	return l
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func httpVersion(p string) string {
	switch strings.ToLower(p) {
	case "":
		return "HTTP/1.1"
	case "h2":
		return "HTTP/2.0"
	case "h3":
		return "HTTP/3.0"
	}
	return strings.ToUpper(p)
}

func headers(h model.Headers) []NV {
	out := make([]NV, 0, len(h))
	for k, v := range h {
		// Chrome joins repeated headers (e.g. Set-Cookie) with newlines.
		for _, part := range strings.Split(v, "\n") {
			out = append(out, NV{k, part})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func header(h model.Headers, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func requestCookies(h model.Headers) []NV {
	out := []NV{}
	for _, part := range strings.Split(header(h, "cookie"), ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && name != "" {
			out = append(out, NV{name, value})
		}
	}
	return out
}

func responseCookies(h model.Headers) []NV {
	out := []NV{}
	for _, line := range strings.Split(header(h, "set-cookie"), "\n") {
		first, _, _ := strings.Cut(line, ";")
		name, value, ok := strings.Cut(strings.TrimSpace(first), "=")
		if ok && name != "" {
			out = append(out, NV{name, value})
		}
	}
	return out
}

func query(raw string) []NV {
	out := []NV{}
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return out
	}
	for _, part := range strings.Split(u.RawQuery, "&") {
		k, v, _ := strings.Cut(part, "=")
		dk, err1 := url.QueryUnescape(k)
		dv, err2 := url.QueryUnescape(v)
		if err1 != nil {
			dk = k
		}
		if err2 != nil {
			dv = v
		}
		out = append(out, NV{dk, dv})
	}
	return out
}

func requestPart(r model.Request, rawURL, method string) Request {
	req := Request{
		Method: method, URL: rawURL, HTTPVersion: httpVersion(r.Protocol),
		Cookies: requestCookies(r.RequestHeaders), Headers: headers(r.RequestHeaders), QueryString: query(rawURL),
		HeadersSize: -1, BodySize: 0,
	}
	b := r.RequestBody
	if b.State == model.BodyCaptured && b.Text != "" {
		req.PostData = &PostData{MimeType: header(r.RequestHeaders, "content-type"), Text: b.Text}
		req.BodySize = int64(len(b.Text))
		if b.Truncated {
			req.PostData.Comment = "truncated by devpeek"
		}
	} else if b.State != model.BodyNone && b.State != model.BodyEmpty {
		req.PostData = &PostData{MimeType: header(r.RequestHeaders, "content-type"), Comment: "body not captured: " + string(b.State)}
	}
	return req
}

func entry(r model.Request, pageID string) Entry {
	e := Entry{
		Pageref: pageID, StartedDateTime: ts(r.StartedAt), Time: round(r.DurationMs),
		ResourceType: r.ResourceType, DevpeekID: r.ID,
		ServerIPAddress: serverIP(r.RemoteAddress),
	}
	e.Request = requestPart(r, r.URL, r.Method)
	e.Response = Response{
		Status: r.Status, StatusText: r.StatusText, HTTPVersion: httpVersion(r.Protocol),
		Cookies: responseCookies(r.ResponseHeaders), Headers: headers(r.ResponseHeaders),
		RedirectURL: header(r.ResponseHeaders, "location"), HeadersSize: -1, BodySize: r.EncodedSize,
		Content: Content{MimeType: r.MIMEType, Size: r.ResponseBody.Size},
	}
	if e.Response.Headers == nil {
		e.Response.Headers = []NV{}
	}
	if r.EncodedSize == 0 {
		e.Response.BodySize = -1
	}
	switch b := r.ResponseBody; b.State {
	case model.BodyCaptured:
		e.Response.Content.Text = b.Text
		if b.Base64 {
			e.Response.Content.Encoding = "base64"
		}
		if e.Response.Content.Size == 0 {
			e.Response.Content.Size = int64(len(b.Text))
		}
		if b.Truncated {
			e.Response.Content.Comment = "truncated by devpeek"
		}
	case model.BodyNone, model.BodyEmpty:
	default:
		e.Response.Content.Comment = "body not captured: " + string(b.State)
		if b.Reason != "" {
			e.Response.Content.Comment += " (" + b.Reason + ")"
		}
	}
	if r.Failure != nil {
		e.Response.Error = r.Failure.ErrorText
		if r.Failure.CORSError != "" {
			e.Response.Error += " (CORS " + r.Failure.CORSError + ")"
		}
	}
	e.Timings = timings(r)
	return e
}

func redirectEntry(r model.Request, h model.Redirect, pageID string) Entry {
	e := Entry{Pageref: pageID, StartedDateTime: ts(r.StartedAt), Time: 0, ResourceType: r.ResourceType,
		Comment: "redirect hop"}
	method := h.Method
	if method == "" {
		method = r.Method
	}
	e.Request = requestPart(model.Request{Protocol: r.Protocol, RequestHeaders: r.RequestHeaders}, h.URL, method)
	e.Response = Response{Status: h.Status, StatusText: h.StatusText, HTTPVersion: httpVersion(r.Protocol),
		Cookies: responseCookies(h.ResponseHeaders), Headers: headers(h.ResponseHeaders), RedirectURL: h.Location,
		HeadersSize: -1, BodySize: -1, Content: Content{MimeType: "x-unknown"}}
	e.Timings = Timings{Blocked: -1, DNS: -1, Connect: -1, Send: 0, Wait: 0, Receive: 0, SSL: -1}
	return e
}

func timings(r model.Request) Timings {
	t := r.Timing
	if t == nil {
		return Timings{Blocked: -1, DNS: -1, Connect: -1, Send: 0, Wait: round(r.DurationMs), Receive: 0, SSL: -1}
	}
	neg := func(v float64) float64 {
		if v < 0 {
			return -1
		}
		return round(v)
	}
	nn := func(v float64) float64 { // send/wait/receive must be >= 0
		if v < 0 {
			return 0
		}
		return round(v)
	}
	out := Timings{Blocked: -1, DNS: neg(t.DNSMs), Connect: neg(t.ConnectMs), SSL: neg(t.SSLMs),
		Send: nn(t.SendMs), Wait: nn(t.WaitMs), Receive: nn(t.ReceiveMs)}
	// Whatever isn't accounted for is time spent queued/blocked.
	sum := out.Send + out.Wait + out.Receive
	for _, v := range []float64{out.DNS, out.Connect} {
		if v > 0 {
			sum += v
		}
	}
	if gap := r.DurationMs - sum; gap > 0.05 {
		out.Blocked = round(gap)
	}
	return out
}

func serverIP(addr string) string {
	if addr == "" {
		return ""
	}
	if strings.HasPrefix(addr, "[") {
		if i := strings.Index(addr, "]"); i > 0 {
			return addr[1:i]
		}
	}
	if i := strings.LastIndexByte(addr, ':'); i > 0 {
		return addr[:i]
	}
	return addr
}

func round(f float64) float64 { return float64(int64(f*1000+0.5)) / 1000 }
