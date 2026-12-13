package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dineshanjana/devpeek/internal/apispec"
	"github.com/dineshanjana/devpeek/internal/codegen"
	"github.com/dineshanjana/devpeek/internal/contract"
	"github.com/dineshanjana/devpeek/internal/traffic"
	"github.com/dineshanjana/devpeek/internal/version"
)

// registerCodeTools adds the traffic-to-code tools: get_api_spec,
// generate_types and check_contract.
func (t *tools) registerCodeTools(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_api_spec",
		Description: "OpenAPI 3.1 description of the API as actually used by the frontend, inferred from captured fetch/XHR " +
			"traffic: paths, parameters, request bodies and a response schema per status code, with formats (date, " +
			"email, uuid…) and required fields. Pass `endpoint` (\"PATCH /api/profile\") for one operation. Describes " +
			"only what was seen.",
		Annotations: readOnly("API spec from traffic"),
	}, t.apiSpec)
	sdk.AddTool(s, &sdk.Tool{
		Name: "generate_types",
		Description: "TypeScript interfaces, Zod schemas or Go structs for an endpoint's request body, success response " +
			"and error response, inferred from every captured call. Use it to write correctly typed client or server " +
			"code instead of guessing field names.",
		Annotations: readOnly("Types from traffic"),
	}, t.generateTypes)
	sdk.AddTool(s, &sdk.Tool{
		Name: "check_contract",
		Description: "Compare what the frontend really sent with what the backend expects. With `go_dir`: finds each " +
			"endpoint's Go handler and the struct it decodes the JSON body into, and reports fields Go silently drops " +
			"(e.g. sendEmail vs send_email), values that fail to decode (\"7\" into an int), bad time.Time formats and " +
			"missing required fields, each with the struct field's file:line. With `spec_path`: checks requests and " +
			"responses against an OpenAPI 3 file. Reads only .go files or the spec file.",
		Annotations: readOnly("Check API contract"),
	}, t.checkContract)
}

type specIn struct {
	Host     string `json:"host,omitempty" jsonschema:"only this host, e.g. localhost:8080"`
	Endpoint string `json:"endpoint,omitempty" jsonschema:"one operation, e.g. PATCH /api/profile or GET /api/users/:id"`
	Examples bool   `json:"examples,omitempty" jsonschema:"include one captured (redacted) example per body (default false)"`
}

func (t *tools) load(ctx context.Context, host string) (*traffic.Result, error) {
	// Never Reveal: MCP output is always redacted.
	res, err := traffic.Load(ctx, traffic.Query{Host: host})
	if err != nil {
		return nil, err
	}
	if len(res.Requests) == 0 {
		return nil, errors.New("no fetch/XHR requests captured yet; ask the user to use the app in the Devpeek browser")
	}
	return res, nil
}

func (t *tools) apiSpec(ctx context.Context, _ *sdk.CallToolRequest, in specIn) (*sdk.CallToolResult, any, error) {
	res, err := t.load(ctx, in.Host)
	if err != nil {
		return failure(err)
	}
	sp := apispec.Build(res.Requests)
	if in.Endpoint != "" {
		op, err := findOp(sp, in.Endpoint)
		if err != nil {
			return failure(err)
		}
		sp = &apispec.Spec{Operations: []*apispec.Operation{op}}
	}
	doc := sp.OpenAPI(apispec.DocOptions{Title: "API inferred from browser traffic", Examples: in.Examples, Tool: "devpeek " + version.Version})
	return result(map[string]any{"openapi": doc, "untrusted_content": true,
		"note": "Inferred from captured traffic only: fields and statuses that never appeared are missing."})
}

func findOp(sp *apispec.Spec, endpoint string) (*apispec.Operation, error) {
	m, p, ok := strings.Cut(strings.TrimSpace(endpoint), " ")
	if !ok {
		return nil, fmt.Errorf("endpoint must look like \"PATCH /api/profile\"")
	}
	ops := sp.FindAll(m, strings.TrimSpace(p))
	if len(ops) == 0 {
		multiHost := len(sp.Hosts()) > 1
		var known []string
		for _, o := range sp.Operations {
			l := o.Method + " " + o.Pattern
			if multiHost {
				l = o.Method + " " + o.Host + o.Pattern
			}
			known = append(known, l)
			if len(known) >= 30 {
				break
			}
		}
		return nil, fmt.Errorf("no captured endpoint %q; captured: %s", endpoint, strings.Join(known, ", "))
	}
	if len(ops) > 1 {
		hosts := make([]string, len(ops))
		for i, o := range ops {
			hosts[i] = o.Host
		}
		return nil, fmt.Errorf("%s %s was captured on several hosts (%s); pass host to pick one", ops[0].Method, ops[0].Pattern, strings.Join(hosts, ", "))
	}
	op := ops[0]
	return op, nil
}

type typesIn struct {
	Endpoint string `json:"endpoint" jsonschema:"the endpoint, e.g. PATCH /api/profile (see get_api_endpoints)"`
	Lang     string `json:"lang,omitempty" jsonschema:"ts (default), zod or go"`
	Host     string `json:"host,omitempty" jsonschema:"only this host"`
	Package  string `json:"package,omitempty" jsonschema:"Go package name (default api)"`
}

func (t *tools) generateTypes(ctx context.Context, _ *sdk.CallToolRequest, in typesIn) (*sdk.CallToolResult, any, error) {
	if in.Endpoint == "" {
		return failure(errors.New("endpoint is required, e.g. \"PATCH /api/profile\""))
	}
	if in.Lang == "" {
		in.Lang = codegen.TypeScript
	}
	res, err := t.load(ctx, in.Host)
	if err != nil {
		return failure(err)
	}
	op, err := findOp(apispec.Build(res.Requests), in.Endpoint)
	if err != nil {
		return failure(err)
	}
	named := codegen.ForOperation(op)
	if len(named) == 0 {
		return failure(errors.New("no JSON bodies were captured for this endpoint"))
	}
	code, err := codegen.Generate(in.Lang, named, codegen.Options{Package: in.Package,
		Header: fmt.Sprintf("Generated by devpeek %s from %d captured calls to %s.", version.Version, op.Calls, op.Label())})
	if err != nil {
		return failure(err)
	}
	return result(map[string]any{"lang": in.Lang, "code": code, "calls": op.Calls, "request_ids": op.RequestIDs})
}

type contractIn struct {
	GoDir       string `json:"go_dir,omitempty" jsonschema:"folder with the Go backend source (absolute, or relative to where the agent runs devpeek)"`
	SpecPath    string `json:"spec_path,omitempty" jsonschema:"OpenAPI 3 file (.yaml or .json)"`
	Host        string `json:"host,omitempty" jsonschema:"only traffic to this host"`
	IncludeInfo bool   `json:"include_info,omitempty" jsonschema:"also return notes (fields never sent, case-only matches)"`
}

func (t *tools) checkContract(ctx context.Context, _ *sdk.CallToolRequest, in contractIn) (*sdk.CallToolResult, any, error) {
	if in.GoDir == "" && in.SpecPath == "" {
		return failure(errors.New("give go_dir (the Go backend folder) or spec_path (an OpenAPI file)"))
	}
	res, err := t.load(ctx, in.Host)
	if err != nil {
		return failure(err)
	}
	var reps []*contract.Report
	if in.GoDir != "" {
		idx, err := contract.ScanGo(in.GoDir)
		if err != nil {
			return failure(err)
		}
		reps = append(reps, contract.CheckGo(idx, res.Requests, contract.GoOptions{ServedBy: res.ServedBy(ctx, 60)}))
	}
	if in.SpecPath != "" {
		s, err := contract.LoadSpec(in.SpecPath)
		if err != nil {
			return failure(err)
		}
		reps = append(reps, contract.CheckSpec(s, res.Requests))
	}
	out := []map[string]any{}
	for _, r := range reps {
		e, w, i := r.Counts()
		kept := []contract.Finding{}
		for _, f := range r.Findings {
			if f.Severity == contract.SevInfo && !in.IncludeInfo {
				continue
			}
			if len(kept) < t.maxItems {
				kept = append(kept, f)
			}
		}
		rep := map[string]any{"source": r.Source, "errors": e, "warnings": w, "notes": i,
			"checked": r.Checked, "findings": kept}
		if len(r.Notes) > 0 {
			rep["messages"] = r.Notes
		}
		out = append(out, rep)
	}
	return result(map[string]any{"reports": out,
		"hint": "Each finding has the struct field or spec location to fix and request_ids for get_request_details. After a fix, use expect_request to verify."})
}
