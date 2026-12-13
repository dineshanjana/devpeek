// Package endpoints groups captured requests into API endpoint patterns
// such as "GET /api/users/:id". Grouping is deliberately conservative:
// only segments that clearly look like identifiers become ":id".
package endpoints

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dineshanjana/devpeek/internal/model"
)

var (
	intRe      = regexp.MustCompile(`^\d+$`)
	uuidRe     = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	ulidRe     = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	hexRe      = regexp.MustCompile(`(?i)^[0-9a-f]{16,}$`)
	objectIDRe = regexp.MustCompile(`(?i)^[0-9a-f]{24}$`)
	tokenRe    = regexp.MustCompile(`^[A-Za-z0-9_-]{24,}$`)
)

// IsIDSegment reports whether a path segment looks like an identifier.
func IsIDSegment(seg string) bool {
	switch {
	case seg == "":
		return false
	case intRe.MatchString(seg), uuidRe.MatchString(seg), ulidRe.MatchString(seg),
		objectIDRe.MatchString(seg), hexRe.MatchString(seg):
		return true
	case tokenRe.MatchString(seg):
		// Long random-looking tokens: require a mix of letters and digits so
		// that long readable slugs ("getting-started-with-devpeek") stay.
		hasDigit := strings.ContainsAny(seg, "0123456789")
		hasLetter := strings.IndexFunc(seg, func(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }) >= 0
		return hasDigit && hasLetter && !strings.Contains(seg, "-")
	}
	return false
}

// Pattern converts a URL path into an endpoint pattern.
func Pattern(path string) string {
	if path == "" {
		return "/"
	}
	segs := strings.Split(path, "/")
	for i, s := range segs {
		if IsIDSegment(s) {
			segs[i] = ":id"
		}
	}
	return strings.Join(segs, "/")
}

// Endpoint is an aggregated API endpoint.
type Endpoint struct {
	Method      string      `json:"method"`
	Host        string      `json:"host"`
	Pattern     string      `json:"pattern"`
	Calls       int         `json:"calls"`
	Errors      int         `json:"errors"`
	AvgMs       float64     `json:"avg_ms"`
	P95Ms       float64     `json:"p95_ms"`
	LastStatus  int         `json:"last_status"`
	LastID      uint64      `json:"last_request_id"`
	Statuses    map[int]int `json:"statuses"`
	QueryParams []string    `json:"query_params,omitempty"`
	Examples    []string    `json:"examples"`

	// Kind is "action" for a Next.js server action. Server actions all POST
	// to the page URL, so they are grouped by action ID instead of path and
	// Examples lists the pages they were called from.
	Kind     string `json:"kind,omitempty"`
	ActionID string `json:"action_id,omitempty"`
	Action   string `json:"action,omitempty"` // function name, when known
	Source   string `json:"source,omitempty"` // "file:line" of the action, when known
}

// APITypes are the resource types treated as API calls by default.
var APITypes = map[string]bool{"fetch": true, "xhr": true, "eventsource": true, "websocket": true}

// Group aggregates requests (chronological order expected). If allTypes is
// false only fetch/XHR-style requests are considered, and React Server
// Components fetches (Next.js router traffic, not API calls) are skipped.
func Group(reqs []model.Request, allTypes bool) []Endpoint {
	type acc struct {
		ep     *Endpoint
		durs   []float64
		params map[string]bool
		ex     map[string]bool
	}
	groups := map[string]*acc{}
	var order []string
	for i := range reqs {
		r := &reqs[i]
		kind := r.Kind()
		if !allTypes && (!APITypes[r.ResourceType] || kind == model.KindRSC) {
			continue
		}
		if r.State == model.StatePending || r.IsCanceled() {
			continue
		}
		pat := Pattern(r.Path)
		k := r.Method + " " + r.Host + " " + pat
		var fw *model.Framework
		if kind == model.KindServerAction {
			fw = r.Framework
			pat = "action " + ActionLabel(fw)
			k = r.Method + " " + r.Host + " action " + fw.ActionID
		}
		a, ok := groups[k]
		if !ok {
			a = &acc{ep: &Endpoint{Method: r.Method, Host: r.Host, Pattern: pat, Statuses: map[int]int{}},
				params: map[string]bool{}, ex: map[string]bool{}}
			if fw != nil {
				a.ep.Kind, a.ep.ActionID = fw.Kind, fw.ActionID
			}
			groups[k] = a
			order = append(order, k)
		}
		if fw != nil && fw.Action != nil && a.ep.Action == "" {
			a.ep.Action = fw.Action.Name
			a.ep.Pattern = "action " + ActionLabel(fw)
			if fw.Action.Line > 0 {
				a.ep.Source = fw.Action.File + ":" + itoa(fw.Action.Line)
			} else {
				a.ep.Source = fw.Action.File
			}
		}
		e := a.ep
		e.Calls++
		if r.IsError() {
			e.Errors++
		}
		e.Statuses[r.Status]++
		e.LastStatus = r.Status
		e.LastID = r.ID
		if r.DurationMs > 0 {
			a.durs = append(a.durs, r.DurationMs)
		}
		for p := range r.Query {
			a.params[p] = true
		}
		ex := r.Path
		if len(a.ex) < 3 && !a.ex[ex] {
			a.ex[ex] = true
			e.Examples = append(e.Examples, ex)
		}
	}
	out := make([]Endpoint, 0, len(order))
	for _, k := range order {
		a := groups[k]
		e := a.ep
		if n := len(a.durs); n > 0 {
			sum := 0.0
			for _, d := range a.durs {
				sum += d
			}
			e.AvgMs = round1(sum / float64(n))
			sorted := append([]float64(nil), a.durs...)
			sort.Float64s(sorted)
			idx := int(float64(n)*0.95+0.5) - 1
			if idx < 0 {
				idx = 0
			}
			if idx >= n {
				idx = n - 1
			}
			e.P95Ms = round1(sorted[idx])
		}
		for p := range a.params {
			e.QueryParams = append(e.QueryParams, p)
		}
		sort.Strings(e.QueryParams)
		out = append(out, *e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		if out[i].Pattern != out[j].Pattern {
			return out[i].Pattern < out[j].Pattern
		}
		return methodRank(out[i].Method) < methodRank(out[j].Method)
	})
	return out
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

// ActionLabel names a server action: its function name when known,
// otherwise the start of its ID.
func ActionLabel(fw *model.Framework) string {
	if fw == nil {
		return ""
	}
	if fw.Action != nil && fw.Action.Name != "" {
		return fw.Action.Name
	}
	id := fw.ActionID
	if len(id) > 12 {
		id = id[:12] + "…"
	}
	return id
}

func itoa(n int) string { return strconv.Itoa(n) }

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }
