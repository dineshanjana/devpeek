// Package snapdiff compares two sets of captured traffic ("before" and
// "after" a code change) endpoint by endpoint.
package snapdiff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/textdiff"
)

// Change kinds, in report order.
const (
	Regressed     = "regressed"      // worked before, fails now
	Fixed         = "fixed"          // failed before, works now
	StillFailing  = "still_failing"  // failed in both
	New           = "new"            // only called after
	Gone          = "gone"           // only called before
	Slower        = "slower"         // notably slower
	Faster        = "faster"         // notably faster
	ShapeChanged  = "shape_changed"  // response JSON fields changed
	StatusChanged = "status_changed" // different (successful) status codes
)

var kindOrder = map[string]int{Regressed: 0, StillFailing: 1, Fixed: 2, New: 3, Gone: 4, StatusChanged: 5, ShapeChanged: 6, Slower: 7, Faster: 8}

// Side summarises one endpoint on one side of the diff.
type Side struct {
	Calls    int         `json:"calls"`
	Errors   int         `json:"errors"`
	Statuses map[int]int `json:"statuses"`
	AvgMs    float64     `json:"avg_ms"`
	LastID   uint64      `json:"last_request_id"`
	LastErr  string      `json:"last_error,omitempty"`
}

// Change is one endpoint's difference.
type Change struct {
	Kind         string   `json:"kind"`
	Endpoint     string   `json:"endpoint"`
	Before       *Side    `json:"before,omitempty"`
	After        *Side    `json:"after,omitempty"`
	Summary      string   `json:"summary"`
	FieldsAdded  []string `json:"fields_added,omitempty"`   // response JSON paths
	FieldsGone   []string `json:"fields_removed,omitempty"` // response JSON paths
	TypesChanged []string `json:"types_changed,omitempty"`  // "path: string → number"
	RequestDiff  string   `json:"request_body_diff,omitempty"`
	ResponseDiff string   `json:"response_body_diff,omitempty"`
}

// Result is a full diff.
type Result struct {
	Before        string         `json:"before"`
	After         string         `json:"after"`
	BeforeCount   int            `json:"before_requests"`
	AfterCount    int            `json:"after_requests"`
	Changes       []Change       `json:"changes"`
	Counts        map[string]int `json:"counts"`
	Unchanged     int            `json:"unchanged_endpoints"`
	ConsoleBefore int            `json:"console_errors_before"`
	ConsoleAfter  int            `json:"console_errors_after"`
	Verdict       string         `json:"verdict"`
}

type group struct {
	ep   string
	reqs []*model.Request
}

func key(r *model.Request) string {
	if r.Kind() == model.KindServerAction && r.Framework != nil {
		return r.Method + " " + r.Host + " action " + endpoints.ActionLabel(r.Framework)
	}
	return r.Method + " " + r.Host + " " + endpoints.Pattern(r.Path)
}

func relevant(r *model.Request) bool {
	if r.State == model.StatePending || r.IsCanceled() || r.Kind() == model.KindRSC {
		return false
	}
	return endpoints.APITypes[r.ResourceType] || r.ResourceType == "document"
}

func groupBy(reqs []model.Request) (map[string]*group, []string) {
	m := map[string]*group{}
	var order []string
	for i := range reqs {
		r := &reqs[i]
		if !relevant(r) {
			continue
		}
		k := key(r)
		g := m[k]
		if g == nil {
			g = &group{ep: k}
			m[k] = g
			order = append(order, k)
		}
		g.reqs = append(g.reqs, r)
	}
	return m, order
}

func side(g *group) *Side {
	s := &Side{Statuses: map[int]int{}}
	var total float64
	for _, r := range g.reqs {
		s.Calls++
		s.Statuses[r.Status]++
		total += r.DurationMs
		if r.IsError() {
			s.Errors++
			s.LastErr = errText(r)
		}
		s.LastID = r.ID
	}
	s.AvgMs = float64(int64(total/float64(s.Calls)*10+0.5)) / 10
	return s
}

func errText(r *model.Request) string {
	if r.Failure != nil {
		if r.Failure.CORSError != "" {
			return "CORS " + r.Failure.CORSError
		}
		return r.Failure.ErrorText
	}
	if r.Status >= 400 {
		return fmt.Sprintf("HTTP %d", r.Status)
	}
	return ""
}

// Compare diffs before and after (each chronological). consoleBefore and
// consoleAfter are console error counts for each side.
func Compare(beforeName, afterName string, before, after []model.Request, consoleBefore, consoleAfter int) Result {
	res := Result{Before: beforeName, After: afterName, Counts: map[string]int{},
		ConsoleBefore: consoleBefore, ConsoleAfter: consoleAfter}
	bm, border := groupBy(before)
	am, aorder := groupBy(after)
	for _, g := range bm {
		res.BeforeCount += len(g.reqs)
	}
	for _, g := range am {
		res.AfterCount += len(g.reqs)
	}
	seen := map[string]bool{}
	var all []string
	for _, k := range append(border, aorder...) {
		if !seen[k] {
			seen[k] = true
			all = append(all, k)
		}
	}
	for _, k := range all {
		bg, ag := bm[k], am[k]
		switch {
		case bg == nil:
			s := side(ag)
			c := Change{Kind: New, Endpoint: k, After: s, Summary: fmt.Sprintf("new: called %s", times(s.Calls))}
			if s.Errors > 0 {
				c.Summary += fmt.Sprintf(", %d failed (%s)", s.Errors, s.LastErr)
			}
			res.add(c)
			continue
		case ag == nil:
			s := side(bg)
			res.add(Change{Kind: Gone, Endpoint: k, Before: s, Summary: fmt.Sprintf("not called after (was called %s)", times(s.Calls))})
			continue
		}
		b, a := side(bg), side(ag)
		lastB, lastA := bg.reqs[len(bg.reqs)-1], ag.reqs[len(ag.reqs)-1]
		changed := false
		base := Change{Endpoint: k, Before: b, After: a}
		// Compare the last call on each side: that is what the user just did.
		lastBFail, lastAFail := lastB.IsError(), lastA.IsError()
		switch {
		case lastBFail && !lastAFail:
			c := base
			c.Kind, c.Summary = Fixed, fmt.Sprintf("fixed: %s → %s", statusText(lastB), statusText(lastA))
			bodies(&c, lastB, lastA)
			res.add(c)
			changed = true
		case !lastBFail && lastAFail:
			c := base
			c.Kind, c.Summary = Regressed, fmt.Sprintf("regressed: %s → %s", statusText(lastB), statusText(lastA))
			bodies(&c, lastB, lastA)
			res.add(c)
			changed = true
		case lastBFail && lastAFail:
			c := base
			c.Kind, c.Summary = StillFailing, fmt.Sprintf("still failing: %s → %s", statusText(lastB), statusText(lastA))
			bodies(&c, lastB, lastA)
			res.add(c)
			changed = true
		case lastB.Status != lastA.Status:
			c := base
			c.Kind, c.Summary = StatusChanged, fmt.Sprintf("status %s → %s", statusText(lastB), statusText(lastA))
			res.add(c)
			changed = true
		}
		if !lastBFail && !lastAFail {
			added, gone, types := shapeDiff(lastB.ResponseBody, lastA.ResponseBody)
			if len(added)+len(gone)+len(types) > 0 {
				c := base
				c.Kind = ShapeChanged
				c.FieldsAdded, c.FieldsGone, c.TypesChanged = added, gone, types
				var parts []string
				if len(added) > 0 {
					parts = append(parts, fmt.Sprintf("%d fields added", len(added)))
				}
				if len(gone) > 0 {
					parts = append(parts, fmt.Sprintf("%d fields removed", len(gone)))
				}
				if len(types) > 0 {
					parts = append(parts, fmt.Sprintf("%d type changes", len(types)))
				}
				c.Summary = "response shape changed: " + strings.Join(parts, ", ")
				res.add(c)
				changed = true
			}
		}
		if b.AvgMs > 0 && a.AvgMs > 0 {
			diff := a.AvgMs - b.AvgMs
			ratio := a.AvgMs / b.AvgMs
			switch {
			case diff >= 50 && ratio >= 1.3:
				c := base
				c.Kind, c.Summary = Slower, fmt.Sprintf("slower: average %s → %s", ms(b.AvgMs), ms(a.AvgMs))
				res.add(c)
				changed = true
			case -diff >= 50 && ratio <= 0.77:
				c := base
				c.Kind, c.Summary = Faster, fmt.Sprintf("faster: average %s → %s", ms(b.AvgMs), ms(a.AvgMs))
				res.add(c)
				changed = true
			}
		}
		if !changed {
			res.Unchanged++
		}
	}
	sort.SliceStable(res.Changes, func(i, j int) bool { return kindOrder[res.Changes[i].Kind] < kindOrder[res.Changes[j].Kind] })
	if res.Changes == nil {
		res.Changes = []Change{}
	}
	res.Verdict = verdict(res)
	return res
}

func (r *Result) add(c Change) {
	r.Changes = append(r.Changes, c)
	r.Counts[c.Kind]++
}

func verdict(r Result) string {
	if r.AfterCount == 0 {
		return "Nothing was captured after the snapshot yet: repeat the flow in the browser, then diff again."
	}
	var parts []string
	for _, k := range []string{Fixed, Regressed, StillFailing, New, Gone} {
		if n := r.Counts[k]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, strings.ReplaceAll(k, "_", " ")))
		}
	}
	if r.ConsoleBefore != r.ConsoleAfter {
		parts = append(parts, fmt.Sprintf("console errors %d → %d", r.ConsoleBefore, r.ConsoleAfter))
	}
	if len(parts) == 0 {
		return "No failures changed."
	}
	return strings.Join(parts, ", ") + "."
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

func statusText(r *model.Request) string {
	if r.State == model.StateFailed {
		if e := errText(r); e != "" {
			return e
		}
		return "failed"
	}
	return fmt.Sprint(r.Status)
}

func ms(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("%.1fs", v/1000)
	}
	return fmt.Sprintf("%.0fms", v)
}

// bodies attaches short request/response body diffs.
func bodies(c *Change, b, a *model.Request) {
	if d := bodyDiff(b.RequestBody, a.RequestBody); d != "" {
		c.RequestDiff = d
	}
	if d := bodyDiff(b.ResponseBody, a.ResponseBody); d != "" {
		c.ResponseDiff = d
	}
}

func bodyDiff(b, a model.Body) string {
	if b.State != model.BodyCaptured || a.State != model.BodyCaptured || b.Base64 || a.Base64 {
		return ""
	}
	return textdiff.Unified(pretty(b.Text), pretty(a.Text), 1, 24)
}

func pretty(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		var buf bytes.Buffer
		if json.Indent(&buf, []byte(t), "", "  ") == nil {
			return buf.String()
		}
	}
	return s
}

// shapeDiff compares the JSON structure (paths and types) of two bodies.
func shapeDiff(b, a model.Body) (added, gone, types []string) {
	sb, okB := shape(b)
	sa, okA := shape(a)
	if !okB || !okA {
		return nil, nil, nil
	}
	for p, t := range sa {
		bt, ok := sb[p]
		switch {
		case !ok:
			added = append(added, p)
		case bt != t && bt != "null" && t != "null":
			types = append(types, fmt.Sprintf("%s: %s → %s", p, bt, t))
		}
	}
	for p := range sb {
		if _, ok := sa[p]; !ok {
			gone = append(gone, p)
		}
	}
	sort.Strings(added)
	sort.Strings(gone)
	sort.Strings(types)
	// Report only the top of a new/removed subtree.
	return topLevel(added), topLevel(gone), types
}

func topLevel(paths []string) []string {
	var out []string
	for _, p := range paths {
		covered := false
		for _, q := range out {
			if strings.HasPrefix(p, q+".") || strings.HasPrefix(p, q+"[]") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, p)
		}
	}
	return out
}

func shape(b model.Body) (map[string]string, bool) {
	if b.State != model.BodyCaptured || b.Base64 || b.Truncated {
		return nil, false
	}
	t := strings.TrimSpace(b.Text)
	if !strings.HasPrefix(t, "{") && !strings.HasPrefix(t, "[") {
		return nil, false
	}
	var v any
	if json.Unmarshal([]byte(t), &v) != nil {
		return nil, false
	}
	out := map[string]string{}
	walk("$", v, out, 0)
	return out, true
}

func walk(path string, v any, out map[string]string, depth int) {
	if depth > 8 || len(out) > 2000 {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		out[path] = "object"
		for k, c := range x {
			walk(path+"."+k, c, out, depth+1)
		}
	case []any:
		out[path] = "array"
		// Merge the shape of the first few items.
		for i, c := range x {
			if i >= 3 {
				break
			}
			walk(path+"[]", c, out, depth+1)
		}
	case string:
		out[path] = "string"
	case float64:
		out[path] = "number"
	case bool:
		out[path] = "boolean"
	case nil:
		out[path] = "null"
	}
}
