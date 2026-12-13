// Package contract compares captured traffic with what the code expects:
// request bodies against the Go structs handlers decode them into, and
// requests and responses against an OpenAPI document.
package contract

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dineshanjana/devpeek/internal/apispec"
	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/schema"
)

// Severities.
const (
	SevError   = "error"   // the request fails or data is lost
	SevWarning = "warning" // likely a bug
	SevInfo    = "info"
)

// Finding codes.
const (
	CodeUnknownField    = "unknown_field"
	CodeTypeMismatch    = "type_mismatch"
	CodeFormat          = "format_mismatch"
	CodeEnum            = "enum_mismatch"
	CodeMissingRequired = "missing_required"
	CodeNotSent         = "never_sent"
	CodeNull            = "null_value"
	CodeCaseOnly        = "case_only_match"
	CodeUndocumented    = "undocumented_endpoint"
	CodeUndocStatus     = "undocumented_status"
)

// Finding is one mismatch between traffic and code or spec.
type Finding struct {
	Severity   string   `json:"severity"`
	Code       string   `json:"code"`
	Endpoint   string   `json:"endpoint"`  // "PATCH /api/profile"
	Direction  string   `json:"direction"` // request or response
	Status     int      `json:"status,omitempty"`
	Field      string   `json:"field,omitempty"` // "address.city", "items[].qty"
	Message    string   `json:"message"`
	Expected   string   `json:"expected,omitempty"`
	Got        string   `json:"got,omitempty"`
	Suggestion string   `json:"suggestion,omitempty"`
	Location   string   `json:"location,omitempty"` // Go file:line or spec pointer
	RequestIDs []uint64 `json:"request_ids"`
	Count      int      `json:"count"`
}

// Checked describes one endpoint and what it was checked against.
type Checked struct {
	Endpoint string `json:"endpoint"`
	Requests int    `json:"requests"`
	Against  string `json:"against,omitempty"` // "Go struct X (file:line)" / spec pointer
	Handler  string `json:"handler,omitempty"`
	Note     string `json:"note,omitempty"` // why it couldn't be checked
}

// Report is the result of a check.
type Report struct {
	Source   string    `json:"source"` // "go:./backend" or "openapi:api.yaml"
	Checked  []Checked `json:"checked"`
	Findings []Finding `json:"findings"`
	Notes    []string  `json:"notes,omitempty"`
}

// Counts returns the number of findings per severity.
func (r *Report) Counts() (errs, warns, infos int) {
	for _, f := range r.Findings {
		switch f.Severity {
		case SevError:
			errs++
		case SevWarning:
			warns++
		default:
			infos++
		}
	}
	return
}

// group is the captured requests of one endpoint.
type group struct {
	method, pattern, host string
	label                 string // "GET /api/users", or "GET localhost:4010/api/users" with several hosts
	key                   string // "GET /api/users" (the ServedBy key)
	reqs                  []*model.Request
}

func groupRequests(reqs []model.Request) []*group {
	by := map[string]*group{}
	var out []*group
	for i := range reqs {
		r := &reqs[i]
		if ok, _ := apispec.Usable(r); !ok {
			continue
		}
		pat := endpoints.Pattern(r.Path)
		k := r.Method + " " + r.Host + " " + pat
		g := by[k]
		if g == nil {
			g = &group{method: r.Method, pattern: pat, host: r.Host, key: r.Method + " " + pat}
			g.label = g.key
			by[k] = g
			out = append(out, g)
		}
		g.reqs = append(g.reqs, r)
	}
	hosts := map[string]bool{}
	for _, g := range out {
		hosts[g.host] = true
	}
	if len(hosts) > 1 {
		for _, g := range out {
			g.label = g.method + " " + g.host + g.pattern
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].label < out[j].label })
	return out
}

// collector merges identical findings across requests.
type collector struct {
	byKey map[string]*Finding
	order []string
}

func newCollector() *collector { return &collector{byKey: map[string]*Finding{}} }

func (c *collector) add(f Finding, id uint64) {
	k := strings.Join([]string{f.Endpoint, f.Direction, strconv.Itoa(f.Status), f.Field, f.Code, f.Severity}, "\x00")
	if ex := c.byKey[k]; ex != nil {
		ex.Count++
		if len(ex.RequestIDs) < 5 {
			ex.RequestIDs = append(ex.RequestIDs, id)
		}
		return
	}
	f.Count = 1
	f.RequestIDs = []uint64{id}
	c.byKey[k] = &f
	c.order = append(c.order, k)
}

func (c *collector) findings() []Finding {
	out := make([]Finding, 0, len(c.order))
	for _, k := range c.order {
		out = append(out, *c.byKey[k])
	}
	rank := map[string]int{SevError: 0, SevWarning: 1, SevInfo: 2}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Severity] != rank[out[j].Severity] {
			return rank[out[i].Severity] < rank[out[j].Severity]
		}
		return out[i].Endpoint < out[j].Endpoint
	})
	return out
}

// ---- Go ----

// GoOptions configure CheckGo.
type GoOptions struct {
	// ServedBy maps "METHOD /pattern" to a handler location reported by
	// the Devpeek middleware ("handlers/profile.go:87 (pkg.func)"). It is
	// preferred over route matching.
	ServedBy map[string]string
}

// CheckGo checks captured JSON request bodies against the Go structs that
// the matching handlers decode them into.
func CheckGo(idx *GoIndex, reqs []model.Request, o GoOptions) *Report {
	rep := &Report{Source: "go:" + idx.Root}
	c := newCollector()
	for _, g := range groupRequests(reqs) {
		var bodies []*model.Request
		for _, r := range g.reqs {
			if r.Method == "GET" || r.Method == "HEAD" || r.Method == "OPTIONS" {
				continue
			}
			if _, ok := jsonBody(r); ok {
				bodies = append(bodies, r)
			}
		}
		if len(bodies) == 0 {
			continue // nothing to check: no JSON request bodies
		}
		ck := Checked{Endpoint: g.label, Requests: len(bodies)}
		var h *handlerBody
		if loc := o.ServedBy[g.key]; loc != "" {
			if file, line, ok := parseLoc(loc); ok {
				h = idx.handlerAt(file, line)
			}
		}
		if h == nil {
			if rt := idx.MatchRoute(g.method, bodies[0].Path); rt != nil {
				h = idx.resolveHandler(rt.handler, rt.file, 0)
				if h == nil {
					ck.Note = fmt.Sprintf("route %s (%s:%d) found, but its handler couldn't be followed", rt.Label(), rt.file.rel, rt.Line)
				}
			} else {
				ck.Note = "no matching route registration found in the Go code"
			}
		}
		if h == nil {
			rep.Checked = append(rep.Checked, ck)
			continue
		}
		ck.Handler = h.name + " (" + h.loc + ")"
		bt := idx.findBodyTarget(h, 0)
		if bt == nil || bt.typ == nil {
			ck.Note = "the handler doesn't decode the body into a struct Devpeek can find"
			rep.Checked = append(rep.Checked, ck)
			continue
		}
		t := idx.goType(bt.typ, bt.file)
		t.Closed = bt.closed
		if t.Kind == "any" {
			ck.Note = "the body is decoded into " + exprString(bt.typ) + ", which accepts anything"
			rep.Checked = append(rep.Checked, ck)
			continue
		}
		ck.Against = fmt.Sprintf("Go %s %s (decoded at %s)", t.Kind, t.Name, bt.loc)
		if t.Loc != "" {
			ck.Against = fmt.Sprintf("Go %s (%s), decoded at %s", t.Name, t.Loc, bt.loc)
		}
		rep.Checked = append(rep.Checked, ck)
		sent := map[string]int{}
		for _, r := range bodies {
			v, _ := jsonBody(r)
			checkValue(c, v, t, "", base(g.label, "request", 0), r.ID)
			if o, ok := v.(*schema.Object); ok {
				for _, k := range o.Keys {
					if f, _ := t.Field(k); f != nil {
						sent[f.Name]++
					}
				}
			}
		}
		if t.Kind == "object" {
			for _, f := range t.Fields {
				if sent[f.Name] == 0 && !f.Required {
					fd := base(g.label, "request", 0)
					fd.Severity, fd.Code, fd.Field, fd.Location = SevInfo, CodeNotSent, f.Name, f.Loc
					fd.Message = fmt.Sprintf("The frontend never sent %q; Go leaves %s at its zero value.", f.Name, f.GoName)
					fd.Expected = f.Type.Describe()
					c.add(fd, bodies[len(bodies)-1].ID)
				}
			}
		}
	}
	rep.Findings = c.findings()
	if len(rep.Checked) == 0 {
		rep.Notes = append(rep.Notes, "No captured requests with JSON bodies (POST, PUT, PATCH, DELETE) to check. Use the app in the Devpeek browser first.")
	}
	return rep
}

var locRe = regexp.MustCompile(`^(.+\.go):(\d+)`)

func parseLoc(loc string) (string, int, bool) {
	m := locRe.FindStringSubmatch(strings.TrimSpace(loc))
	if m == nil {
		return "", 0, false
	}
	n, _ := strconv.Atoi(m[2])
	return m[1], n, true
}

// ---- OpenAPI ----

// CheckSpec checks captured requests and responses against an OpenAPI
// document.
func CheckSpec(s *Spec, reqs []model.Request) *Report {
	rep := &Report{Source: "openapi:" + s.Path}
	c := newCollector()
	for _, g := range groupRequests(reqs) {
		op := s.find(g.method, g.reqs[0].Path)
		if op == nil {
			f := base(g.label, "request", 0)
			f.Severity, f.Code = SevWarning, CodeUndocumented
			f.Message = "The frontend calls this endpoint, but the spec doesn't describe it."
			for _, r := range g.reqs {
				c.add(f, r.ID)
			}
			rep.Checked = append(rep.Checked, Checked{Endpoint: g.label, Requests: len(g.reqs), Note: "not in the spec"})
			continue
		}
		rep.Checked = append(rep.Checked, Checked{Endpoint: g.label, Requests: len(g.reqs), Against: s.Path + op.pointer})
		reqType, reqPtr := s.requestType(op)
		for _, r := range g.reqs {
			if reqType != nil {
				if v, ok := jsonBody(r); ok {
					checkValue(c, v, reqType, "", withLoc(base(g.label, "request", 0), reqPtr), r.ID)
				}
			}
			t, ptr, documented := s.responseType(op, r.Status)
			if !documented {
				f := base(g.label, "response", r.Status)
				f.Severity, f.Code, f.Location = SevWarning, CodeUndocStatus, s.Path+op.pointer+"/responses"
				f.Message = fmt.Sprintf("The API returned %d, which the spec doesn't list.", r.Status)
				c.add(f, r.ID)
				continue
			}
			if t == nil {
				continue
			}
			if text, ok := apispec.BodyText(r.ResponseBody); ok {
				if v, ok := schema.ParseJSON(text); ok {
					checkValue(c, v, t, "", withLoc(base(g.label, "response", r.Status), s.Path+ptr), r.ID)
				}
			}
		}
	}
	rep.Findings = c.findings()
	return rep
}

func base(endpoint, dir string, status int) Finding {
	return Finding{Endpoint: endpoint, Direction: dir, Status: status}
}

func withLoc(f Finding, loc string) Finding {
	f.Location = loc
	return f
}

// jsonBody parses a request's JSON body.
func jsonBody(r *model.Request) (any, bool) {
	text, ok := apispec.BodyText(r.RequestBody)
	if !ok {
		return nil, false
	}
	return schema.ParseJSON(text)
}

// ---- value checks ----

const maxArrayChecks = 50

func checkValue(c *collector, v any, t *Type, path string, f Finding, id uint64) {
	if t == nil || (t.Kind == "any" && len(t.Alts) == 0) {
		return
	}
	if len(t.Alts) > 0 {
		for _, a := range t.Alts {
			probe := newCollector()
			checkValue(probe, v, a, path, f, id)
			if !hasErrors(probe) {
				return
			}
		}
		emit(c, f, id, SevError, CodeTypeMismatch, path, "The value matches none of the allowed shapes.", t.Describe(), v, "")
		return
	}
	if v == nil {
		if t.Nullable || t.Go {
			if t.Go && !t.Nullable && path != "" && t.Kind != "array" && t.Kind != "map" {
				emit(c, f, id, SevInfo, CodeNull, path, "null is sent for a non-pointer Go field; Go keeps the zero value.", t.Describe(), v, "")
			}
			return
		}
		emit(c, f, id, SevError, CodeNull, path, "null is not allowed here.", t.Describe(), v, "")
		return
	}
	if t.StringEncoded {
		if _, ok := v.(string); !ok {
			emit(c, f, id, SevError, CodeTypeMismatch, path, "Go expects this value as a quoted string (json:\",string\").", t.Describe(), v, "")
		}
		return
	}
	switch t.Kind {
	case "string":
		s, ok := v.(string)
		if !ok {
			emit(c, f, id, SevError, CodeTypeMismatch, path, mismatchMsg(t, v), t.Describe(), v, "")
			return
		}
		if t.Format != "" && !schema.MatchesFormat(s, t.Format) {
			sev, msg := SevWarning, fmt.Sprintf("The value isn't a valid %s.", t.Format)
			if t.Go && t.Format == "date-time" {
				sev, msg = SevError, "Go's time.Time only accepts RFC 3339 timestamps (2006-01-02T15:04:05Z07:00); decoding fails."
			}
			emit(c, f, id, sev, CodeFormat, path, msg, t.Describe(), v, "")
		}
		if len(t.Enum) > 0 && !containsStr(t.Enum, s) {
			emit(c, f, id, SevError, CodeEnum, path, "The value isn't one of the allowed values.", "one of "+strings.Join(t.Enum, ", "), v, "")
		}
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			emit(c, f, id, SevError, CodeTypeMismatch, path, mismatchMsg(t, v), t.Describe(), v, "")
			return
		}
		if fl, err := n.Float64(); err != nil || fl != math.Trunc(fl) || strings.ContainsAny(string(n), ".eE") {
			emit(c, f, id, SevError, CodeTypeMismatch, path, "A fractional number is sent where an integer is expected.", t.Describe(), v, "")
		}
		checkEnum(c, f, id, t, path, v)
	case "number":
		if _, ok := v.(json.Number); !ok {
			emit(c, f, id, SevError, CodeTypeMismatch, path, mismatchMsg(t, v), t.Describe(), v, "")
		}
		checkEnum(c, f, id, t, path, v)
	case "boolean":
		if _, ok := v.(bool); !ok {
			emit(c, f, id, SevError, CodeTypeMismatch, path, mismatchMsg(t, v), t.Describe(), v, "")
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			emit(c, f, id, SevError, CodeTypeMismatch, path, mismatchMsg(t, v), t.Describe(), v, "")
			return
		}
		for i, e := range arr {
			if i >= maxArrayChecks {
				break
			}
			checkValue(c, e, t.Elem, path+"[]", f, id)
		}
	case "map":
		o, ok := v.(*schema.Object)
		if !ok {
			emit(c, f, id, SevError, CodeTypeMismatch, path, mismatchMsg(t, v), t.Describe(), v, "")
			return
		}
		for _, k := range o.Keys {
			checkValue(c, o.Vals[k], t.Elem, join(path, "*"), f, id)
		}
	case "object":
		o, ok := v.(*schema.Object)
		if !ok {
			emit(c, f, id, SevError, CodeTypeMismatch, path, mismatchMsg(t, v), t.Describe(), v, "")
			return
		}
		checkObject(c, o, t, path, f, id)
	}
}

func checkObject(c *collector, o *schema.Object, t *Type, path string, f Finding, id uint64) {
	present := map[string]bool{}
	for _, k := range o.Keys {
		fld, exact := t.Field(k)
		p := join(path, k)
		if fld == nil {
			sugg := suggest(k, t)
			uf := f
			if t.Go && t.Loc != "" {
				uf.Location = t.Loc
			}
			switch {
			case t.Closed:
				emit(c, uf, id, SevError, CodeUnknownField, p, "The field isn't allowed here; the request is rejected.", "", o.Vals[k], sugg)
			case t.Go:
				// A near-miss name means the value is lost: a real bug.
				sev := SevWarning
				msg := fmt.Sprintf("The frontend sends %q, but %s has no such field: Go silently ignores it.", k, nameOr(t, "the struct"))
				if sugg != "" {
					sev = SevError
					msg = fmt.Sprintf("The frontend sends %q, but Go expects %q: the value is silently dropped.", k, strings.SplitN(sugg, " ", 2)[0])
				}
				emit(c, uf, id, sev, CodeUnknownField, p, msg, "", o.Vals[k], sugg)
			default:
				emit(c, uf, id, SevInfo, CodeUnknownField, p, "The field isn't in the spec.", "", o.Vals[k], sugg)
			}
			continue
		}
		present[fld.Name] = true
		ff := f
		if fld.Loc != "" {
			ff.Location = fld.Loc
		}
		if !exact {
			emit(c, ff, id, SevInfo, CodeCaseOnly, p, fmt.Sprintf("%q only matches Go field %s (json %q) case-insensitively. Go accepts it; other clients and the spec may not.", k, fld.GoName, fld.Name), fld.Name, nil, fld.Name)
		}
		checkValue(c, o.Vals[k], fld.Type, p, ff, id)
	}
	for _, fld := range t.Fields {
		if fld.Required && !present[fld.Name] {
			ff := f
			if fld.Loc != "" {
				ff.Location = fld.Loc
			}
			msg := fmt.Sprintf("The required field %q is missing.", fld.Name)
			if t.Go {
				msg = fmt.Sprintf("The field %q is missing, but %s marks it required (binding/validate tag).", fld.Name, fld.GoName)
			}
			emit(c, ff, id, SevError, CodeMissingRequired, join(path, fld.Name), msg, fld.Type.Describe(), nil, "")
		}
	}
}

func checkEnum(c *collector, f Finding, id uint64, t *Type, path string, v any) {
	if len(t.Enum) > 0 && !containsStr(t.Enum, fmt.Sprint(v)) {
		emit(c, f, id, SevError, CodeEnum, path, "The value isn't one of the allowed values.", "one of "+strings.Join(t.Enum, ", "), v, "")
	}
}

func emit(c *collector, f Finding, id uint64, sev, code, path, msg, expected string, got any, suggestion string) {
	f.Severity, f.Code, f.Field, f.Message, f.Expected, f.Suggestion = sev, code, path, msg, expected, suggestion
	if got != nil || code == CodeNull {
		f.Got = showValue(got)
	}
	if f.Direction == "response" && sev == SevError {
		f.Message = strings.Replace(f.Message, "the request is rejected", "clients may reject it", 1)
	}
	c.add(f, id)
}

func hasErrors(c *collector) bool {
	for _, f := range c.byKey {
		if f.Severity == SevError {
			return true
		}
	}
	return false
}

func mismatchMsg(t *Type, v any) string {
	got := jsonKind(v)
	if t.Go {
		bare := strings.TrimPrefix(strings.TrimPrefix(got, "an "), "a ")
		if bare == "integer" {
			bare = "number"
		}
		return fmt.Sprintf("The frontend sends %s, but Go expects %s, so decoding fails (\"json: cannot unmarshal %s into Go value\").", got, t.Describe(), bare)
	}
	return fmt.Sprintf("Expected %s, got %s.", t.Describe(), got)
}

func jsonKind(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return "a number"
		}
		return "an integer"
	case []any:
		return "an array"
	case *schema.Object:
		return "an object"
	}
	return fmt.Sprintf("%T", v)
}

func showValue(v any) string {
	var s string
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		s = strconv.Quote(x)
	case *schema.Object:
		s = "{…}"
	case []any:
		s = fmt.Sprintf("[…%d items]", len(x))
	default:
		s = fmt.Sprint(x)
	}
	if len(s) > 80 {
		s = s[:77] + "…"
	}
	return s
}

// suggest finds a field whose name differs only in case or separators:
// displayName -> display_name.
func suggest(key string, t *Type) string {
	nk := normalize(key)
	for _, f := range t.Fields {
		if normalize(f.Name) == nk {
			if f.GoName != "" {
				return fmt.Sprintf("%s (Go field %s)", f.Name, f.GoName)
			}
			return f.Name
		}
	}
	return ""
}

func normalize(s string) string {
	s = strings.ToLower(s)
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(s)
}

func nameOr(t *Type, def string) string {
	if t.Name != "" && t.Name != "anonymous struct" {
		return t.Name
	}
	return def
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
