package contract

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Spec is a loaded OpenAPI document.
type Spec struct {
	Path     string
	Version  string
	basePath string
	doc      map[string]any
	ops      []*specOp
}

type specOp struct {
	method  string
	path    string // template, without the base path
	segs    []string
	pointer string // JSON pointer of the operation
	op      map[string]any
}

// LoadSpec reads an OpenAPI 3.x file (YAML or JSON).
func LoadSpec(path string) (*Spec, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".yaml" && ext != ".yml" && ext != ".json" {
		return nil, fmt.Errorf("%s: expected a .yaml, .yml or .json OpenAPI file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) > 20<<20 {
		return nil, fmt.Errorf("%s is larger than 20 MB", path)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ver, _ := doc["openapi"].(string)
	if !strings.HasPrefix(ver, "3.") {
		if _, ok := doc["swagger"]; ok {
			return nil, fmt.Errorf("%s is Swagger 2.0; convert it to OpenAPI 3 first", path)
		}
		return nil, fmt.Errorf("%s: not an OpenAPI 3 document (missing \"openapi: 3.x\")", path)
	}
	s := &Spec{Path: path, Version: ver, doc: doc}
	if servers, ok := doc["servers"].([]any); ok && len(servers) > 0 {
		if sv, ok := servers[0].(map[string]any); ok {
			if u, ok := sv["url"].(string); ok {
				if pu, err := url.Parse(u); err == nil {
					s.basePath = strings.TrimRight(pu.Path, "/")
				}
			}
		}
	}
	paths, _ := doc["paths"].(map[string]any)
	keys := make([]string, 0, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, p := range keys {
		item, _ := paths[p].(map[string]any)
		for m, v := range item {
			op, ok := v.(map[string]any)
			lm := strings.ToLower(m)
			if !ok || !isHTTPMethod(lm) {
				continue
			}
			so := &specOp{method: strings.ToUpper(lm), path: p, op: op,
				pointer: "#/paths/" + escapePointer(p) + "/" + lm}
			for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
				if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
					seg = "*"
				}
				if seg != "" {
					so.segs = append(so.segs, seg)
				}
			}
			s.ops = append(s.ops, so)
		}
	}
	return s, nil
}

func isHTTPMethod(m string) bool {
	switch m {
	case "get", "put", "post", "delete", "options", "head", "patch", "trace":
		return true
	}
	return false
}

func escapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// find matches a captured request path to an operation.
func (s *Spec) find(method, path string) *specOp {
	if s.basePath != "" {
		if !strings.HasPrefix(path, s.basePath) {
			return nil
		}
		path = strings.TrimPrefix(path, s.basePath)
	}
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if len(segs) == 1 && segs[0] == "" {
		segs = nil
	}
	var best *specOp
	bestScore := -1
	for _, op := range s.ops {
		if op.method != method || len(op.segs) != len(segs) {
			continue
		}
		score := 0
		ok := true
		for i, sg := range op.segs {
			switch {
			case sg == "*":
				score++
			case sg == segs[i]:
				score += 10
			default:
				ok = false
			}
			if !ok {
				break
			}
		}
		if ok && score > bestScore {
			best, bestScore = op, score
		}
	}
	return best
}

// requestType returns the JSON request body schema of an operation.
func (s *Spec) requestType(op *specOp) (*Type, string) {
	rb := s.deref(op.op["requestBody"], 0)
	if rb == nil {
		return nil, ""
	}
	sch, ct := jsonContent(rb)
	if sch == nil {
		return nil, ""
	}
	return s.convert(sch, 0), op.pointer + "/requestBody/content/" + escapePointer(ct) + "/schema"
}

// responseType returns the schema for a status: exact code, then "4XX",
// then "default". documented is false if no entry covers the status.
func (s *Spec) responseType(op *specOp, status int) (t *Type, pointer string, documented bool) {
	resps, _ := op.op["responses"].(map[string]any)
	code := strconv.Itoa(status)
	for _, k := range []string{code, code[:1] + "XX", code[:1] + "xx", "default"} {
		r, ok := resps[k]
		if !ok {
			continue
		}
		rm := s.deref(r, 0)
		sch, ct := jsonContent(rm)
		if sch == nil {
			return nil, "", true
		}
		return s.convert(sch, 0), op.pointer + "/responses/" + k + "/content/" + escapePointer(ct) + "/schema", true
	}
	return nil, "", false
}

func jsonContent(m map[string]any) (map[string]any, string) {
	content, _ := m["content"].(map[string]any)
	keys := make([]string, 0, len(content))
	for k := range content {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		mt := strings.ToLower(strings.TrimSpace(strings.SplitN(k, ";", 2)[0]))
		if mt == "application/json" || strings.HasSuffix(mt, "+json") || mt == "*/*" {
			if media, ok := content[k].(map[string]any); ok {
				if sch, ok := media["schema"].(map[string]any); ok {
					return sch, k
				}
			}
		}
	}
	return nil, ""
}

// deref follows a local $ref ("#/components/...").
func (s *Spec) deref(v any, depth int) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	ref, ok := m["$ref"].(string)
	if !ok || depth > 20 {
		return m
	}
	if !strings.HasPrefix(ref, "#/") {
		return map[string]any{} // external refs aren't followed: accept anything
	}
	var cur any = s.doc
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		cm, ok := cur.(map[string]any)
		if !ok {
			return map[string]any{}
		}
		cur = cm[part]
	}
	return s.deref(cur, depth+1)
}

// convert turns an OpenAPI schema into a Type.
func (s *Spec) convert(sch map[string]any, depth int) *Type {
	if depth > 25 {
		return &Type{Kind: "any"}
	}
	name := ""
	if ref, ok := sch["$ref"].(string); ok {
		name = ref[strings.LastIndex(ref, "/")+1:]
	}
	sch = s.deref(sch, 0)
	if sch == nil {
		return &Type{Kind: "any"}
	}
	t := &Type{Name: name}
	if all, ok := sch["allOf"].([]any); ok {
		// Merge object parts.
		t.Kind = "object"
		for _, part := range all {
			pm, _ := part.(map[string]any)
			pt := s.convert(pm, depth+1)
			if pt.Kind == "object" {
				t.Fields = append(t.Fields, pt.Fields...)
				t.Closed = t.Closed || pt.Closed
			} else if pt.Kind != "any" {
				t.Kind = pt.Kind
			}
		}
		return t
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		if alts, ok := sch[key].([]any); ok && len(alts) > 0 {
			t.Kind = "any"
			for _, a := range alts {
				am, _ := a.(map[string]any)
				t.Alts = append(t.Alts, s.convert(am, depth+1))
			}
			return t
		}
	}
	switch ty := sch["type"].(type) {
	case string:
		t.Kind = ty
	case []any:
		for _, x := range ty {
			xs, _ := x.(string)
			if xs == "null" {
				t.Nullable = true
			} else if t.Kind == "" {
				t.Kind = xs
			} else {
				// Several non-null types: accept any of them.
				t.Alts = append(t.Alts, &Type{Kind: t.Kind}, &Type{Kind: xs})
				t.Kind = "any"
			}
		}
	}
	if n, _ := sch["nullable"].(bool); n {
		t.Nullable = true
	}
	if t.Kind == "" {
		switch {
		case sch["properties"] != nil:
			t.Kind = "object"
		case sch["items"] != nil:
			t.Kind = "array"
		default:
			t.Kind = "any"
		}
	}
	t.Format, _ = sch["format"].(string)
	if enum, ok := sch["enum"].([]any); ok {
		for _, e := range enum {
			if e == nil {
				t.Nullable = true
				continue
			}
			t.Enum = append(t.Enum, fmt.Sprint(e))
		}
	}
	switch t.Kind {
	case "object":
		req := map[string]bool{}
		if rs, ok := sch["required"].([]any); ok {
			for _, r := range rs {
				if s, ok := r.(string); ok {
					req[s] = true
				}
			}
		}
		props, _ := sch["properties"].(map[string]any)
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			pm, _ := props[k].(map[string]any)
			t.Fields = append(t.Fields, &Field{Name: k, Type: s.convert(pm, depth+1), Required: req[k]})
		}
		switch ap := sch["additionalProperties"].(type) {
		case bool:
			t.Closed = !ap
		case map[string]any:
			if len(props) == 0 {
				t.Kind = "map"
				t.Elem = s.convert(ap, depth+1)
			}
		}
	case "array":
		im, _ := sch["items"].(map[string]any)
		t.Elem = s.convert(im, depth+1)
	}
	return t
}
