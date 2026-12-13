// Package codegen writes TypeScript interfaces, Zod schemas and Go structs
// from schemas inferred from captured traffic.
package codegen

import (
	"fmt"
	"go/format"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/dineshanjana/devpeek/internal/apispec"
	"github.com/dineshanjana/devpeek/internal/schema"
)

// Languages supported by Generate.
const (
	TypeScript = "ts"
	Zod        = "zod"
	Go         = "go"
)

// Named is a top-level type to generate.
type Named struct {
	Name    string
	Schema  *schema.Schema
	Comment string // one line, e.g. "200 response of GET /api/users"
}

// Options for Generate.
type Options struct {
	Package string // Go package name (default "api")
	Header  string // comment at the top of the file
}

// ForOperation returns the request, success response and error types of
// one operation: PatchProfileRequest, PatchProfileResponse, PatchProfileError.
func ForOperation(op *apispec.Operation) []Named {
	base := pascal(op.OperationID)
	var out []Named
	if op.Request != nil && !op.Request.Opaque && op.Request.Schema != nil {
		out = append(out, Named{Name: base + "Request", Schema: op.Request.Schema,
			Comment: fmt.Sprintf("request body of %s (%s)", op.Label(), samples(op.Request.Samples))})
	}
	if code, b := op.Success(); b != nil && !b.Opaque && b.Schema != nil {
		out = append(out, Named{Name: base + "Response", Schema: b.Schema,
			Comment: fmt.Sprintf("%d response of %s (%s)", code, op.Label(), samples(b.Samples))})
	}
	var errSchema *schema.Schema
	var codes []string
	for _, c := range op.StatusCodes() {
		if b := op.Responses[c]; c >= 400 && b != nil && !b.Opaque && b.Schema != nil {
			errSchema = schema.Merge(errSchema, b.Schema)
			codes = append(codes, strconv.Itoa(c))
		}
	}
	if errSchema != nil {
		out = append(out, Named{Name: base + "Error", Schema: errSchema,
			Comment: fmt.Sprintf("error response (%s) of %s", strings.Join(codes, ", "), op.Label())})
	}
	return out
}

// decl is one generated type after nested objects are split out.
type decl struct {
	name    string
	s       *schema.Schema
	comment string
}

// collect walks schemas and names every nested object, children first.
type collector struct {
	decls []decl
	used  map[string]int
}

func (c *collector) unique(name string) string {
	c.used[name]++
	if n := c.used[name]; n > 1 {
		return name + strconv.Itoa(n)
	}
	return name
}

// objects maps a schema node to its generated type name.
type names map[*schema.Schema]string

func (c *collector) walk(n names, s *schema.Schema, name string, top bool, comment string) {
	if s == nil {
		return
	}
	// Children first so declarations come before use.
	if s.Props != nil {
		for _, k := range s.PropOrder {
			p := s.Props[k]
			c.child(n, p, name+pascal(k))
		}
	}
	if s.MapValues != nil {
		c.child(n, s.MapValues, name+"Value")
	}
	if s.Items != nil {
		c.child(n, s.Items, name+"Item")
	}
	if top || isObject(s) {
		n[s] = name
		c.decls = append(c.decls, decl{name: name, s: s, comment: comment})
	}
}

func (c *collector) child(n names, s *schema.Schema, name string) {
	switch {
	case isObject(s):
		c.walk(n, s, c.unique(name), false, "")
	case s.Items != nil:
		// Array of objects inside an object: name the item after the
		// property, singular ("tags" -> ...Tag).
		item := name
		if strings.HasSuffix(item, "Item") {
			item = strings.TrimSuffix(item, "Item")
		} else {
			item = singularName(item)
		}
		if isObject(s.Items) {
			c.walk(n, s.Items, c.unique(item), false, "")
		} else {
			c.child(n, s.Items, item)
		}
	case s.MapValues != nil:
		c.child(n, s.MapValues, name+"Value")
	}
}

// isObject: an object with known fields (only those become named types).
func isObject(s *schema.Schema) bool {
	return s != nil && s.Is("object") && s.Props != nil && len(s.PropOrder) > 0
}

func singularName(s string) string {
	switch {
	case strings.HasSuffix(s, "ies") && len(s) > 4:
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "ses") && len(s) > 4:
		return s[:len(s)-2]
	case strings.HasSuffix(s, "ss"):
		return s
	case strings.HasSuffix(s, "s") && len(s) > 2:
		return s[:len(s)-1]
	}
	return s + "Item"
}

// Generate renders types in a language.
func Generate(lang string, types []Named, o Options) (string, error) {
	c := &collector{used: map[string]int{}}
	n := names{}
	for _, t := range types {
		c.walk(n, t.Schema, c.unique(t.Name), true, t.Comment)
	}
	var b strings.Builder
	if o.Header != "" {
		for _, l := range strings.Split(o.Header, "\n") {
			b.WriteString("// " + l + "\n")
		}
		b.WriteString("\n")
	}
	switch lang {
	case TypeScript:
		for i, d := range c.decls {
			if i > 0 {
				b.WriteString("\n")
			}
			writeTS(&b, n, d)
		}
	case Zod:
		b.WriteString("import { z } from \"zod\";\n")
		for _, d := range c.decls {
			b.WriteString("\n")
			writeZod(&b, n, d)
		}
	case Go:
		pkg := o.Package
		if pkg == "" {
			pkg = "api"
		}
		var body strings.Builder
		needTime := false
		for _, d := range c.decls {
			body.WriteString("\n")
			if writeGo(&body, n, d) {
				needTime = true
			}
		}
		b.WriteString("package " + pkg + "\n")
		if needTime {
			b.WriteString("\nimport \"time\"\n")
		}
		b.WriteString(body.String())
		if src, err := format.Source([]byte(b.String())); err == nil {
			return string(src), nil
		}
	default:
		return "", fmt.Errorf("unknown language %q (use ts, zod or go)", lang)
	}
	return b.String(), nil
}

// ---- TypeScript ----

func writeTS(b *strings.Builder, n names, d decl) {
	if d.comment != "" {
		b.WriteString("/** " + upperFirst(d.comment) + ". */\n")
	}
	if isObject(d.s) && !d.s.Nullable() {
		b.WriteString("export interface " + d.name + " {\n")
		for _, k := range d.s.PropOrder {
			p := d.s.Props[k]
			if p.HasFormat() {
				b.WriteString("  /** format: " + p.Format + " */\n")
			}
			opt := ""
			if !d.s.IsRequired(k) {
				opt = "?"
			}
			b.WriteString("  " + tsKey(k) + opt + ": " + tsType(n, p, false) + ";\n")
		}
		b.WriteString("}\n")
		return
	}
	b.WriteString("export type " + d.name + " = " + tsType(n, d.s, true) + ";\n")
}

func tsType(n names, s *schema.Schema, top bool) string {
	if name, ok := n[s]; ok && !top {
		return withNull(name, s, " | null")
	}
	if s == nil || len(s.Types) == 0 {
		return "unknown"
	}
	var parts []string
	for _, t := range s.NonNull() {
		switch t {
		case "string":
			parts = append(parts, "string")
		case "integer", "number":
			parts = append(parts, "number")
		case "boolean":
			parts = append(parts, "boolean")
		case "array":
			it := "unknown"
			if s.Items != nil {
				it = tsType(n, s.Items, false)
			}
			if strings.ContainsAny(it, "| ") {
				it = "(" + it + ")"
			}
			parts = append(parts, it+"[]")
		case "object":
			switch {
			case s.MapValues != nil:
				parts = append(parts, "Record<string, "+tsType(n, s.MapValues, false)+">")
			case isObject(s) && top:
				var fields []string
				for _, k := range s.PropOrder {
					opt := ""
					if !s.IsRequired(k) {
						opt = "?"
					}
					fields = append(fields, tsKey(k)+opt+": "+tsType(n, s.Props[k], false))
				}
				parts = append(parts, "{ "+strings.Join(fields, "; ")+" }")
			default:
				parts = append(parts, "Record<string, unknown>")
			}
		}
	}
	if len(parts) == 0 {
		parts = []string{"null"}
		return "null"
	}
	return withNull(strings.Join(parts, " | "), s, " | null")
}

func withNull(t string, s *schema.Schema, suffix string) string {
	if s.Nullable() {
		return t + suffix
	}
	return t
}

func tsKey(k string) string {
	if isIdent(k) {
		return k
	}
	return strconv.Quote(k)
}

func isIdent(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if !(r == '_' || r == '$' || unicode.IsLetter(r) || (i > 0 && unicode.IsDigit(r))) {
			return false
		}
	}
	return true
}

// ---- Zod ----

func writeZod(b *strings.Builder, n names, d decl) {
	if d.comment != "" {
		b.WriteString("/** " + upperFirst(d.comment) + ". */\n")
	}
	b.WriteString("export const " + d.name + " = " + zodType(n, d.s, true) + ";\n")
	b.WriteString("export type " + d.name + " = z.infer<typeof " + d.name + ">;\n")
}

func zodType(n names, s *schema.Schema, top bool) string {
	if name, ok := n[s]; ok && !top {
		if s.Nullable() {
			return name + ".nullable()"
		}
		return name
	}
	if s == nil || len(s.Types) == 0 {
		return "z.unknown()"
	}
	var parts []string
	for _, t := range s.NonNull() {
		switch t {
		case "string":
			parts = append(parts, "z.string()"+zodFormat(s))
		case "integer":
			parts = append(parts, "z.number().int()")
		case "number":
			parts = append(parts, "z.number()")
		case "boolean":
			parts = append(parts, "z.boolean()")
		case "array":
			it := "z.unknown()"
			if s.Items != nil {
				it = zodType(n, s.Items, false)
			}
			parts = append(parts, "z.array("+it+")")
		case "object":
			switch {
			case s.MapValues != nil:
				parts = append(parts, "z.record(z.string(), "+zodType(n, s.MapValues, false)+")")
			case isObject(s):
				var fields []string
				for _, k := range s.PropOrder {
					f := zodType(n, s.Props[k], false)
					if !s.IsRequired(k) {
						f += ".optional()"
					}
					fields = append(fields, "  "+tsKey(k)+": "+f+",")
				}
				parts = append(parts, "z.object({\n"+strings.Join(fields, "\n")+"\n})")
			default:
				parts = append(parts, "z.record(z.string(), z.unknown())")
			}
		}
	}
	var out string
	switch len(parts) {
	case 0:
		return "z.null()"
	case 1:
		out = parts[0]
	default:
		out = "z.union([" + strings.Join(parts, ", ") + "])"
	}
	if s.Nullable() {
		out += ".nullable()"
	}
	return out
}

func zodFormat(s *schema.Schema) string {
	if !s.HasFormat() {
		return ""
	}
	switch s.Format {
	case "date":
		return ".date()"
	case "date-time":
		return ".datetime({ offset: true })"
	case "email":
		return ".email()"
	case "uuid":
		return ".uuid()"
	case "uri":
		return ".url()"
	}
	return ""
}

// ---- Go ----

// writeGo returns true if the declaration uses time.Time.
func writeGo(b *strings.Builder, n names, d decl) bool {
	usesTime := false
	if d.comment != "" {
		b.WriteString("// " + d.name + " is the " + d.comment + ".\n")
	}
	if isObject(d.s) {
		b.WriteString("type " + d.name + " struct {\n")
		var rows [][3]string
		used := map[string]int{}
		for _, k := range d.s.PropOrder {
			p := d.s.Props[k]
			opt := !d.s.IsRequired(k)
			t, tm := goType(n, p, opt)
			usesTime = usesTime || tm
			field := goField(k)
			used[field]++
			if used[field] > 1 {
				field += strconv.Itoa(used[field])
			}
			tag := k
			if opt {
				tag += ",omitempty"
			}
			comment := ""
			if p.HasFormat() && p.Format == "date" {
				comment = " // YYYY-MM-DD"
			}
			rows = append(rows, [3]string{field, t, "`json:\"" + tag + "\"`" + comment})
		}
		w0, w1 := 0, 0
		for _, r := range rows {
			w0, w1 = max(w0, len(r[0])), max(w1, len(r[1]))
		}
		for _, r := range rows {
			fmt.Fprintf(b, "\t%-*s %-*s %s\n", w0, r[0], w1, r[1], r[2])
		}
		b.WriteString("}\n")
		return usesTime
	}
	t, tm := goType(n, d.s, false)
	if name, ok := n[d.s]; ok && name == d.name {
		t, tm = goTypeNoName(n, d.s)
	}
	b.WriteString("type " + d.name + " " + t + "\n")
	return tm
}

func goType(n names, s *schema.Schema, optional bool) (string, bool) {
	if name, ok := n[s]; ok {
		if s.Nullable() || optional {
			return "*" + name, false
		}
		return name, false
	}
	t, tm := goTypeNoName(n, s)
	if s != nil && s.Nullable() && !strings.HasPrefix(t, "[]") && !strings.HasPrefix(t, "map[") && t != "any" {
		t = "*" + t
	}
	return t, tm
}

func goTypeNoName(n names, s *schema.Schema) (string, bool) {
	if s == nil {
		return "any", false
	}
	nn := s.NonNull()
	if len(nn) != 1 {
		return "any", false
	}
	switch nn[0] {
	case "string":
		if s.HasFormat() && s.Format == "date-time" {
			return "time.Time", true
		}
		return "string", false
	case "integer":
		return "int", false
	case "number":
		return "float64", false
	case "boolean":
		return "bool", false
	case "array":
		if s.Items == nil {
			return "[]any", false
		}
		t, tm := goType(n, s.Items, false)
		return "[]" + t, tm
	case "object":
		if s.MapValues != nil {
			t, tm := goType(n, s.MapValues, false)
			return "map[string]" + t, tm
		}
		if name, ok := n[s]; ok {
			return name, false
		}
		return "map[string]any", false
	}
	return "any", false
}

var initialisms = map[string]string{
	"id": "ID", "ok": "OK", "url": "URL", "uri": "URI", "api": "API", "http": "HTTP", "https": "HTTPS", "json": "JSON",
	"uuid": "UUID", "ip": "IP", "html": "HTML", "sql": "SQL", "ui": "UI", "jwt": "JWT", "dob": "DOB",
}

// goField: "display_name" -> DisplayName, "userId" -> UserID, "2fa" -> X2fa.
func goField(k string) string {
	words := splitWords(k)
	var b strings.Builder
	for _, w := range words {
		if up, ok := initialisms[strings.ToLower(w)]; ok {
			b.WriteString(up)
			continue
		}
		b.WriteString(upperFirst(w))
	}
	s := b.String()
	if s == "" {
		return "Field"
	}
	if !unicode.IsLetter([]rune(s)[0]) {
		s = "X" + s
	}
	return s
}

// splitWords splits snake, kebab and camel case.
func splitWords(s string) []string {
	var words []string
	var cur []rune
	rs := []rune(s)
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = nil
		}
	}
	for i, r := range rs {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && i > 0 && (unicode.IsLower(rs[i-1]) || (i+1 < len(rs) && unicode.IsLower(rs[i+1]) && unicode.IsUpper(rs[i-1]))):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return words
}

func pascal(s string) string {
	var b strings.Builder
	for _, w := range splitWords(s) {
		b.WriteString(upperFirst(w))
	}
	return b.String()
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// Langs lists the supported languages.
func Langs() []string {
	l := []string{TypeScript, Zod, Go}
	sort.Strings(l)
	return l
}

func samples(n int) string {
	if n == 1 {
		return "1 sample"
	}
	return fmt.Sprintf("%d samples", n)
}
