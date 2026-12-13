// Package testgen writes runnable tests from captured requests: Playwright
// API tests, Go tests and .http files (VS Code REST Client / JetBrains).
//
// A request that failed when captured becomes a regression test that
// expects success, so it fails until the bug is fixed. Redacted secrets
// become environment variables.
package testgen

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/dineshanjana/devpeek/internal/apispec"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/replay"
	"github.com/dineshanjana/devpeek/internal/schema"
)

// Formats supported by Generate.
const (
	Playwright = "playwright"
	GoTest     = "go"
	HTTPFile   = "http"
	CurlScript = "curl"
)

// Case is one request to turn into a test.
type Case struct {
	Request model.Request
	// Name is used for the test name (e.g. the operation ID "patchProfile").
	Name string
	// Shape is the expected success response schema, from other captured
	// calls to the same endpoint (optional).
	Shape *schema.Schema
	// ExpectStatus overrides the expected status (0 = automatic).
	ExpectStatus int
}

// Options for Generate.
type Options struct {
	Package string // Go package (default "api_test")
	Tool    string // "devpeek 1.0.0"
}

// browserOnly are headers that make sense only inside the browser.
var browserOnly = map[string]bool{
	"user-agent": true, "origin": true, "referer": true, "accept-language": true,
	"sec-fetch-site": true, "sec-fetch-mode": true, "sec-fetch-dest": true, "sec-fetch-user": true,
	"cache-control": true, "pragma": true, "dnt": true, "upgrade-insecure-requests": true,
}

type prepared struct {
	c        Case
	name     string
	method   string
	url      string
	headers  [][3]string // name, literal value, env var (when redacted)
	body     string
	bodyKind string // "", "json", "form", "text"
	json     any
	expect   int  // exact status, or 0 for any 2xx
	failed   bool // the captured request failed
	notes    []string
	captured string // "500 Internal Server Error"
}

func prepare(c Case, used map[string]int) (*prepared, error) {
	r := c.Request
	spec, err := replay.FromRequest(r)
	if err != nil {
		return nil, fmt.Errorf("#%d: %w", r.ID, err)
	}
	p := &prepared{c: c, method: strings.ToUpper(spec.Method), url: spec.URL}
	name := c.Name
	if name == "" {
		name = strings.ToLower(p.method) + " " + r.Path
	}
	p.name = uniqueName(identName(name), used)
	for _, h := range spec.Headers {
		lk := strings.ToLower(h.Name)
		if browserOnly[lk] || strings.HasPrefix(lk, "sec-") {
			continue
		}
		env := ""
		if strings.Contains(h.Value, "‹redacted") {
			env = envName(h.Name)
		}
		p.headers = append(p.headers, [3]string{h.Name, h.Value, env})
	}
	if spec.Body != "" {
		p.body = spec.Body
		mt := apispec.MediaType(spec.Get("Content-Type"))
		switch {
		case mt == "application/x-www-form-urlencoded":
			p.bodyKind = "form"
		case strings.HasPrefix(mt, "multipart/"):
			return nil, fmt.Errorf("#%d: multipart bodies (file uploads) aren't supported", r.ID)
		default:
			if v, ok := schema.ParseJSON(spec.Body); ok {
				p.bodyKind, p.json = "json", v
			} else {
				p.bodyKind = "text"
			}
		}
		if strings.Contains(spec.Body, "‹redacted") {
			p.notes = append(p.notes, "The request body contains redacted values (‹redacted›); replace them with real test data.")
		}
	}
	p.captured = strconv.Itoa(r.Status)
	if r.StatusText != "" {
		p.captured += " " + r.StatusText
	}
	p.failed = r.Status >= 400 || r.Status == 0
	switch {
	case c.ExpectStatus > 0:
		p.expect = c.ExpectStatus
	case p.failed:
		p.expect = 0 // any 2xx
		p.notes = append(p.notes, fmt.Sprintf("Captured: %s. This test expects success, so it fails until that is fixed.", p.captured))
	default:
		p.expect = r.Status
	}
	return p, nil
}

// Generate renders tests for the cases in one file.
func Generate(format string, cases []Case, o Options) (string, error) {
	if len(cases) == 0 {
		return "", fmt.Errorf("no requests to generate tests from")
	}
	used := map[string]int{}
	var ps []*prepared
	for _, c := range cases {
		p, err := prepare(c, used)
		if err != nil {
			return "", err
		}
		ps = append(ps, p)
	}
	switch format {
	case Playwright:
		return playwright(ps, o), nil
	case GoTest:
		return goTest(ps, o), nil
	case HTTPFile:
		return httpFile(ps, o), nil
	case CurlScript:
		return curlScript(ps, o), nil
	}
	return "", fmt.Errorf("unknown test format %q (use playwright, go, http or curl)", format)
}

// envVars lists the environment variables the tests read.
func envVars(ps []*prepared) []string {
	set := map[string]bool{}
	for _, p := range ps {
		for _, h := range p.headers {
			if h[2] != "" {
				set[h[2]] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func header(ps []*prepared, o Options, comment string) string {
	var b strings.Builder
	ids := make([]string, len(ps))
	for i, p := range ps {
		ids[i] = "#" + strconv.FormatUint(p.c.Request.ID, 10)
	}
	fmt.Fprintf(&b, "%s Generated by %s from captured request %s.\n", comment, o.Tool, strings.Join(ids, ", "))
	if env := envVars(ps); len(env) > 0 {
		fmt.Fprintf(&b, "%s Secrets were redacted when captured: set %s before running.\n", comment, strings.Join(env, ", "))
	}
	return b.String()
}

// ---- Playwright ----

func playwright(ps []*prepared, o Options) string {
	var b strings.Builder
	b.WriteString(header(ps, o, "//"))
	b.WriteString("import { test, expect } from \"@playwright/test\";\n")
	for _, p := range ps {
		b.WriteString("\n")
		for _, n := range p.notes {
			b.WriteString("// " + n + "\n")
		}
		fmt.Fprintf(&b, "test(%s, async ({ request }) => {\n", jsString(testTitle(p)))
		method := strings.ToLower(p.method)
		call := "request." + method
		switch method {
		case "get", "post", "put", "patch", "delete", "head":
		default:
			call = "request.fetch"
		}
		fmt.Fprintf(&b, "  const res = await %s(%s, {\n", call, jsString(p.url))
		if call == "request.fetch" {
			fmt.Fprintf(&b, "    method: %s,\n", jsString(p.method))
		}
		var hs []string
		for _, h := range p.headers {
			if p.bodyKind == "form" && strings.EqualFold(h[0], "Content-Type") {
				continue // Playwright sets it for form:
			}
			v := jsString(h[1])
			if h[2] != "" {
				v = "process.env." + h[2] + " ?? \"\""
			}
			hs = append(hs, "      "+jsKey(h[0])+": "+v+",")
		}
		if len(hs) > 0 {
			b.WriteString("    headers: {\n" + strings.Join(hs, "\n") + "\n    },\n")
		}
		switch p.bodyKind {
		case "json":
			b.WriteString("    data: " + indentJSON(p.json, "    ") + ",\n")
		case "form":
			vals, _ := url.ParseQuery(p.body)
			var fs []string
			for _, k := range sortedKeys(vals) {
				fs = append(fs, "      "+jsKey(k)+": "+jsString(vals.Get(k))+",")
			}
			b.WriteString("    form: {\n" + strings.Join(fs, "\n") + "\n    },\n")
		case "text":
			b.WriteString("    data: " + jsString(p.body) + ",\n")
		}
		b.WriteString("  });\n")
		if p.expect == 0 {
			b.WriteString("  expect(res.ok(), `status ${res.status()}`).toBeTruthy();\n")
		} else {
			fmt.Fprintf(&b, "  expect(res.status()).toBe(%d);\n", p.expect)
		}
		if checks := shapeChecks(p); checks != nil {
			if checks.array {
				b.WriteString("  const body = await res.json();\n  expect(Array.isArray(body)).toBeTruthy();\n")
				if len(checks.fields) > 0 {
					b.WriteString("  if (body.length > 0) {\n    expect(body[0]).toEqual(expect.objectContaining({\n")
					for _, f := range checks.fields {
						b.WriteString("      " + jsKey(f[0]) + ": " + jsMatcher(f[1]) + ",\n")
					}
					b.WriteString("    }));\n  }\n")
				}
			} else {
				b.WriteString("  const body = await res.json();\n  expect(body).toEqual(expect.objectContaining({\n")
				for _, f := range checks.fields {
					b.WriteString("    " + jsKey(f[0]) + ": " + jsMatcher(f[1]) + ",\n")
				}
				b.WriteString("  }));\n")
			}
		}
		b.WriteString("});\n")
	}
	return b.String()
}

func testTitle(p *prepared) string {
	want := "responds 2xx"
	if p.expect != 0 {
		want = "responds " + strconv.Itoa(p.expect)
	}
	return p.method + " " + p.c.Request.Path + " " + want
}

func jsMatcher(kind string) string {
	switch kind {
	case "string":
		return "expect.any(String)"
	case "number":
		return "expect.any(Number)"
	case "boolean":
		return "expect.any(Boolean)"
	case "array":
		return "expect.any(Array)"
	}
	return "expect.any(Object)"
}

func jsKey(k string) string {
	for i, r := range k {
		if !(r == '_' || r == '$' || unicode.IsLetter(r) || (i > 0 && unicode.IsDigit(r))) {
			return jsString(k)
		}
	}
	if k == "" {
		return `""`
	}
	return k
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return strings.ReplaceAll(string(b), `<`, "<")
}

// ---- shape checks ----

type shape struct {
	array  bool
	fields [][2]string // name, kind (string, number, boolean, array, object)
}

// shapeChecks returns the required top-level fields of the expected
// success response, with a single type each. Nullable or mixed fields
// are skipped: the check must not fail on valid data.
func shapeChecks(p *prepared) *shape {
	s := p.c.Shape
	if s == nil && !p.failed {
		if text, ok := apispec.BodyText(p.c.Request.ResponseBody); ok {
			s, _, _ = schema.FromJSON(text)
		}
	}
	if s == nil {
		return nil
	}
	out := &shape{}
	obj := s
	if s.Is("array") {
		out.array = true
		obj = s.Items
	}
	if obj == nil || !obj.Is("object") || obj.Props == nil {
		if out.array {
			return out
		}
		return nil
	}
	for _, k := range obj.PropOrder {
		ps := obj.Props[k]
		if !obj.IsRequired(k) || ps.Nullable() || len(ps.Types) != 1 || ps.Types[0] == "null" {
			continue
		}
		kind := ps.Types[0]
		if kind == "integer" {
			kind = "number"
		}
		out.fields = append(out.fields, [2]string{k, kind})
		if len(out.fields) >= 12 {
			break
		}
	}
	return out
}

// ---- Go ----

func goTest(ps []*prepared, o Options) string {
	pkg := o.Package
	if pkg == "" {
		pkg = "api_test"
	}
	needJSON, needStrings := false, false
	for _, p := range ps {
		if shapeChecks(p) != nil {
			needJSON = true
		}
		if p.body != "" {
			needStrings = true
		}
	}
	base := baseURL(ps)
	var b strings.Builder
	b.WriteString(header(ps, o, "//"))
	b.WriteString("//\n// The tests call the server at baseURL (API_BASE_URL overrides it). To test a\n// handler without a running server, use httptest:\n//\n//\tsrv := httptest.NewServer(yourHandler)\n//\tdefer srv.Close()\n//\tbaseURL = srv.URL\n")
	b.WriteString("package " + pkg + "\n\nimport (\n")
	if needJSON {
		b.WriteString("\t\"encoding/json\"\n")
	}
	b.WriteString("\t\"net/http\"\n\t\"os\"\n")
	if needStrings {
		b.WriteString("\t\"strings\"\n")
	}
	b.WriteString("\t\"testing\"\n)\n\n")
	fmt.Fprintf(&b, "var baseURL = envOr(\"API_BASE_URL\", %s)\n", strconv.Quote(base))
	for _, p := range ps {
		b.WriteString("\n")
		for _, n := range p.notes {
			b.WriteString("// " + n + "\n")
		}
		fmt.Fprintf(&b, "func Test%s(t *testing.T) {\n", upperFirst(p.name))
		path := strings.TrimPrefix(p.url, base)
		bodyExpr := "nil"
		if p.body != "" {
			fmt.Fprintf(&b, "\tbody := %s\n", goString(p.body))
			bodyExpr = "strings.NewReader(body)"
		}
		fmt.Fprintf(&b, "\treq, err := http.NewRequest(%s, baseURL+%s, %s)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n", strconv.Quote(p.method), strconv.Quote(path), bodyExpr)
		for _, h := range p.headers {
			v := strconv.Quote(h[1])
			if h[2] != "" {
				v = "os.Getenv(" + strconv.Quote(h[2]) + ")"
			}
			fmt.Fprintf(&b, "\treq.Header.Set(%s, %s)\n", strconv.Quote(h[0]), v)
		}
		b.WriteString("\tres, err := http.DefaultClient.Do(req)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tdefer res.Body.Close()\n")
		if p.expect == 0 {
			b.WriteString("\tif res.StatusCode < 200 || res.StatusCode > 299 {\n\t\tt.Fatalf(\"status = %d, want 2xx\", res.StatusCode)\n\t}\n")
		} else {
			fmt.Fprintf(&b, "\tif res.StatusCode != %d {\n\t\tt.Fatalf(\"status = %%d, want %d\", res.StatusCode)\n\t}\n", p.expect, p.expect)
		}
		if checks := shapeChecks(p); checks != nil {
			if checks.array {
				b.WriteString("\tvar list []map[string]any\n\tif err := json.NewDecoder(res.Body).Decode(&list); err != nil {\n\t\tt.Fatalf(\"response is not a JSON array of objects: %v\", err)\n\t}\n\tif len(list) == 0 {\n\t\treturn\n\t}\n\tgot := list[0]\n")
			} else {
				b.WriteString("\tvar got map[string]any\n\tif err := json.NewDecoder(res.Body).Decode(&got); err != nil {\n\t\tt.Fatalf(\"response is not a JSON object: %v\", err)\n\t}\n")
			}
			if len(checks.fields) > 0 {
				b.WriteString("\tfor _, f := range [][2]string{\n")
				for _, f := range checks.fields {
					fmt.Fprintf(&b, "\t\t{%s, %s},\n", strconv.Quote(f[0]), strconv.Quote(f[1]))
				}
				b.WriteString("\t} {\n\t\tif !hasKind(got[f[0]], f[1]) {\n\t\t\tt.Errorf(\"response.%s: want %s, got %#v\", f[0], f[1], got[f[0]])\n\t\t}\n\t}\n")
			} else {
				b.WriteString("\t_ = got\n")
			}
		}
		b.WriteString("}\n")
	}
	b.WriteString("\nfunc envOr(key, def string) string {\n\tif v := os.Getenv(key); v != \"\" {\n\t\treturn v\n\t}\n\treturn def\n}\n")
	if needJSON {
		b.WriteString(`
func hasKind(v any, kind string) bool {
	switch kind {
	case "string":
		_, ok := v.(string)
		return ok
	case "number":
		_, ok := v.(float64)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	}
	return v != nil
}
`)
	}
	return b.String()
}

// baseURL is the scheme://host of the first request.
func baseURL(ps []*prepared) string {
	u, err := url.Parse(ps[0].url)
	if err != nil || u.Host == "" {
		return "http://localhost"
	}
	return u.Scheme + "://" + u.Host
}

func goString(s string) string {
	if !strings.Contains(s, "`") && !strings.ContainsAny(s, "\r") {
		return "`" + s + "`"
	}
	return strconv.Quote(s)
}

// ---- .http ----

func httpFile(ps []*prepared, o Options) string {
	var b strings.Builder
	b.WriteString(header(ps, o, "#"))
	b.WriteString("# Works with the VS Code REST Client and JetBrains HTTP Client.\n")
	for _, env := range envVars(ps) {
		fmt.Fprintf(&b, "@%s = {{$processEnv %s}}\n", env, env)
	}
	for _, p := range ps {
		b.WriteString("\n")
		fmt.Fprintf(&b, "### %s %s  (request #%d, captured %s)\n", p.method, p.c.Request.Path, p.c.Request.ID, p.captured)
		for _, n := range p.notes {
			b.WriteString("# " + n + "\n")
		}
		fmt.Fprintf(&b, "# @name %s\n", p.name)
		fmt.Fprintf(&b, "%s %s\n", p.method, p.url)
		for _, h := range p.headers {
			v := h[1]
			if h[2] != "" {
				v = "{{" + h[2] + "}}"
			}
			fmt.Fprintf(&b, "%s: %s\n", h[0], v)
		}
		switch p.bodyKind {
		case "json":
			b.WriteString("\n" + indentJSON(p.json, "") + "\n")
		case "form", "text":
			b.WriteString("\n" + p.body + "\n")
		}
	}
	return b.String()
}

// ---- curl (bash script) ----

// curlScript writes a bash script with one curl call per request. Each call
// checks the status code only and prints PASS or FAIL; the script exits 1
// when any check fails, so it can run in CI.
func curlScript(ps []*prepared, o Options) string {
	base := baseURL(ps)
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString(header(ps, o, "#"))
	b.WriteString("# Checks status codes only. Prints PASS or FAIL per request and exits 1 if any fail.\n")
	b.WriteString("# API_BASE_URL overrides the server address.\n")
	b.WriteString("set -u\n\n")
	fmt.Fprintf(&b, "BASE_URL=\"${API_BASE_URL:-%s}\"\n", base)
	for _, env := range envVars(ps) {
		fmt.Fprintf(&b, "%s=\"${%s:-}\"\n", env, env)
	}
	b.WriteString("failed=0\n\n")
	b.WriteString("check() { # name, wanted status (or 2xx), actual status\n")
	b.WriteString("  if [[ \"$3\" == \"$2\" || ( \"$2\" == 2xx && \"$3\" == 2?? ) ]]; then\n")
	b.WriteString("    echo \"PASS $1 ($3)\"\n")
	b.WriteString("  else\n")
	b.WriteString("    echo \"FAIL $1: status $3, want $2\"\n")
	b.WriteString("    failed=1\n")
	b.WriteString("  fi\n")
	b.WriteString("}\n")
	for _, p := range ps {
		b.WriteString("\n")
		fmt.Fprintf(&b, "# %s %s (request #%d, captured %s)\n", p.method, p.c.Request.Path, p.c.Request.ID, p.captured)
		for _, n := range p.notes {
			b.WriteString("# " + n + "\n")
		}
		target := quoteBash(p.url)
		if rest, ok := strings.CutPrefix(p.url, base); ok && (rest == "" || strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "?")) {
			target = `"$BASE_URL"`
			if rest != "" {
				target += quoteBash(rest)
			}
		}
		args := []string{"curl -sS -o /dev/null -w '%{http_code}'"}
		if p.method != "GET" || p.body != "" {
			args = append(args, "-X "+p.method)
		}
		args = append(args, target)
		for _, h := range p.headers {
			if h[2] != "" {
				args = append(args, fmt.Sprintf(`-H "%s: $%s"`, h[0], h[2]))
			} else {
				args = append(args, "-H "+quoteBash(h[0]+": "+h[1]))
			}
		}
		if p.body != "" {
			args = append(args, "--data-raw "+quoteBash(p.body))
		}
		b.WriteString("status=$(" + strings.Join(args, " \\\n  ") + ")\n")
		want := "2xx"
		if p.expect > 0 {
			want = strconv.Itoa(p.expect)
		}
		fmt.Fprintf(&b, "check %s %s \"$status\"\n", p.name, want)
	}
	b.WriteString("\nexit $failed\n")
	return b.String()
}

// quoteBash single-quotes v for bash; values with quotes or control
// characters use ANSI-C quoting so they survive exactly.
func quoteBash(v string) string {
	if !strings.ContainsAny(v, "'\r\n\t\\") {
		return "'" + v + "'"
	}
	var b strings.Builder
	b.WriteString("$'")
	for _, r := range v {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '\r':
			b.WriteString(`\r`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString("'")
	return b.String()
}

// ---- helpers ----

func indentJSON(v any, indent string) string {
	b, err := json.MarshalIndent(v, indent, "  ") // *schema.Object keeps key order
	if err != nil {
		return "null"
	}
	return string(b)
}

// envName: "Authorization" -> AUTHORIZATION, "X-Api-Key" -> X_API_KEY.
func envName(h string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(h) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}

// identName: "patchProfile" or "patch /api/profile" -> patchProfile.
func identName(s string) string {
	var b strings.Builder
	up := false
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			up = b.Len() > 0
			continue
		}
		if up {
			b.WriteRune(unicode.ToUpper(r))
			up = false
		} else {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if out == "" || !unicode.IsLetter([]rune(out)[0]) {
		out = "req" + out
	}
	return out
}

func uniqueName(n string, used map[string]int) string {
	used[n]++
	if c := used[n]; c > 1 {
		return n + strconv.Itoa(c)
	}
	return n
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func sortedKeys(v url.Values) []string {
	out := make([]string, 0, len(v))
	for k := range v {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
