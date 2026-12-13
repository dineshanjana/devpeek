package mcp

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/doctor"
	"github.com/dineshanjana/devpeek/internal/snapdiff"
	"github.com/dineshanjana/devpeek/internal/snapshot"
)

// registerDebugTools adds the debugging tools: run_doctor, diff_snapshots and
// get_websocket_events.
func (t *tools) registerDebugTools(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "run_doctor",
		Description: "Analyse the captured traffic for problems and return findings sorted by severity: unreachable servers, " +
			"CORS failures, failing endpoints, uncaught exceptions, duplicate and N+1 requests, slow endpoints, request " +
			"waterfalls, large responses, secrets in URLs, risky CORS, insecure cookies, missing security headers, mixed " +
			"content and third-party hosts. Each finding has a hint and example request IDs for get_request_details.",
		Annotations: readOnly("Traffic doctor"),
	}, t.runDoctor)
	sdk.AddTool(s, &sdk.Tool{
		Name: "diff_snapshots",
		Description: "Compare traffic before and after a change. `before` is a snapshot the user saved with " +
			"`devpeek snapshot save <name>`; `after` is another snapshot, or empty for everything captured since `before` " +
			"was saved. Returns per-endpoint changes: fixed, regressed, still_failing, new, gone, slower, faster and " +
			"response shape changes, with request/response body diffs. Call it without `before` to list snapshots.",
		Annotations: readOnly("Diff snapshots"),
	}, t.diffSnapshots)
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_websocket_events",
		Description: "WebSocket traffic. Without id: the connections (URL, open/closed, message counts). With id: that " +
			"connection's newest messages (direction, time, text). Dev-server live-reload sockets are not recorded.",
		Annotations: readOnly("WebSocket messages"),
	}, t.websocketEvents)
}

type doctorIn struct {
	Since       string `json:"since,omitempty" jsonschema:"only traffic newer than this, e.g. 10m (default: everything captured)"`
	Host        string `json:"host,omitempty" jsonschema:"only requests to hosts containing this, e.g. localhost:8080"`
	MinSeverity string `json:"min_severity,omitempty" jsonschema:"error, warning or info (default info: everything)"`
}

func (t *tools) runDoctor(ctx context.Context, _ *sdk.CallToolRequest, in doctorIn) (*sdk.CallToolResult, any, error) {
	q := url.Values{}
	setIf(q, "since", in.Since)
	setIf(q, "host", in.Host)
	var rep doctor.Report
	if err := get(ctx, "/v1/doctor", q, &rep); err != nil {
		return failure(err)
	}
	min := map[string]int{"error": 0, "warning": 1, "info": 2}[strings.ToLower(in.MinSeverity)]
	if in.MinSeverity == "" {
		min = 2
	}
	rank := map[doctor.Severity]int{doctor.SevError: 0, doctor.SevWarning: 1, doctor.SevInfo: 2}
	kept := rep.Findings[:0]
	for _, f := range rep.Findings {
		if rank[f.Severity] <= min {
			kept = append(kept, f)
		}
	}
	rep.Findings = kept
	rep.RulesChecked = nil
	return result(map[string]any{"headline": doctor.Headline(rep), "report": rep})
}

type diffIn struct {
	Before string `json:"before,omitempty" jsonschema:"snapshot name saved earlier (empty: list snapshots)"`
	After  string `json:"after,omitempty" jsonschema:"another snapshot name, or empty for the traffic captured since 'before'"`
}

func (t *tools) diffSnapshots(ctx context.Context, _ *sdk.CallToolRequest, in diffIn) (*sdk.CallToolResult, any, error) {
	if strings.TrimSpace(in.Before) == "" {
		var res struct {
			Items []snapshot.Info `json:"items"`
		}
		if err := get(ctx, "/v1/snapshots", nil, &res); err != nil {
			return failure(err)
		}
		for i := range res.Items {
			res.Items[i].Path = ""
		}
		hint := "Pass one of these names as 'before'."
		if len(res.Items) == 0 {
			hint = "No snapshots yet. Ask the user to run `devpeek snapshot save before` while the bug happens, then change the code and repeat the steps."
		}
		return result(map[string]any{"snapshots": res.Items, "hint": hint})
	}
	q := url.Values{"before": {in.Before}}
	setIf(q, "after", in.After)
	var res snapdiff.Result
	if err := get(ctx, "/v1/diff", q, &res); err != nil {
		return failure(err)
	}
	return result(res)
}

type wsIn struct {
	ID        int    `json:"id,omitempty" jsonschema:"WebSocket connection request ID (empty: list connections)"`
	Limit     int    `json:"limit,omitempty" jsonschema:"newest messages to return (default 30, max 200)"`
	Direction string `json:"direction,omitempty" jsonschema:"sent or received (default both)"`
	Contains  string `json:"contains,omitempty" jsonschema:"only messages containing this text"`
}

func (t *tools) websocketEvents(ctx context.Context, _ *sdk.CallToolRequest, in wsIn) (*sdk.CallToolResult, any, error) {
	if in.ID <= 0 {
		var res api.ListResponse[api.RequestSummary]
		if err := get(ctx, "/v1/requests", url.Values{"type": {"websocket"}, "limit": {"50"}}, &res); err != nil {
			return failure(err)
		}
		return result(res)
	}
	d := strings.ToLower(strings.TrimSpace(in.Direction))
	if d != "" && d != "sent" && d != "received" {
		return failure(errors.New("direction must be sent or received"))
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 30
	}
	if limit > 200 {
		limit = 200
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}, "max_chars": {"2000"}}
	setIf(q, "direction", d)
	setIf(q, "q", in.Contains)
	var res api.FramesResponse
	if err := get(ctx, "/v1/requests/"+strconv.Itoa(in.ID)+"/frames", q, &res); err != nil {
		return failure(err)
	}
	return result(res)
}
