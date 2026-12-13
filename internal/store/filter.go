package store

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Filter selects requests. Empty fields match everything.
type Filter struct {
	Methods         []string  `json:"methods,omitempty"`
	Status          string    `json:"status,omitempty"` // 500, 5xx, 400-499, failed
	Host            string    `json:"host,omitempty"`   // substring, case-insensitive
	Type            string    `json:"type,omitempty"`   // fetch, xhr, document... or a framework kind: action, rsc
	Tab             string    `json:"tab,omitempty"`
	URL             string    `json:"url,omitempty"` // substring
	URLRegex        string    `json:"url_regex,omitempty"`
	Text            string    `json:"text,omitempty"` // URL or captured bodies
	Since           time.Time `json:"since,omitempty"`
	Until           time.Time `json:"until,omitempty"`
	OnlyErrors      bool      `json:"only_errors,omitempty"`
	IncludeCanceled bool      `json:"include_canceled,omitempty"`
	AfterID         uint64    `json:"after_id,omitempty"`
	Limit           int       `json:"limit,omitempty"`

	statusLo, statusHi int
	statusFailed       bool
	types              []string
	urlRe              *regexp.Regexp
}

// CompileURLRegex validates a URL regex filter.
func CompileURLRegex(expr string) (*regexp.Regexp, error) {
	if expr == "" {
		return nil, nil
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid URL regex %q: %v", expr, err)
	}
	return re, nil
}

// ParseStatus validates a status expression.
func ParseStatus(expr string) (lo, hi int, failed bool, err error) {
	e := strings.ToLower(strings.TrimSpace(expr))
	switch {
	case e == "":
		return 0, 0, false, nil
	case e == "failed" || e == "error" || e == "errors":
		return 0, 0, true, nil
	case len(e) == 3 && strings.HasSuffix(e, "xx") && e[0] >= '1' && e[0] <= '5':
		base := int(e[0]-'0') * 100
		return base, base + 99, false, nil
	case strings.Contains(e, "-"):
		parts := strings.SplitN(e, "-", 2)
		a, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		b, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || a > b {
			return 0, 0, false, fmt.Errorf("invalid status range %q", expr)
		}
		return a, b, false, nil
	default:
		n, err := strconv.Atoi(e)
		if err != nil {
			return 0, 0, false, fmt.Errorf("invalid status %q (use 404, 5xx, 400-499 or failed)", expr)
		}
		return n, n, false, nil
	}
}

// MatchOne reports whether a single record passes the filter.
func MatchOne(f Filter, r *model.Request) bool {
	f.Methods = append([]string(nil), f.Methods...)
	f.normalize()
	return f.Match(r)
}

func (f *Filter) normalize() {
	f.statusLo, f.statusHi, f.statusFailed, _ = ParseStatus(f.Status)
	for i, m := range f.Methods {
		f.Methods[i] = strings.ToUpper(strings.TrimSpace(m))
	}
	f.Host = strings.ToLower(f.Host)
	f.URL = strings.ToLower(f.URL)
	f.Text = strings.ToLower(f.Text)
	f.urlRe, _ = CompileURLRegex(f.URLRegex)
	f.types = nil
	for _, t := range strings.Split(strings.ToLower(f.Type), ",") {
		if t = strings.TrimSpace(t); t != "" {
			f.types = append(f.types, t)
		}
	}
}

// Match reports whether r passes the filter. normalize must have been called.
func (f *Filter) Match(r *model.Request) bool {
	if f.AfterID != 0 && r.ID <= f.AfterID {
		return false
	}
	if !f.Since.IsZero() && r.StartedAt.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && r.StartedAt.After(f.Until) {
		return false
	}
	if f.Tab != "" && r.TabID != f.Tab && !strings.HasPrefix(r.TabID, f.Tab) {
		return false
	}
	if len(f.Methods) > 0 {
		ok := false
		for _, m := range f.Methods {
			if m == r.Method {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if len(f.types) > 0 {
		ok := false
		kind := r.Kind()
		for _, t := range f.types {
			if t == r.ResourceType || (kind != "" && t == kind) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if f.OnlyErrors {
		if !r.IsError() || (r.IsCanceled() && !f.IncludeCanceled) {
			return false
		}
	}
	if f.statusFailed && r.State != model.StateFailed {
		return false
	}
	if f.statusHi > 0 && (r.Status < f.statusLo || r.Status > f.statusHi) {
		return false
	}
	if f.Host != "" && !strings.Contains(strings.ToLower(r.Host), f.Host) {
		return false
	}
	if f.URL != "" && !strings.Contains(strings.ToLower(r.URL), f.URL) {
		return false
	}
	if f.urlRe != nil && !f.urlRe.MatchString(r.URL) {
		return false
	}
	if f.Text != "" {
		if !strings.Contains(strings.ToLower(r.URL), f.Text) &&
			!containsFold(r.RequestBody, f.Text) && !containsFold(r.ResponseBody, f.Text) {
			return false
		}
	}
	return true
}

func containsFold(b model.Body, needle string) bool {
	if b.State != model.BodyCaptured || b.Base64 {
		return false
	}
	return strings.Contains(strings.ToLower(b.Text), needle)
}
