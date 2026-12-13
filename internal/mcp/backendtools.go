package mcp

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
)

// registerBackendTools adds the full-stack tools: get_request_trace and
// get_backend_logs.
func (t *tools) registerBackendTools(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_request_trace",
		Description: "Full-stack timeline of one browser request: the browser request, the backend span that served it " +
			"(with the handler file:line, error and panic stack), its database queries and outgoing calls, and the backend " +
			"log lines written while it ran. Each backend item has a `match`: exact (same request, proven by a header or " +
			"trace ID), route (same method and path at the same time), during (other backend work while the request ran, " +
			"for example a Next.js server calling a Go API), span/request/time for logs. Needs a backend connected through " +
			"`devpeek run`, the Devpeek Go middleware or OpenTelemetry; otherwise only the browser item is returned.",
		Annotations: readOnly("Full-stack request trace"),
	}, t.requestTrace)
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_backend_logs",
		Description: "Recent backend log lines (from `devpeek run`, the Go middleware or OpenTelemetry), newest last. " +
			"Filter by service, minimum level, time and text. Panics and stack traces are grouped into one entry with " +
			"attrs.stack. Also returns the connected services.",
		Annotations: readOnly("Backend logs"),
	}, t.backendLogs)
}

type traceIn struct {
	ID int `json:"id" jsonschema:"request ID from get_recent_requests or get_failed_requests"`
}

func (t *tools) requestTrace(ctx context.Context, _ *sdk.CallToolRequest, in traceIn) (*sdk.CallToolResult, any, error) {
	if in.ID <= 0 {
		return failure(errors.New("id is required (a request ID such as 42 from get_recent_requests)"))
	}
	var tr api.TraceResponse
	if err := get(ctx, "/v1/requests/"+strconv.Itoa(in.ID)+"/trace", url.Values{}, &tr); err != nil {
		return failure(err)
	}
	return result(tr)
}

type logsIn struct {
	Service string `json:"service,omitempty" jsonschema:"only this service (see services in the result)"`
	Level   string `json:"level,omitempty" jsonschema:"minimum level: debug, info, warn or error (default: all)"`
	Since   string `json:"since,omitempty" jsonschema:"only lines newer than this, e.g. 5m"`
	Query   string `json:"query,omitempty" jsonschema:"text the line must contain (case-insensitive)"`
	TraceID string `json:"trace_id,omitempty" jsonschema:"only lines from this trace"`
	Limit   int    `json:"limit,omitempty" jsonschema:"maximum number of lines (default 20, max 50)"`
}

func (t *tools) backendLogs(ctx context.Context, _ *sdk.CallToolRequest, in logsIn) (*sdk.CallToolResult, any, error) {
	q := url.Values{"limit": {strconv.Itoa(t.limit(in.Limit, 20))}}
	setIf(q, "service", in.Service)
	setIf(q, "level", in.Level)
	setIf(q, "since", in.Since)
	setIf(q, "q", in.Query)
	setIf(q, "trace", in.TraceID)
	var logs api.ListResponse[backend.Log]
	if err := get(ctx, "/v1/backend/logs", q, &logs); err != nil {
		return failure(err)
	}
	var svc struct {
		Items []backend.Service `json:"items"`
	}
	if err := get(ctx, "/v1/backend/services", nil, &svc); err != nil {
		return failure(err)
	}
	out := map[string]any{"services": svc.Items, "logs": logs}
	if len(svc.Items) == 0 {
		out["note"] = "No backend is connected. Ask the user to start their server with `devpeek run -- <command>` (or add the Devpeek Go middleware, or point OpenTelemetry at Devpeek)."
	}
	return result(out)
}
