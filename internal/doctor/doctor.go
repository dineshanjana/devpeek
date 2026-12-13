// Package doctor analyses captured traffic for common problems:
// failing endpoints, duplicate and N+1 requests, slow endpoints and request
// waterfalls, large responses, and security issues such as tokens in URLs,
// risky CORS, insecure cookies, missing security headers and mixed content.
//
// It works on raw records (it needs real header values) but never puts
// secret values into findings: URLs go through Options.RedactURL.
package doctor

import (
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
)

// Severity of a finding.
type Severity string

const (
	SevError   Severity = "error"
	SevWarning Severity = "warning"
	SevInfo    Severity = "info"
)

func (s Severity) rank() int {
	switch s {
	case SevError:
		return 0
	case SevWarning:
		return 1
	}
	return 2
}

// Category groups findings.
const (
	CatReliability = "reliability"
	CatPerformance = "performance"
	CatSecurity    = "security"
	CatPrivacy     = "privacy"
)

// Finding is one problem.
type Finding struct {
	Rule     string   `json:"rule"`
	Category string   `json:"category"`
	Severity Severity `json:"severity"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail,omitempty"`
	Hint     string   `json:"hint,omitempty"`
	Endpoint string   `json:"endpoint,omitempty"` // "GET localhost:8080 /api/users/:id"
	Count    int      `json:"count,omitempty"`    // occurrences
	Requests []uint64 `json:"requests,omitempty"` // example request IDs (up to 5)
}

// Report is the result of a doctor run.
type Report struct {
	GeneratedAt  time.Time      `json:"generated_at"`
	WindowStart  time.Time      `json:"window_start,omitzero"`
	Requests     int            `json:"requests"`
	APIRequests  int            `json:"api_requests"`
	Pages        []string       `json:"pages"` // first-party origins
	Findings     []Finding      `json:"findings"`
	BySeverity   map[string]int `json:"by_severity"`
	Notes        []string       `json:"notes,omitempty"`
	RulesChecked []string       `json:"rules_checked"`
}

// Options tunes the checks.
type Options struct {
	Now            func() time.Time
	SlowMs         float64       // p95 at or above this is slow (default 1000)
	LargeBytes     int64         // responses at or above this are large (default 1 MB)
	BigArray       int           // JSON arrays with at least this many items (default 500)
	DupWindow      time.Duration // identical requests this close together are duplicates (default 2s)
	NPlusOneMin    int           // at least this many calls to one pattern... (default 5)
	NPlusOneWindow time.Duration // ...within this window is N+1 (default 3s)
	SensitiveQuery []string      // query parameter names that must not carry secrets
	RedactURL      func(string) string
	RedactText     func(string) string // applied to error messages taken from bodies and the console
	Console        []model.ConsoleEntry
	WindowStart    time.Time
	Custom         []CustomRule // user rules from config.yaml
}

func (o *Options) defaults() {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.SlowMs <= 0 {
		o.SlowMs = 1000
	}
	if o.LargeBytes <= 0 {
		o.LargeBytes = 1 << 20
	}
	if o.BigArray <= 0 {
		o.BigArray = 500
	}
	if o.DupWindow <= 0 {
		o.DupWindow = 2 * time.Second
	}
	if o.NPlusOneMin <= 0 {
		o.NPlusOneMin = 5
	}
	if o.NPlusOneWindow <= 0 {
		o.NPlusOneWindow = 3 * time.Second
	}
	if o.RedactURL == nil {
		o.RedactURL = func(s string) string { return s }
	}
	if o.RedactText == nil {
		o.RedactText = func(s string) string { return s }
	}
}

// Rules lists every check, in report order.
var Rules = []string{
	"unreachable-host", "cors-failure", "failing-endpoint", "console-exceptions",
	"duplicate-requests", "n-plus-one", "slow-endpoint", "waterfall", "large-response", "uncompressed-response",
	"token-in-url", "risky-cors", "insecure-cookie", "missing-security-headers", "mixed-content", "third-party-hosts",
}

type run struct {
	o       Options
	reqs    []model.Request
	api     []*model.Request
	pages   map[string]bool // first-party hosts (from documents)
	docURL  map[string]string
	out     []Finding
	isLocal map[string]bool
	notes   []string
}

// Run analyses reqs (chronological).
func Run(reqs []model.Request, o Options) Report {
	o.defaults()
	r := &run{o: o, reqs: reqs, pages: map[string]bool{}, docURL: map[string]string{}, isLocal: map[string]bool{}}
	for i := range reqs {
		q := &reqs[i]
		if q.ResourceType == "document" && q.Host != "" {
			r.pages[q.Host] = true
			r.docURL[navKey(q)] = q.URL
		}
		if isAPI(q) {
			r.api = append(r.api, q)
		}
	}
	r.unreachable()
	r.corsFailures()
	r.failingEndpoints()
	r.consoleExceptions()
	r.duplicates()
	r.nPlusOne()
	r.slowEndpoints()
	r.waterfalls()
	r.largeResponses()
	r.tokenInURL()
	r.riskyCORS()
	r.insecureCookies()
	r.securityHeaders()
	r.mixedContent()
	r.thirdParty()
	r.customRules()

	sort.SliceStable(r.out, func(i, j int) bool { return r.out[i].Severity.rank() < r.out[j].Severity.rank() })
	rep := Report{
		GeneratedAt: o.Now(), WindowStart: o.WindowStart, Requests: len(reqs), APIRequests: len(r.api),
		Findings: r.out, BySeverity: map[string]int{"error": 0, "warning": 0, "info": 0}, RulesChecked: Rules,
	}
	if rep.Findings == nil {
		rep.Findings = []Finding{}
	}
	for _, f := range r.out {
		rep.BySeverity[string(f.Severity)]++
	}
	for h := range r.pages {
		rep.Pages = append(rep.Pages, h)
	}
	sort.Strings(rep.Pages)
	if rep.Pages == nil {
		rep.Pages = []string{}
	}
	local := len(r.pages) > 0
	for h := range r.pages {
		local = local && r.local(h)
	}
	if local {
		rep.Notes = append(rep.Notes, "The app runs on a local dev server: checks that only matter in production (HTTPS, HSTS, Secure cookies, compression) are reported as info.")
	}
	rep.Notes = append(rep.Notes, r.notes...)
	if len(o.Custom) > 0 {
		rep.RulesChecked = append([]string{}, Rules...) // don't modify the package list
		for _, c := range o.Custom {
			rep.RulesChecked = append(rep.RulesChecked, "custom:"+c.Name)
		}
	}
	if len(reqs) == 0 {
		rep.Notes = append(rep.Notes, "No requests captured in this window. Use the app in the Devpeek browser window, then run doctor again.")
	}
	return rep
}

func navKey(q *model.Request) string { return fmt.Sprintf("%s#%d", q.TabID, q.NavigationID) }

func isAPI(q *model.Request) bool {
	if q.Kind() == model.KindRSC {
		return false
	}
	return endpoints.APITypes[q.ResourceType] && q.ResourceType != "websocket"
}

func (r *run) add(f Finding) {
	if len(f.Requests) > 5 {
		f.Requests = f.Requests[:5]
	}
	r.out = append(r.out, f)
}

// local reports whether host is a dev/loopback/private host.
func (r *run) local(hostport string) bool {
	if v, ok := r.isLocal[hostport]; ok {
		return v
	}
	h := hostport
	if hh, _, err := net.SplitHostPort(hostport); err == nil {
		h = hh
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	v := h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".test") || strings.HasSuffix(h, ".internal")
	if ip := net.ParseIP(h); ip != nil {
		v = ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	r.isLocal[hostport] = v
	return v
}

// devSev downgrades production-only findings on local hosts to info.
func (r *run) devSev(host string, prod Severity) Severity {
	if r.local(host) {
		return SevInfo
	}
	return prod
}

func endpointLabel(q *model.Request) string {
	if q.Kind() == model.KindServerAction && q.Framework != nil {
		return q.Method + " " + q.Host + " action " + endpoints.ActionLabel(q.Framework)
	}
	return q.Method + " " + q.Host + " " + endpoints.Pattern(q.Path)
}

func header(h model.Headers, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func hasHeader(h model.Headers, name string) bool {
	for k := range h {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func ms(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("%.1fs", v/1000)
	}
	return fmt.Sprintf("%.0fms", v)
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}
