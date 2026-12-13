// Package apispec turns captured traffic into API operations with inferred
// request and response schemas, and renders them as OpenAPI 3.1.
package apispec

import (
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/schema"
)

// Operation is one method + path template on one host.
type Operation struct {
	Method      string   `json:"method"`
	Host        string   `json:"host"`
	Scheme      string   `json:"scheme"`
	Path        string   `json:"path"`    // OpenAPI template: /api/users/{userId}
	Pattern     string   `json:"pattern"` // Devpeek pattern: /api/users/:id
	OperationID string   `json:"operation_id"`
	PathParams  []*Param `json:"path_params,omitempty"`
	Query       []*Param `json:"query,omitempty"`
	Request     *Body    `json:"request,omitempty"`
	// Responses by status code.
	Responses  map[int]*Body `json:"responses"`
	Calls      int           `json:"calls"`
	RequestIDs []uint64      `json:"request_ids"` // newest last, at most 10
	Auth       []string      `json:"auth,omitempty"`
	Examples   []string      `json:"examples"` // example paths
}

// Param is a path or query parameter.
type Param struct {
	Name     string         `json:"name"`
	Schema   *schema.Schema `json:"-"`
	Required bool           `json:"required"`
	Example  string         `json:"example,omitempty"`
	seen     int
}

// Body is a request or response body for one content type.
type Body struct {
	ContentType string         `json:"content_type"`
	Schema      *schema.Schema `json:"-"`
	Example     any            `json:"-"` // newest parsed sample
	Samples     int            `json:"samples"`
	// Unparsed bodies (HTML, text, binary) only record the content type.
	Opaque bool `json:"opaque,omitempty"`
}

// Spec is the set of operations inferred from traffic.
type Spec struct {
	Operations []*Operation
	Skipped    map[string]int // reason -> count
}

// Usable reports whether a request describes an API operation: a finished
// fetch/XHR with a status, not a CORS preflight, WebSocket or framework
// call (Next.js server actions and RSC fetches aren't REST endpoints).
func Usable(r *model.Request) (bool, string) {
	switch {
	case r.ResourceType != "fetch" && r.ResourceType != "xhr":
		return false, "not fetch/XHR"
	case r.Status == 0:
		return false, "no response"
	case r.Kind() == model.KindServerAction:
		return false, "Next.js server action"
	case r.Kind() == model.KindRSC:
		return false, "Next.js RSC fetch"
	}
	return true, ""
}

// Build groups requests (oldest first) into operations.
func Build(reqs []model.Request) *Spec {
	sp := &Spec{Skipped: map[string]int{}}
	byKey := map[string]*Operation{}
	for i := range reqs {
		r := &reqs[i]
		if ok, why := Usable(r); !ok {
			sp.Skipped[why]++
			continue
		}
		pat := endpoints.Pattern(r.Path)
		key := r.Method + " " + r.Host + " " + pat
		op := byKey[key]
		if op == nil {
			op = newOperation(r, pat)
			byKey[key] = op
			sp.Operations = append(sp.Operations, op)
		}
		op.add(r)
	}
	for _, op := range sp.Operations {
		op.finish()
	}
	sort.SliceStable(sp.Operations, func(i, j int) bool {
		a, b := sp.Operations[i], sp.Operations[j]
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return methodRank(a.Method) < methodRank(b.Method)
	})
	return sp
}

func newOperation(r *model.Request, pat string) *Operation {
	scheme := "http"
	if u, err := url.Parse(r.URL); err == nil && u.Scheme != "" {
		scheme = u.Scheme
	}
	op := &Operation{Method: r.Method, Host: r.Host, Scheme: scheme, Pattern: pat, Responses: map[int]*Body{}}
	segs := strings.Split(pat, "/")
	used := map[string]int{}
	var tmpl []string
	for i, s := range segs {
		if s != ":id" {
			tmpl = append(tmpl, s)
			continue
		}
		name := paramName(segs, i)
		used[name]++
		if used[name] > 1 {
			name += strconv.Itoa(used[name])
		}
		op.PathParams = append(op.PathParams, &Param{Name: name, Schema: &schema.Schema{}, Required: true})
		tmpl = append(tmpl, "{"+name+"}")
	}
	op.Path = strings.Join(tmpl, "/")
	if op.Path == "" {
		op.Path = "/"
	}
	op.OperationID = operationID(op.Method, segs, op.PathParams)
	return op
}

// paramName names an ID segment after the collection before it:
// /users/:id -> userId, /orgs/:id/teams/:id -> orgId, teamId.
func paramName(segs []string, i int) string {
	if i > 0 {
		prev := segs[i-1]
		if prev != "" && prev != ":id" && !strings.ContainsAny(prev, ".") {
			return lowerFirst(camel(singular(prev))) + "Id"
		}
	}
	return "id"
}

func singular(s string) string {
	switch {
	case strings.HasSuffix(s, "ies") && len(s) > 4:
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "sses"), strings.HasSuffix(s, "xes"), strings.HasSuffix(s, "ches"), strings.HasSuffix(s, "shes"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "ss"), strings.HasSuffix(s, "us"):
		return s
	case strings.HasSuffix(s, "s") && len(s) > 3:
		return s[:len(s)-1]
	}
	return s
}

// operationID: getUsers, getUserById, patchProfile, postOrgTeams.
func operationID(method string, segs []string, params []*Param) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(method))
	pi := 0
	for i, s := range segs {
		switch {
		case s == "":
			continue
		case s == ":id":
			if pi < len(params) {
				b.WriteString("By" + camel(params[pi].Name))
				pi++
			}
		case i <= 2 && isNoise(s):
			continue
		default:
			b.WriteString(camel(s))
		}
	}
	id := b.String()
	if id == strings.ToLower(method) {
		id += "Root"
	}
	return id
}

// isNoise: leading path segments that don't describe the resource.
func isNoise(s string) bool {
	switch strings.ToLower(s) {
	case "api", "rest", "v1", "v2", "v3", "v4":
		return true
	}
	return false
}

// camel turns "user-profiles", "user_profiles", "userProfiles" into
// "UserProfiles".
func camel(s string) string {
	var b strings.Builder
	up := true
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			up = true
			continue
		}
		if up {
			b.WriteRune(unicode.ToUpper(r))
			up = false
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

func (op *Operation) add(r *model.Request) {
	op.Calls++
	op.RequestIDs = append(op.RequestIDs, r.ID)
	if len(op.RequestIDs) > 10 {
		op.RequestIDs = op.RequestIDs[1:]
	}
	if len(op.Examples) < 3 && !contains(op.Examples, r.Path) {
		op.Examples = append(op.Examples, r.Path)
	}
	// Path parameter samples.
	segs := strings.Split(r.Path, "/")
	pi := 0
	for i, s := range strings.Split(op.Pattern, "/") {
		if s == ":id" && pi < len(op.PathParams) && i < len(segs) {
			p := op.PathParams[pi]
			p.Schema.Add(scalarSample(segs[i]))
			if p.Example == "" {
				p.Example = segs[i]
			}
			pi++
		}
	}
	// Query parameters.
	for name, vals := range r.Query {
		p := findParam(op.Query, name)
		if p == nil {
			p = &Param{Name: name, Schema: &schema.Schema{}}
			op.Query = append(op.Query, p)
		}
		p.seen++
		if len(vals) > 1 {
			arr := make([]any, len(vals))
			for i, v := range vals {
				arr[i] = scalarSample(v)
			}
			p.Schema.Add(arr)
		} else if len(vals) == 1 {
			p.Schema.Add(scalarSample(vals[0]))
			if p.Example == "" && !strings.HasPrefix(vals[0], "‹redacted") {
				p.Example = vals[0]
			}
		}
	}
	// Auth.
	for k, v := range r.RequestHeaders {
		switch lk := strings.ToLower(k); {
		case lk == "authorization":
			scheme := "bearer"
			if strings.HasPrefix(strings.ToLower(v), "basic ") {
				scheme = "basic"
			}
			op.addAuth(scheme)
		case lk == "x-api-key" || lk == "api-key" || lk == "x-auth-token":
			op.addAuth("apikey:" + k)
		}
	}
	// Bodies.
	if r.Method != "GET" && r.Method != "HEAD" {
		ct := Header(r.RequestHeaders, "Content-Type")
		if b := bodyFrom(r.RequestBody, ct); b != nil {
			op.Request = mergeBody(op.Request, b)
		}
	}
	ct := Header(r.ResponseHeaders, "Content-Type")
	if ct == "" {
		ct = r.MIMEType
	}
	if r.Status == 204 || r.Status == 304 || r.ResponseBody.State == model.BodyEmpty {
		if _, ok := op.Responses[r.Status]; !ok {
			op.Responses[r.Status] = nil
		}
		return
	}
	if b := bodyFrom(r.ResponseBody, ct); b != nil {
		op.Responses[r.Status] = mergeBody(op.Responses[r.Status], b)
	} else if _, ok := op.Responses[r.Status]; !ok {
		op.Responses[r.Status] = nil
	}
}

func (op *Operation) addAuth(a string) {
	if !contains(op.Auth, a) {
		op.Auth = append(op.Auth, a)
		sort.Strings(op.Auth)
	}
}

func (op *Operation) finish() {
	for _, p := range op.Query {
		p.Required = p.seen == op.Calls
	}
	sort.Slice(op.Query, func(i, j int) bool { return op.Query[i].Name < op.Query[j].Name })
}

// StatusCodes returns the response codes in ascending order.
func (op *Operation) StatusCodes() []int {
	codes := make([]int, 0, len(op.Responses))
	for c := range op.Responses {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	return codes
}

// Success returns the most common 2xx response body (or nil).
func (op *Operation) Success() (int, *Body) {
	best, code := (*Body)(nil), 0
	for _, c := range op.StatusCodes() {
		if c >= 200 && c < 300 {
			b := op.Responses[c]
			if code == 0 || (b != nil && (best == nil || b.Samples > best.Samples)) {
				best, code = b, c
			}
		}
	}
	return code, best
}

// Label is "PATCH /api/profile".
func (op *Operation) Label() string { return op.Method + " " + op.Path }

// Find returns the operation for a method and a concrete or template path.
// With several hosts it returns the most-called one; see FindAll and FindOn.
func (sp *Spec) Find(method, path string) *Operation {
	var best *Operation
	for _, op := range sp.FindAll(method, path) {
		if best == nil || op.Calls > best.Calls {
			best = op
		}
	}
	return best
}

// FindAll returns the operations (one per host) for a method and a concrete
// or template path.
func (sp *Spec) FindAll(method, path string) []*Operation {
	method = strings.ToUpper(strings.TrimSpace(method))
	pat := endpoints.Pattern(strings.SplitN(path, "?", 2)[0])
	var out []*Operation
	for _, op := range sp.Operations {
		if op.Method == method && (op.Path == path || op.Pattern == pat || op.Pattern == path) {
			out = append(out, op)
		}
	}
	return out
}

// FindOn is Find restricted to one host (a captured request's Host).
func (sp *Spec) FindOn(host, method, path string) *Operation {
	for _, op := range sp.FindAll(method, path) {
		if op.Host == host {
			return op
		}
	}
	return nil
}

// Hosts returns the distinct hosts, most-called first.
func (sp *Spec) Hosts() []string {
	calls := map[string]int{}
	for _, op := range sp.Operations {
		calls[op.Host] += op.Calls
	}
	hosts := make([]string, 0, len(calls))
	for h := range calls {
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool {
		if calls[hosts[i]] != calls[hosts[j]] {
			return calls[hosts[i]] > calls[hosts[j]]
		}
		return hosts[i] < hosts[j]
	})
	return hosts
}

// ---- bodies ----

// Header returns a header value, case-insensitively.
func Header(h model.Headers, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// MediaType returns "application/json" from "application/json; charset=utf-8".
func MediaType(ct string) string {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.ToLower(strings.TrimSpace(ct))
}

// IsJSONType reports JSON media types (application/json, *+json).
func IsJSONType(mt string) bool {
	return mt == "application/json" || strings.HasSuffix(mt, "+json") || mt == "text/json"
}

// BodyText returns a body's text if it was captured completely.
func BodyText(b model.Body) (string, bool) {
	if b.State != model.BodyCaptured || b.Truncated || b.Base64 {
		return "", false
	}
	return b.Text, true
}

func bodyFrom(mb model.Body, ct string) *Body {
	mt := MediaType(ct)
	text, ok := BodyText(mb)
	if !ok {
		if mb.State == model.BodyCaptured && mt != "" {
			return &Body{ContentType: mt, Opaque: true, Samples: 1}
		}
		return nil
	}
	switch {
	case mt == "application/x-www-form-urlencoded":
		vals, err := url.ParseQuery(text)
		if err != nil {
			return &Body{ContentType: mt, Opaque: true, Samples: 1}
		}
		obj := &schema.Object{Vals: map[string]any{}}
		for _, kv := range strings.Split(text, "&") {
			k, _, _ := strings.Cut(kv, "=")
			k, _ = url.QueryUnescape(k)
			if _, dup := obj.Vals[k]; !dup && k != "" {
				obj.Keys = append(obj.Keys, k)
				obj.Vals[k] = vals.Get(k)
			}
		}
		return &Body{ContentType: mt, Schema: schema.Infer(obj), Example: obj, Samples: 1}
	case IsJSONType(mt) || mt == "" || mt == "text/plain":
		// fetch() without a Content-Type sends JSON as text/plain.
		if v, ok := schema.ParseJSON(text); ok {
			if !IsJSONType(mt) {
				mt = "application/json"
			}
			return &Body{ContentType: mt, Schema: schema.Infer(v), Example: v, Samples: 1}
		}
		if mt == "" {
			return nil
		}
	}
	return &Body{ContentType: mt, Opaque: true, Samples: 1}
}

func mergeBody(a, b *Body) *Body {
	if a == nil {
		return b
	}
	if a.Opaque && !b.Opaque {
		return b // prefer a parsed body
	}
	if b.Opaque || a.ContentType != b.ContentType {
		a.Samples++
		return a
	}
	a.Schema = schema.Merge(a.Schema, b.Schema)
	a.Example = b.Example
	a.Samples += b.Samples
	return a
}

// scalarSample types a path or query value: "12" -> integer, "true" -> boolean.
func scalarSample(v string) any {
	if v == "" {
		return v
	}
	if _, err := strconv.ParseInt(v, 10, 64); err == nil && (v == "0" || v[0] != '0') {
		return float64(mustAtoi(v))
	}
	if v == "true" || v == "false" {
		return v == "true"
	}
	return v
}

func mustAtoi(v string) int64 {
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

func findParam(ps []*Param, name string) *Param {
	for _, p := range ps {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func methodRank(m string) int {
	switch m {
	case "GET":
		return 0
	case "POST":
		return 1
	case "PUT":
		return 2
	case "PATCH":
		return 3
	case "DELETE":
		return 4
	}
	return 5
}
