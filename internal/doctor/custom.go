package doctor

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
)

// CatCustom is the category of user-defined rules.
const CatCustom = "custom"

// CustomRule is a user-defined check from config.yaml (doctor.rules). A
// request matches when every condition that is set holds.
type CustomRule struct {
	Name          string
	Severity      string // error, warning (default), info
	Message       string
	Fix           string
	Method        string
	URL           string // substring, glob with *, or /regex/
	Status        string // 500, 5xx, 400-499, failed, error
	SlowerMs      int
	LargerKB      int
	MissingHeader string // response header that must be present
}

type compiledRule struct {
	CustomRule
	sev    Severity
	urlRe  *regexp.Regexp
	urlSub string
	lo, hi int
	failed bool
	isErr  bool
}

func (c CustomRule) compile() (*compiledRule, error) {
	r := &compiledRule{CustomRule: c}
	if strings.TrimSpace(c.Name) == "" {
		return nil, fmt.Errorf("a custom doctor rule needs a name")
	}
	switch strings.ToLower(c.Severity) {
	case "", "warning", "warn":
		r.sev = SevWarning
	case "error":
		r.sev = SevError
	case "info":
		r.sev = SevInfo
	default:
		return nil, fmt.Errorf("rule %q: severity must be error, warning or info", c.Name)
	}
	if c.Method == "" && c.URL == "" && c.Status == "" && c.SlowerMs <= 0 && c.LargerKB <= 0 && c.MissingHeader == "" {
		return nil, fmt.Errorf("rule %q has no conditions (method, url, status, slower_ms, larger_kb, missing_header)", c.Name)
	}
	u := strings.TrimSpace(c.URL)
	switch {
	case len(u) > 2 && strings.HasPrefix(u, "/") && strings.HasSuffix(u, "/"):
		re, err := regexp.Compile(u[1 : len(u)-1])
		if err != nil {
			return nil, fmt.Errorf("rule %q: url regex: %w", c.Name, err)
		}
		r.urlRe = re
	case strings.Contains(u, "*"):
		r.urlRe = regexp.MustCompile("(?i)^" + strings.ReplaceAll(regexp.QuoteMeta(u), `\*`, ".*") + "$")
	default:
		r.urlSub = strings.ToLower(u)
	}
	st := strings.ToLower(strings.TrimSpace(c.Status))
	switch {
	case st == "":
	case st == "failed":
		r.failed = true
	case st == "error" || st == "errors":
		r.isErr = true
	case len(st) == 3 && strings.HasSuffix(st, "xx") && st[0] >= '1' && st[0] <= '5':
		r.lo = int(st[0]-'0') * 100
		r.hi = r.lo + 99
	case strings.Contains(st, "-"):
		a, b, _ := strings.Cut(st, "-")
		lo, err1 := strconv.Atoi(strings.TrimSpace(a))
		hi, err2 := strconv.Atoi(strings.TrimSpace(b))
		if err1 != nil || err2 != nil || lo > hi {
			return nil, fmt.Errorf("rule %q: status %q (use 500, 5xx, 400-499, failed or error)", c.Name, c.Status)
		}
		r.lo, r.hi = lo, hi
	default:
		n, err := strconv.Atoi(st)
		if err != nil {
			return nil, fmt.Errorf("rule %q: status %q (use 500, 5xx, 400-499, failed or error)", c.Name, c.Status)
		}
		r.lo, r.hi = n, n
	}
	return r, nil
}

func (r *compiledRule) match(q *model.Request) bool {
	if q.IsCanceled() {
		return false
	}
	if r.Method != "" && !strings.EqualFold(r.Method, q.Method) {
		return false
	}
	if r.urlRe != nil && !r.urlRe.MatchString(q.URL) {
		return false
	}
	if r.urlSub != "" && !strings.Contains(strings.ToLower(q.URL), r.urlSub) {
		return false
	}
	switch {
	case r.failed && q.State != model.StateFailed:
		return false
	case r.isErr && !q.IsError():
		return false
	case r.lo > 0 && (q.Status < r.lo || q.Status > r.hi):
		return false
	}
	if r.SlowerMs > 0 && q.DurationMs <= float64(r.SlowerMs) {
		return false
	}
	if r.LargerKB > 0 && responseSize(q) <= int64(r.LargerKB)*1024 {
		return false
	}
	if r.MissingHeader != "" && (q.Status == 0 || hasHeader(q.ResponseHeaders, r.MissingHeader)) {
		return false
	}
	return true
}

func responseSize(q *model.Request) int64 {
	if q.ResponseBody.Size > 0 {
		return q.ResponseBody.Size
	}
	return int64(len(q.ResponseBody.Text))
}

// customRules runs the user's rules: one finding per rule that matched.
func (r *run) customRules() {
	for _, cr := range r.o.Custom {
		c, err := cr.compile()
		if err != nil {
			r.notes = append(r.notes, "Custom rule skipped: "+err.Error())
			continue
		}
		var ids []uint64
		patterns := map[string]bool{}
		count := 0
		for i := range r.reqs {
			q := &r.reqs[i]
			if !c.match(q) {
				continue
			}
			count++
			if len(ids) < 5 {
				ids = append(ids, q.ID)
			}
			patterns[q.Method+" "+q.Host+" "+endpoints.Pattern(q.Path)] = true
		}
		if count == 0 {
			continue
		}
		f := Finding{Rule: "custom:" + c.Name, Category: CatCustom, Severity: c.sev, Title: c.Name, Hint: c.Fix, Count: count, Requests: ids}
		f.Detail = "Matched " + plural(count, "request", "requests") + "."
		if c.Message != "" {
			f.Detail = c.Message + " " + f.Detail
		}
		if len(patterns) == 1 {
			for p := range patterns {
				f.Endpoint = p
			}
		}
		r.out = append(r.out, f)
	}
}
