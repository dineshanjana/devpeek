package doctor

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// ---- reliability ----

var unreachableErrors = []string{"ERR_CONNECTION_REFUSED", "ERR_NAME_NOT_RESOLVED", "ERR_CONNECTION_RESET",
	"ERR_ADDRESS_UNREACHABLE", "ERR_CONNECTION_TIMED_OUT", "ERR_TIMED_OUT", "ERR_INTERNET_DISCONNECTED", "ERR_EMPTY_RESPONSE"}

func (r *run) unreachable() {
	type agg struct {
		err  string
		ids  []uint64
		urls map[string]bool
	}
	byHost := map[string]*agg{}
	var order []string
	for i := range r.reqs {
		q := &r.reqs[i]
		if q.Failure == nil || q.Failure.Canceled || q.Failure.CORSError != "" {
			continue
		}
		for _, e := range unreachableErrors {
			if strings.Contains(q.Failure.ErrorText, e) {
				a := byHost[q.Host]
				if a == nil {
					a = &agg{err: e, urls: map[string]bool{}}
					byHost[q.Host] = a
					order = append(order, q.Host)
				}
				a.ids = append(a.ids, q.ID)
				break
			}
		}
	}
	for _, h := range order {
		a := byHost[h]
		hint := "Is the server running and listening on that address? Check its terminal for a crash."
		if a.err == "ERR_NAME_NOT_RESOLVED" {
			hint = "The host name doesn't resolve. Check the API base URL in your environment config."
		}
		r.add(Finding{Rule: "unreachable-host", Category: CatReliability, Severity: SevError,
			Title:  fmt.Sprintf("%s is unreachable (%s)", h, a.err),
			Detail: plural(len(a.ids), "request", "requests") + " couldn't connect.",
			Hint:   hint, Count: len(a.ids), Requests: a.ids})
	}
}

var corsHints = map[string]string{
	"MissingAllowOriginHeader":            "The response has no Access-Control-Allow-Origin header. Add the frontend's origin to the server's CORS allow-list.",
	"PreflightMissingAllowOriginHeader":   "The preflight (OPTIONS) response has no Access-Control-Allow-Origin header. Make sure the server's CORS middleware also handles OPTIONS requests.",
	"AllowOriginMismatch":                 "Access-Control-Allow-Origin names a different origin than the page's. Allow the page's exact origin (scheme, host and port).",
	"PreflightAllowOriginMismatch":        "The preflight's Access-Control-Allow-Origin doesn't match the page's origin.",
	"PreflightInvalidStatus":              "The preflight (OPTIONS) request didn't get a 2xx status. The server must answer OPTIONS before its auth checks.",
	"MultipleAllowOriginValues":           "Access-Control-Allow-Origin was sent more than once (often both a proxy and the app add it). Send it once.",
	"WildcardOriginNotAllowed":            "Credentialed requests can't use Access-Control-Allow-Origin: *. Echo the specific allowed origin instead.",
	"PreflightDisallowedRedirect":         "The preflight was redirected (e.g. http→https or a trailing slash). Call the final URL directly.",
	"HeaderDisallowedByPreflightResponse": "The request sends a header the preflight didn't allow. Add it to Access-Control-Allow-Headers.",
	"MethodDisallowedByPreflightResponse": "The request method isn't in Access-Control-Allow-Methods.",
}

func (r *run) corsFailures() {
	type agg struct {
		ids         []uint64
		kind, param string
		origin, ep  string
	}
	groups := map[string]*agg{}
	var order []string
	for i := range r.reqs {
		q := &r.reqs[i]
		if q.Failure == nil || q.Failure.CORSError == "" {
			continue
		}
		ep := endpointLabel(q)
		k := ep + "|" + q.Failure.CORSError
		a := groups[k]
		if a == nil {
			a = &agg{kind: q.Failure.CORSError, param: q.Failure.CORSParameter, origin: header(q.RequestHeaders, "origin"), ep: ep}
			groups[k] = a
			order = append(order, k)
		}
		a.ids = append(a.ids, q.ID)
	}
	for _, k := range order {
		a := groups[k]
		hint := corsHints[a.kind]
		if hint == "" {
			hint = "The browser blocked the response because of the server's CORS headers. Check the CORS configuration for this route."
		}
		detail := "CORS error " + a.kind
		if a.param != "" {
			detail += " (" + a.param + ")"
		}
		if a.origin != "" {
			detail += "; page origin " + a.origin
		}
		r.add(Finding{Rule: "cors-failure", Category: CatReliability, Severity: SevError,
			Title: "CORS blocks " + a.ep, Detail: detail + ".", Hint: hint, Endpoint: a.ep, Count: len(a.ids), Requests: a.ids})
	}
}

func (r *run) failingEndpoints() {
	type agg struct {
		calls, fails int
		statuses     map[int]int
		ids          []uint64
		msg          string
		maxStatus    int
	}
	groups := map[string]*agg{}
	var order []string
	for i := range r.reqs {
		q := &r.reqs[i]
		if !(isAPI(q) || q.ResourceType == "document") || q.State != model.StateFinished || q.IsCanceled() {
			continue
		}
		ep := endpointLabel(q)
		a := groups[ep]
		if a == nil {
			a = &agg{statuses: map[int]int{}}
			groups[ep] = a
			order = append(order, ep)
		}
		a.calls++
		if q.Status < 400 {
			continue
		}
		a.fails++
		a.statuses[q.Status]++
		a.ids = append(a.ids, q.ID)
		if q.Status > a.maxStatus {
			a.maxStatus = q.Status
		}
		if m := errorMessage(q.ResponseBody); m != "" {
			a.msg = r.o.RedactText(m)
		}
	}
	for _, ep := range order {
		a := groups[ep]
		if a.fails == 0 {
			continue
		}
		sev := SevWarning
		if a.maxStatus >= 500 {
			sev = SevError
		}
		if a.maxStatus == 401 || a.maxStatus == 403 {
			sev = SevInfo // often expected (session checks), but worth seeing
		}
		var codes []string
		for s, n := range a.statuses {
			codes = append(codes, fmt.Sprintf("%d ×%d", s, n))
		}
		sort.Strings(codes)
		detail := fmt.Sprintf("%d of %d calls failed: %s.", a.fails, a.calls, strings.Join(codes, ", "))
		if a.msg != "" {
			detail += " Last error: " + a.msg
		}
		hint := "Open one with `devpeek inspect <id>` for the request body and response."
		switch {
		case a.maxStatus >= 500:
			hint = "A server error: check the backend logs for this route. `devpeek inspect <id>` shows what was sent."
		case a.statuses[400] > 0 || a.statuses[422] > 0:
			hint = "The server rejected the request data. Compare the request body (`devpeek inspect <id>`) with what the API expects."
		case a.statuses[404] > 0:
			hint = "Check the URL: a wrong path, a missing ID, or a route that isn't registered."
		}
		r.add(Finding{Rule: "failing-endpoint", Category: CatReliability, Severity: sev,
			Title: ep + " fails", Detail: detail, Hint: hint, Endpoint: ep, Count: a.fails, Requests: a.ids})
	}
}

// errorMessage pulls a short error message out of a response body.
func errorMessage(b model.Body) string {
	if b.State != model.BodyCaptured || b.Base64 || b.Text == "" {
		return ""
	}
	t := strings.TrimSpace(b.Text)
	if strings.HasPrefix(t, "{") {
		var m map[string]any
		if json.Unmarshal([]byte(t), &m) == nil {
			for _, k := range []string{"error", "message", "detail", "title", "error_description", "msg"} {
				switch v := m[k].(type) {
				case string:
					return clip(v, 160)
				case map[string]any:
					if s, ok := v["message"].(string); ok {
						return clip(s, 160)
					}
				}
			}
		}
	}
	if strings.HasPrefix(t, "<") {
		return ""
	}
	line, _, _ := strings.Cut(t, "\n")
	return clip(line, 160)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n] + "…"
}

func (r *run) consoleExceptions() {
	type agg struct {
		n   int
		loc string
	}
	exc := map[string]*agg{}
	var order []string
	errors := 0
	for _, e := range r.o.Console {
		if e.Source != "exception" {
			if e.Level == "error" {
				errors++
			}
			continue
		}
		msg, _, _ := strings.Cut(e.Text, "\n")
		msg = r.o.RedactText(clip(msg, 200))
		a := exc[msg]
		if a == nil {
			a = &agg{}
			exc[msg] = a
			order = append(order, msg)
		}
		a.n++
		if a.loc == "" && e.URL != "" {
			a.loc = fmt.Sprintf("%s:%d", r.o.RedactURL(e.URL), e.Line)
		}
	}
	for i, msg := range order {
		if i >= 5 {
			break
		}
		a := exc[msg]
		d := plural(a.n, "time", "times")
		if a.loc != "" {
			d += " at " + a.loc
		}
		r.add(Finding{Rule: "console-exceptions", Category: CatReliability, Severity: SevWarning,
			Title: "Uncaught exception: " + msg, Detail: "Thrown " + d + ".",
			Hint: "`devpeek console` shows the stack with source-mapped files.", Count: a.n})
	}
	if errors > 0 {
		r.add(Finding{Rule: "console-exceptions", Category: CatReliability, Severity: SevInfo,
			Title: plural(errors, "console error", "console errors") + " logged",
			Hint:  "`devpeek console` lists them.", Count: errors})
	}
}

// ---- performance ----

func (r *run) duplicates() {
	type agg struct {
		extra, worst int
		ids          []uint64
	}
	byEP := map[string]*agg{}
	var order []string
	keyed := map[string][]*model.Request{}
	var keys []string
	for _, q := range r.api {
		if q.IsCanceled() || q.Kind() == model.KindServerAction {
			continue
		}
		k := q.TabID + "|" + q.Method + "|" + q.URL + "|" + q.RequestBody.Text
		if _, ok := keyed[k]; !ok {
			keys = append(keys, k)
		}
		keyed[k] = append(keyed[k], q)
	}
	for _, k := range keys {
		list := keyed[k]
		if len(list) < 2 {
			continue
		}
		// clusters of starts within DupWindow of the previous one
		cluster := []*model.Request{list[0]}
		flush := func() {
			if len(cluster) >= 2 {
				ep := endpointLabel(cluster[0])
				a := byEP[ep]
				if a == nil {
					a = &agg{}
					byEP[ep] = a
					order = append(order, ep)
				}
				a.extra += len(cluster) - 1
				if len(cluster) > a.worst {
					a.worst = len(cluster)
				}
				for _, c := range cluster {
					a.ids = append(a.ids, c.ID)
				}
			}
		}
		for _, q := range list[1:] {
			if q.StartedAt.Sub(cluster[len(cluster)-1].StartedAt) <= r.o.DupWindow {
				cluster = append(cluster, q)
				continue
			}
			flush()
			cluster = []*model.Request{q}
		}
		flush()
	}
	for _, ep := range order {
		a := byEP[ep]
		sev := SevInfo
		if a.worst >= 3 {
			sev = SevWarning
		}
		r.add(Finding{Rule: "duplicate-requests", Category: CatPerformance, Severity: sev,
			Title:  "Duplicate requests to " + ep,
			Detail: fmt.Sprintf("The same request was sent %d times within %s (%s).", a.worst, r.o.DupWindow, plural(a.extra, "extra call", "extra calls")),
			Hint: "In development, React StrictMode runs effects twice, so pairs are often harmless; check a production build. " +
				"Otherwise share one request (a data cache such as TanStack Query or SWR, or fetch higher up the tree).",
			Endpoint: ep, Count: a.extra, Requests: a.ids})
	}
}

func (r *run) nPlusOne() {
	groups := map[string][]*model.Request{}
	var keys []string
	for _, q := range r.api {
		if q.IsCanceled() || q.Kind() == model.KindServerAction {
			continue
		}
		ep := endpointLabel(q)
		if !strings.Contains(ep, ":id") {
			continue
		}
		k := q.TabID + "|" + ep
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], q)
	}
	reported := map[string]bool{}
	for _, k := range keys {
		list := groups[k]
		ep := endpointLabel(list[0])
		if reported[ep] || len(list) < r.o.NPlusOneMin {
			continue
		}
		// sliding window over start times
		best, bestI, bestJ := 0, 0, 0
		i := 0
		for j := range list {
			for list[j].StartedAt.Sub(list[i].StartedAt) > r.o.NPlusOneWindow {
				i++
			}
			paths := map[string]bool{}
			for _, q := range list[i : j+1] {
				paths[q.Path] = true
			}
			if len(paths) > best {
				best, bestI, bestJ = len(paths), i, j
			}
		}
		if best < r.o.NPlusOneMin {
			continue
		}
		reported[ep] = true
		span := list[bestJ].StartedAt.Sub(list[bestI].StartedAt)
		var ids []uint64
		for _, q := range list[bestI : bestJ+1] {
			ids = append(ids, q.ID)
		}
		r.add(Finding{Rule: "n-plus-one", Category: CatPerformance, Severity: SevWarning,
			Title:    fmt.Sprintf("N+1 pattern: %d calls to %s", best, ep),
			Detail:   fmt.Sprintf("%d different IDs were requested one by one within %s.", best, span.Round(time.Millisecond)),
			Hint:     "Fetch them in one request (a batch endpoint such as ?ids=1,2,3, or include the related data in the list response).",
			Endpoint: ep, Count: best, Requests: ids})
	}
}

func (r *run) slowEndpoints() {
	type agg struct {
		durs, waits []float64
		ids         []uint64
	}
	groups := map[string]*agg{}
	var order []string
	for _, q := range r.api {
		if q.State != model.StateFinished || q.ResourceType == "eventsource" || q.DurationMs <= 0 {
			continue
		}
		ep := endpointLabel(q)
		a := groups[ep]
		if a == nil {
			a = &agg{}
			groups[ep] = a
			order = append(order, ep)
		}
		a.durs = append(a.durs, q.DurationMs)
		if q.Timing != nil && q.Timing.WaitMs > 0 {
			a.waits = append(a.waits, q.Timing.WaitMs)
		}
		if q.DurationMs >= r.o.SlowMs {
			a.ids = append(a.ids, q.ID)
		}
	}
	for _, ep := range order {
		a := groups[ep]
		p95 := percentile(a.durs, 0.95)
		if p95 < r.o.SlowMs {
			continue
		}
		avg := mean(a.durs)
		detail := fmt.Sprintf("p95 %s, average %s over %s.", ms(p95), ms(avg), plural(len(a.durs), "call", "calls"))
		hint := "Check what the endpoint does per request (queries, external calls), or cache the result."
		if w := mean(a.waits); w > 0 && w >= 0.8*avg {
			detail += fmt.Sprintf(" Almost all of it is server time (waiting %s for the first byte).", ms(w))
			hint = "The time is spent on the server before it answers: profile the handler and its database queries."
		}
		r.add(Finding{Rule: "slow-endpoint", Category: CatPerformance, Severity: SevWarning,
			Title: "Slow endpoint " + ep, Detail: detail, Hint: hint, Endpoint: ep, Count: len(a.ids), Requests: a.ids})
	}
}

func (r *run) waterfalls() {
	byTab := map[string][]*model.Request{}
	var tabs []string
	for _, q := range r.api {
		if q.State != model.StateFinished || q.DurationMs <= 0 {
			continue
		}
		if _, ok := byTab[q.TabID]; !ok {
			tabs = append(tabs, q.TabID)
		}
		byTab[q.TabID] = append(byTab[q.TabID], q)
	}
	type chain struct {
		reqs []*model.Request
		span time.Duration
	}
	var chains []chain
	end := func(q *model.Request) time.Time {
		return q.StartedAt.Add(time.Duration(q.DurationMs * float64(time.Millisecond)))
	}
	for _, t := range tabs {
		list := byTab[t]
		sort.SliceStable(list, func(i, j int) bool { return list[i].StartedAt.Before(list[j].StartedAt) })
		cur := []*model.Request{list[0]}
		flush := func() {
			if len(cur) >= 3 {
				span := end(cur[len(cur)-1]).Sub(cur[0].StartedAt)
				if span >= 300*time.Millisecond {
					chains = append(chains, chain{append([]*model.Request(nil), cur...), span})
				}
			}
		}
		for _, q := range list[1:] {
			prev := cur[len(cur)-1]
			gap := q.StartedAt.Sub(end(prev))
			overlapsOthers := false
			for _, c := range cur[:len(cur)-1] {
				if q.StartedAt.Before(end(c)) {
					overlapsOthers = true
				}
			}
			if gap >= -5*time.Millisecond && gap <= 100*time.Millisecond && !overlapsOthers {
				cur = append(cur, q)
				continue
			}
			flush()
			cur = []*model.Request{q}
		}
		flush()
	}
	sort.SliceStable(chains, func(i, j int) bool { return chains[i].span > chains[j].span })
	for i, c := range chains {
		if i >= 3 {
			break
		}
		var steps []string
		var idn []uint64
		for _, q := range c.reqs {
			steps = append(steps, endpointLabel(q))
			idn = append(idn, q.ID)
		}
		r.add(Finding{Rule: "waterfall", Category: CatPerformance, Severity: SevInfo,
			Title:  fmt.Sprintf("Request waterfall: %d requests ran one after another (%s)", len(c.reqs), c.span.Round(time.Millisecond)),
			Detail: "Each started only after the previous finished: " + strings.Join(steps, " → ") + ".",
			Hint:   "If a request doesn't need the previous one's result, start them together (Promise.all), or let one endpoint return the combined data.",
			Count:  len(c.reqs), Requests: idn})
	}
}

func (r *run) largeResponses() {
	type agg struct {
		maxBytes int64
		maxItems int
		ids      []uint64
		compress bool
	}
	big := map[string]*agg{}
	var order []string
	uncompressed := map[string]*agg{}
	var uorder []string
	for i := range r.reqs {
		q := &r.reqs[i]
		if !(isAPI(q) || q.ResourceType == "document") || q.State != model.StateFinished {
			continue
		}
		size := q.ResponseBody.Size
		if size == 0 {
			size = int64(len(q.ResponseBody.Text))
		}
		if q.EncodedSize > size {
			size = q.EncodedSize
		}
		items := 0
		if isAPI(q) {
			items = arrayItems(q.ResponseBody)
		}
		ep := endpointLabel(q)
		if (isAPI(q) && size >= r.o.LargeBytes) || items >= r.o.BigArray {
			a := big[ep]
			if a == nil {
				a = &agg{}
				big[ep] = a
				order = append(order, ep)
			}
			a.maxBytes = max(a.maxBytes, size)
			a.maxItems = max(a.maxItems, items)
			a.ids = append(a.ids, q.ID)
		}
		decoded := q.ResponseBody.Size
		if decoded >= 100<<10 && !hasHeader(q.ResponseHeaders, "content-encoding") && textual(q.MIMEType) {
			a := uncompressed[q.Host]
			if a == nil {
				a = &agg{}
				uncompressed[q.Host] = a
				uorder = append(uorder, q.Host)
			}
			a.maxBytes = max(a.maxBytes, decoded)
			a.ids = append(a.ids, q.ID)
		}
	}
	for _, ep := range order {
		a := big[ep]
		var parts []string
		if a.maxBytes >= r.o.LargeBytes {
			parts = append(parts, fmt.Sprintf("up to %s", size(a.maxBytes)))
		}
		if a.maxItems >= r.o.BigArray {
			parts = append(parts, fmt.Sprintf("%d items in one response", a.maxItems))
		}
		r.add(Finding{Rule: "large-response", Category: CatPerformance, Severity: SevWarning,
			Title: "Large responses from " + ep, Detail: "Responses are " + strings.Join(parts, ", ") + ".",
			Hint:     "Paginate (limit/cursor), return only the fields the page needs, or load the rest on demand.",
			Endpoint: ep, Count: len(a.ids), Requests: a.ids})
	}
	for _, h := range uorder {
		a := uncompressed[h]
		r.add(Finding{Rule: "uncompressed-response", Category: CatPerformance, Severity: r.devSev(h, SevWarning),
			Title:  "Uncompressed responses from " + h,
			Detail: fmt.Sprintf("%s of 100 KB or more were sent without compression (largest %s).", plural(len(a.ids), "response", "responses"), size(a.maxBytes)),
			Hint:   "Enable gzip or brotli on the server or reverse proxy. Dev servers often skip this; check production.",
			Count:  len(a.ids), Requests: a.ids})
	}
}

func textual(mime string) bool {
	m := strings.ToLower(mime)
	return strings.Contains(m, "json") || strings.HasPrefix(m, "text/") || strings.Contains(m, "javascript") || strings.Contains(m, "xml")
}

// arrayItems returns the length of the top-level JSON array, or of the
// largest array directly under the top-level object.
func arrayItems(b model.Body) int {
	if b.State != model.BodyCaptured || b.Base64 || b.Truncated {
		return 0
	}
	t := strings.TrimSpace(b.Text)
	switch {
	case strings.HasPrefix(t, "["):
		var a []json.RawMessage
		if json.Unmarshal([]byte(t), &a) == nil {
			return len(a)
		}
	case strings.HasPrefix(t, "{"):
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(t), &m) == nil {
			n := 0
			for _, v := range m {
				var a []json.RawMessage
				if len(v) > 0 && v[0] == '[' && json.Unmarshal(v, &a) == nil && len(a) > n {
					n = len(a)
				}
			}
			return n
		}
	}
	return 0
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	i := int(float64(len(s))*p+0.5) - 1
	return s[max(0, min(i, len(s)-1))]
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	t := 0.0
	for _, x := range v {
		t += x
	}
	return t / float64(len(v))
}

// ---- security ----

var jwtInURL = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.eyJ[A-Za-z0-9_-]{4,}\.`)

func (r *run) tokenInURL() {
	sensitive := map[string]bool{}
	for _, p := range r.o.SensitiveQuery {
		sensitive[strings.ToLower(strings.ReplaceAll(p, "-", "_"))] = true
	}
	type agg struct {
		params map[string]bool
		ids    []uint64
		host   string
		jwt    bool
	}
	groups := map[string]*agg{}
	var order []string
	for i := range r.reqs {
		q := &r.reqs[i]
		var hits []string
		for name, vals := range q.Query {
			if sensitive[strings.ToLower(strings.ReplaceAll(name, "-", "_"))] {
				for _, v := range vals {
					if v != "" {
						hits = append(hits, name)
						break
					}
				}
			}
		}
		jwt := jwtInURL.MatchString(q.URL)
		if len(hits) == 0 && !jwt {
			continue
		}
		ep := endpointLabel(q)
		a := groups[ep]
		if a == nil {
			a = &agg{params: map[string]bool{}, host: q.Host}
			groups[ep] = a
			order = append(order, ep)
		}
		for _, h := range hits {
			a.params[h] = true
		}
		a.jwt = a.jwt || jwt
		a.ids = append(a.ids, q.ID)
	}
	for _, ep := range order {
		a := groups[ep]
		var names []string
		for p := range a.params {
			names = append(names, p)
		}
		sort.Strings(names)
		what := ""
		switch {
		case len(names) > 0 && a.jwt:
			what = "query parameters " + strings.Join(names, ", ") + " and a JWT"
		case len(names) > 0:
			what = "query parameter " + strings.Join(names, ", ")
		default:
			what = "a JWT"
		}
		sev := SevError
		if r.local(a.host) {
			sev = SevWarning
		}
		r.add(Finding{Rule: "token-in-url", Category: CatSecurity, Severity: sev,
			Title:    "Secret in the URL of " + ep,
			Detail:   "The URL carries " + what + ". URLs end up in server logs, browser history, proxies and Referer headers.",
			Hint:     "Send credentials in a header (Authorization) or a cookie instead. For one-time links, use short-lived single-use tokens.",
			Endpoint: ep, Count: len(a.ids), Requests: a.ids})
	}
}

func (r *run) riskyCORS() {
	// One finding per host and problem: a CORS policy is usually set once
	// per server, so listing every endpoint separately is noise.
	type agg struct {
		host, reason string
		sev          Severity
		eps          []string
		seen         map[string]bool
		ids          []uint64
	}
	groups := map[string]*agg{}
	var order []string
	for i := range r.reqs {
		q := &r.reqs[i]
		acao := strings.TrimSpace(header(q.ResponseHeaders, "access-control-allow-origin"))
		if acao == "" {
			continue
		}
		acac := strings.EqualFold(strings.TrimSpace(header(q.ResponseHeaders, "access-control-allow-credentials")), "true")
		var reason string
		var sev Severity
		switch {
		case acao == "*" && acac:
			reason, sev = "Access-Control-Allow-Origin: * together with Access-Control-Allow-Credentials: true. Browsers reject this for credentialed requests, and it signals an overly broad policy.", SevWarning
		case strings.EqualFold(acao, "null"):
			reason, sev = "Access-Control-Allow-Origin: null. Sandboxed iframes and local files send Origin: null, so this lets any of them read the response.", SevWarning
		case acao == "*" && (hasHeader(q.RequestHeaders, "authorization") || hasHeader(q.RequestHeaders, "cookie")):
			reason, sev = "Access-Control-Allow-Origin: * on endpoints that receive credentials. Any website can read responses that don't need cookies.", SevInfo
		default:
			continue
		}
		host := hostOf(q.URL)
		k := host + "\x00" + reason
		a := groups[k]
		if a == nil {
			a = &agg{host: host, reason: reason, sev: sev, seen: map[string]bool{}}
			groups[k] = a
			order = append(order, k)
		}
		if ep := endpointLabel(q); !a.seen[ep] {
			a.seen[ep] = true
			a.eps = append(a.eps, ep)
		}
		a.ids = append(a.ids, q.ID)
	}
	for _, k := range order {
		a := groups[k]
		title, detail, ep := "Risky CORS policy on "+a.eps[0], a.reason, a.eps[0]
		if len(a.eps) > 1 {
			title = fmt.Sprintf("Risky CORS policy on %s (%d endpoints)", a.host, len(a.eps))
			shown := a.eps
			if len(shown) > 5 {
				shown = shown[:5]
			}
			detail += " Endpoints: " + strings.Join(shown, ", ")
			if len(a.eps) > len(shown) {
				detail += fmt.Sprintf(" and %d more", len(a.eps)-len(shown))
			}
			detail += "."
			ep = ""
		}
		r.add(Finding{Rule: "risky-cors", Category: CatSecurity, Severity: a.sev, Title: title,
			Detail: detail, Hint: "Allow a fixed list of trusted origins and echo the matching one; never reflect arbitrary origins with credentials.",
			Endpoint: ep, Count: len(a.ids), Requests: a.ids})
	}
}

var sessionCookie = regexp.MustCompile(`(?i)(sess|sid|token|auth|jwt|login|remember|csrf|xsrf)`)

func (r *run) insecureCookies() {
	type issue struct {
		host  string
		sev   Severity
		probs map[string]bool
		ids   []uint64
	}
	byCookie := map[string]*issue{}
	var order []string
	for i := range r.reqs {
		q := &r.reqs[i]
		sc := header(q.ResponseHeaders, "set-cookie")
		if sc == "" {
			continue
		}
		https := strings.HasPrefix(q.URL, "https://")
		for _, line := range strings.Split(sc, "\n") {
			parts := strings.Split(line, ";")
			name, _, _ := strings.Cut(strings.TrimSpace(parts[0]), "=")
			if name == "" {
				continue
			}
			attrs := map[string]string{}
			for _, p := range parts[1:] {
				k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
				attrs[strings.ToLower(k)] = strings.ToLower(strings.TrimSpace(v))
			}
			_, secure := attrs["secure"]
			_, httpOnly := attrs["httponly"]
			sameSite, hasSameSite := attrs["samesite"]
			var probs []string
			sev := SevInfo
			if https && !secure {
				probs = append(probs, "no Secure flag (can be sent over plain HTTP)")
				sev = SevWarning
			}
			if sameSite == "none" && !secure {
				probs = append(probs, "SameSite=None without Secure (browsers reject it)")
				sev = SevWarning
			}
			if sessionCookie.MatchString(name) && !strings.Contains(strings.ToLower(name), "csrf") && !strings.Contains(strings.ToLower(name), "xsrf") {
				if !httpOnly {
					probs = append(probs, "no HttpOnly flag (page scripts, and XSS, can read it)")
					sev = r.devSev(q.Host, SevWarning)
				}
				if !hasSameSite {
					probs = append(probs, "no SameSite attribute (relies on the browser default)")
				}
			}
			if len(probs) == 0 {
				continue
			}
			is := byCookie[name]
			if is == nil {
				is = &issue{host: q.Host, sev: sev, probs: map[string]bool{}}
				byCookie[name] = is
				order = append(order, name)
			}
			if sev.rank() < is.sev.rank() {
				is.sev = sev
			}
			for _, p := range probs {
				is.probs[p] = true
			}
			is.ids = append(is.ids, q.ID)
		}
	}
	for _, name := range order {
		is := byCookie[name]
		var probs []string
		for p := range is.probs {
			probs = append(probs, p)
		}
		sort.Strings(probs)
		r.add(Finding{Rule: "insecure-cookie", Category: CatSecurity, Severity: is.sev,
			Title: fmt.Sprintf("Cookie %q set by %s is missing protections", name, is.host), Detail: strings.Join(probs, "; ") + ".",
			Hint: "Session cookies should be HttpOnly, Secure and SameSite=Lax (or Strict).", Count: len(is.ids), Requests: is.ids})
	}
}

func (r *run) securityHeaders() {
	type agg struct {
		missing map[string]bool
		id      uint64
		https   bool
	}
	byHost := map[string]*agg{}
	var order []string
	for i := range r.reqs {
		q := &r.reqs[i]
		if q.ResourceType != "document" || q.Status != 200 || !strings.Contains(strings.ToLower(q.MIMEType), "html") {
			continue
		}
		h := q.ResponseHeaders
		csp := header(h, "content-security-policy")
		var missing []string
		if csp == "" {
			if header(h, "content-security-policy-report-only") != "" {
				missing = append(missing, "Content-Security-Policy (only Report-Only is set)")
			} else {
				missing = append(missing, "Content-Security-Policy")
			}
		}
		if !strings.EqualFold(strings.TrimSpace(header(h, "x-content-type-options")), "nosniff") {
			missing = append(missing, "X-Content-Type-Options: nosniff")
		}
		if header(h, "x-frame-options") == "" && !strings.Contains(strings.ToLower(csp), "frame-ancestors") {
			missing = append(missing, "X-Frame-Options or CSP frame-ancestors (clickjacking)")
		}
		if header(h, "referrer-policy") == "" {
			missing = append(missing, "Referrer-Policy")
		}
		https := strings.HasPrefix(q.URL, "https://")
		if https && header(h, "strict-transport-security") == "" {
			missing = append(missing, "Strict-Transport-Security")
		}
		if len(missing) == 0 {
			continue
		}
		a := byHost[q.Host]
		if a == nil {
			a = &agg{missing: map[string]bool{}, https: https}
			byHost[q.Host] = a
			order = append(order, q.Host)
		}
		for _, m := range missing {
			a.missing[m] = true
		}
		a.id = q.ID
	}
	for _, host := range order {
		a := byHost[host]
		var m []string
		for k := range a.missing {
			m = append(m, k)
		}
		sort.Strings(m)
		r.add(Finding{Rule: "missing-security-headers", Category: CatSecurity, Severity: r.devSev(host, SevWarning),
			Title: "Pages from " + host + " lack security headers", Detail: "Missing: " + strings.Join(m, "; ") + ".",
			Hint:  "Set them in the server or framework config (e.g. Next.js headers() in next.config, helmet for Express) so production pages send them.",
			Count: len(m), Requests: []uint64{a.id}})
	}
}

func (r *run) mixedContent() {
	type agg struct {
		ids  []uint64
		page string
	}
	byHost := map[string]*agg{}
	var order []string
	for i := range r.reqs {
		q := &r.reqs[i]
		page := r.docURL[navKey(q)]
		if !strings.HasPrefix(page, "https://") || q.ResourceType == "document" {
			continue
		}
		if !(strings.HasPrefix(q.URL, "http://") || strings.HasPrefix(q.URL, "ws://")) || r.local(q.Host) {
			continue
		}
		a := byHost[q.Host]
		if a == nil {
			a = &agg{page: hostOf(page)}
			byHost[q.Host] = a
			order = append(order, q.Host)
		}
		a.ids = append(a.ids, q.ID)
	}
	for _, h := range order {
		a := byHost[h]
		r.add(Finding{Rule: "mixed-content", Category: CatSecurity, Severity: SevError,
			Title:  "HTTPS page loads plain-HTTP content from " + h,
			Detail: fmt.Sprintf("%s from %s used http:// or ws://; browsers block or warn about these.", plural(len(a.ids), "request", "requests"), a.page),
			Hint:   "Load it over https:// (or wss://).", Count: len(a.ids), Requests: a.ids})
	}
}

func (r *run) thirdParty() {
	if len(r.pages) == 0 {
		return
	}
	first := map[string]bool{}
	for h := range r.pages {
		first[site(h)] = true
	}
	type agg struct {
		n     int
		types map[string]bool
		id    uint64
	}
	hosts := map[string]*agg{}
	for i := range r.reqs {
		q := &r.reqs[i]
		if q.Host == "" || r.local(q.Host) || first[site(q.Host)] {
			continue
		}
		a := hosts[q.Host]
		if a == nil {
			a = &agg{types: map[string]bool{}}
			hosts[q.Host] = a
		}
		a.n++
		a.types[q.ResourceType] = true
		a.id = q.ID
	}
	if len(hosts) == 0 {
		return
	}
	names := make([]string, 0, len(hosts))
	for h := range hosts {
		names = append(names, h)
	}
	sort.Slice(names, func(i, j int) bool { return hosts[names[i]].n > hosts[names[j]].n })
	var parts []string
	var ids []uint64
	total := 0
	for i, h := range names {
		total += hosts[h].n
		if i < 10 {
			var ts []string
			for t := range hosts[h].types {
				ts = append(ts, t)
			}
			sort.Strings(ts)
			parts = append(parts, fmt.Sprintf("%s (%d: %s)", h, hosts[h].n, strings.Join(ts, ", ")))
			ids = append(ids, hosts[h].id)
		}
	}
	if len(names) > 10 {
		parts = append(parts, fmt.Sprintf("and %d more", len(names)-10))
	}
	r.add(Finding{Rule: "third-party-hosts", Category: CatPrivacy, Severity: SevInfo,
		Title:  fmt.Sprintf("%s to %s", plural(total, "request goes", "requests go"), plural(len(names), "third-party host", "third-party hosts")),
		Detail: strings.Join(parts, "; ") + ".",
		Hint:   "Each one sees your users' IP addresses and can slow page loads. Check that every one is expected and covered by your privacy policy.",
		Count:  total, Requests: ids})
}

// site approximates the registrable domain: the last two labels.
func site(hostport string) string {
	h := hostport
	if i := strings.LastIndexByte(h, ':'); i > 0 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	labels := strings.Split(strings.Trim(h, "[]"), ".")
	if len(labels) <= 2 {
		return h
	}
	return strings.Join(labels[len(labels)-2:], ".")
}
