package apispec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dineshanjana/devpeek/internal/schema"
)

// DocOptions control the OpenAPI document.
type DocOptions struct {
	Title    string
	Version  string // the API's version (info.version)
	Examples bool   // include one captured example per body
	Tool     string // e.g. "devpeek 1.0.0"
}

const maxExampleBytes = 4096

// OpenAPI renders the operations as an OpenAPI 3.1 document.
func (sp *Spec) OpenAPI(o DocOptions) *schema.Map {
	if o.Title == "" {
		o.Title = "API inferred from browser traffic"
	}
	if o.Version == "" {
		o.Version = "0.0.0"
	}
	calls := 0
	for _, op := range sp.Operations {
		calls += op.Calls
	}
	doc := schema.NewMap().Set("openapi", "3.1.0")
	doc.Set("info", schema.NewMap().
		Set("title", o.Title).
		Set("version", o.Version).
		Set("description", fmt.Sprintf("Inferred by %s from %d captured requests. It describes only the calls, fields and status codes that were seen; review it before publishing. Secrets in examples are redacted.", o.Tool, calls)))

	hosts := sp.Hosts()
	scheme := map[string]string{}
	for _, op := range sp.Operations {
		scheme[op.Host] = op.Scheme
	}
	var servers []any
	for _, h := range hosts {
		servers = append(servers, schema.NewMap().Set("url", scheme[h]+"://"+h))
	}
	if len(servers) > 0 {
		doc.Set("servers", servers)
	}

	paths := schema.NewMap()
	auth := map[string]bool{}
	var conflicts []string
	// Each path belongs to the busiest host that uses it (hosts is sorted
	// by calls), so a mock or a second backend never displaces the main API.
	rank := map[string]int{}
	for i, h := range hosts {
		rank[h] = i
	}
	owner := map[string]string{}
	for _, op := range sp.Operations {
		if h, ok := owner[op.Path]; !ok || rank[op.Host] < rank[h] {
			owner[op.Path] = op.Host
		}
	}
	for _, op := range sp.Operations {
		if _, ok := paths.Get(op.Path); ok {
			continue
		}
		item := schema.NewMap()
		paths.Set(op.Path, item)
		if h := owner[op.Path]; h != hosts[0] {
			item.Set("servers", []any{schema.NewMap().Set("url", scheme[h]+"://"+h)})
		}
	}
	// The owner's operations first, then other hosts' where they don't clash
	// (with their own servers entry).
	for pass := 0; pass < 2; pass++ {
		for _, op := range sp.Operations {
			own := op.Host == owner[op.Path]
			if own != (pass == 0) {
				continue
			}
			v, _ := paths.Get(op.Path)
			item := v.(*schema.Map)
			m := strings.ToLower(op.Method)
			if _, dup := item.Get(m); dup {
				conflicts = append(conflicts, op.Method+" "+op.Host+op.Path)
				continue
			}
			r := op.render(o)
			if !own {
				r.Set("servers", []any{schema.NewMap().Set("url", op.Scheme+"://"+op.Host)})
			}
			item.Set(m, r)
			for _, a := range op.Auth {
				auth[a] = true
			}
		}
	}
	doc.Set("paths", paths)
	if len(auth) > 0 {
		schemes := schema.NewMap()
		for _, a := range sortedSet(auth) {
			name, def := securityScheme(a)
			schemes.Set(name, def)
		}
		doc.Set("components", schema.NewMap().Set("securitySchemes", schemes))
	}
	if len(conflicts) > 0 {
		doc.Set("x-devpeek-skipped", schema.NewMap().
			Set("reason", "the same method and path was seen on another host; generate a spec per host with --host").
			Set("operations", conflicts))
	}
	return doc
}

func (op *Operation) render(o DocOptions) *schema.Map {
	m := schema.NewMap().
		Set("operationId", op.OperationID).
		Set("summary", op.Method+" "+op.Path)
	var params []any
	for _, p := range op.PathParams {
		pm := schema.NewMap().Set("name", p.Name).Set("in", "path").Set("required", true).Set("schema", p.Schema.JSONSchema())
		if o.Examples && p.Example != "" {
			pm.Set("example", p.Example)
		}
		params = append(params, pm)
	}
	for _, p := range op.Query {
		pm := schema.NewMap().Set("name", p.Name).Set("in", "query")
		if p.Required {
			pm.Set("required", true)
		}
		pm.Set("schema", p.Schema.JSONSchema())
		if o.Examples && p.Example != "" {
			pm.Set("example", p.Example)
		}
		params = append(params, pm)
	}
	if len(params) > 0 {
		m.Set("parameters", params)
	}
	if op.Request != nil {
		m.Set("requestBody", schema.NewMap().Set("required", true).Set("content", content(op.Request, o)))
	}
	resps := schema.NewMap()
	for _, code := range op.StatusCodes() {
		r := schema.NewMap().Set("description", statusText(code))
		if b := op.Responses[code]; b != nil {
			r.Set("content", content(b, o))
		}
		resps.Set(strconv.Itoa(code), r)
	}
	m.Set("responses", resps)
	if len(op.Auth) > 0 {
		var sec []any
		for _, a := range op.Auth {
			name, _ := securityScheme(a)
			sec = append(sec, schema.NewMap().Set(name, []string{}))
		}
		m.Set("security", sec)
	}
	m.Set("x-devpeek", schema.NewMap().Set("calls", op.Calls).Set("request_ids", op.RequestIDs))
	return m
}

func content(b *Body, o DocOptions) *schema.Map {
	media := schema.NewMap()
	switch {
	case b.Opaque:
		media.Set("schema", schema.NewMap().Set("type", "string"))
	default:
		media.Set("schema", b.Schema.JSONSchema())
		if o.Examples && b.Example != nil {
			if raw, err := json.Marshal(b.Example); err == nil && len(raw) <= maxExampleBytes {
				media.Set("example", b.Example)
			}
		}
	}
	return schema.NewMap().Set(b.ContentType, media)
}

func securityScheme(a string) (string, *schema.Map) {
	switch {
	case a == "basic":
		return "basicAuth", schema.NewMap().Set("type", "http").Set("scheme", "basic")
	case strings.HasPrefix(a, "apikey:"):
		h := strings.TrimPrefix(a, "apikey:")
		return "apiKey" + camel(h), schema.NewMap().Set("type", "apiKey").Set("in", "header").Set("name", h)
	}
	return "bearerAuth", schema.NewMap().Set("type", "http").Set("scheme", "bearer")
}

func statusText(code int) string {
	if t := http.StatusText(code); t != "" {
		return t
	}
	return "Status " + strconv.Itoa(code)
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// YAML renders an OpenAPI document with the 2-space indentation that
// OpenAPI tooling and hand-written specs use (yaml.v3 defaults to 4).
func YAML(doc any) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
