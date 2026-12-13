package mcp

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/capsule"
	"github.com/dineshanjana/devpeek/internal/client"
	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/history"
	"github.com/dineshanjana/devpeek/internal/model"
)

// registerShareTools adds the capsule, user-action and history tools:
// get_capsule, get_user_actions, list_sessions and search_history.
func (t *tools) registerShareTools(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_capsule",
		Description: "A bug capsule: what the user did (clicks, field edits without values, submits, navigations), the " +
			"failed requests with bodies and the code that sent them, console errors and backend errors, merged into one " +
			"timeline. Pass `path` to read a capsule file the user shared (devpeek-capsule-*.json), or nothing to build " +
			"one from the last few minutes of the live recording. Start here when the user says something like \"it " +
			"just broke\" or shares a capsule.",
		Annotations: readOnly("Bug capsule"),
	}, t.getCapsule)
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_user_actions",
		Description: "What the user just did in the recorded browser: clicks (with the button or link text and a CSS " +
			"selector), field edits (never the typed values), form submits, Enter/Escape and navigations. Use it to " +
			"understand the steps that led to a request, or to write reproduction steps and end-to-end tests.",
		Annotations: readOnly("User actions"),
	}, t.getActions)
	sdk.AddTool(s, &sdk.Tool{
		Name: "list_sessions",
		Description: "Saved history sessions (traffic kept across Devpeek restarts, when the user turned history on): " +
			"ID, name, time, request and error counts and hosts. Use search_history to look inside them.",
		Annotations: readOnly("History sessions"),
	}, t.listSessions)
	sdk.AddTool(s, &sdk.Tool{
		Name: "search_history",
		Description: "Search saved sessions for requests by URL or body text, method and status, e.g. \"when did " +
			"/api/orders last return 500?\" or \"which session had 'invalid date'\". Pass `session` and `request_id` " +
			"for one request in full. Works when Devpeek isn't running.",
		Annotations: readOnly("Search history"),
	}, t.searchHistory)
}

type capsuleIn struct {
	Path  string `json:"path,omitempty" jsonschema:"a capsule file the user shared (.json); omit to use the live recording"`
	Last  string `json:"last,omitempty" jsonschema:"live recording: how far back, e.g. 2m (default) or 10m"`
	Steps int    `json:"steps,omitempty" jsonschema:"at most this many timeline steps (default 60)"`
}

func (t *tools) getCapsule(ctx context.Context, _ *sdk.CallToolRequest, in capsuleIn) (*sdk.CallToolResult, any, error) {
	var c *capsule.Capsule
	source := ""
	if in.Path != "" {
		if !strings.EqualFold(filepath.Ext(in.Path), ".json") {
			return failure(errors.New("path must be a capsule .json file (devpeek-capsule-*.json)"))
		}
		loaded, err := capsule.Load(in.Path)
		if err != nil {
			return failure(err)
		}
		c, source = loaded, "file "+in.Path
	} else {
		cl, err := client.New()
		if err != nil {
			return failure(err)
		}
		last := in.Last
		if last == "" {
			last = "2m"
		}
		if _, err := time.ParseDuration(last); err != nil {
			return failure(errors.New("last must be a duration such as 2m or 10m"))
		}
		var live capsule.Capsule
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		// No screenshots: an agent can't use the image bytes here, and they'd
		// fill its context.
		if err := cl.Post(cctx, "/v1/capsule", api.CapsuleRequest{Since: last}, &live); err != nil {
			return failure(err)
		}
		c, source = &live, "live recording, last "+last
	}
	if !c.Redacted {
		return failure(errors.New("this capsule was made with --reveal and contains real secrets; Devpeek doesn't return it over MCP. Ask the user for a redacted capsule (devpeek capsule, without --reveal)"))
	}
	steps := in.Steps
	if steps <= 0 || steps > 300 {
		steps = 60
	}
	var failed []map[string]any
	for _, r := range c.Requests {
		q := r.Request
		if !q.IsError() || q.IsCanceled() {
			continue
		}
		if len(failed) >= t.maxItems || len(failed) >= 10 {
			break
		}
		item := map[string]any{
			"id": q.ID, "method": q.Method, "url": q.URL, "status": q.Status, "state": q.State,
			"request_body": clipBody(q.RequestBody.Text, t.maxBody), "response_body": clipBody(q.ResponseBody.Text, t.maxBody),
		}
		if q.Failure != nil {
			item["failure"] = q.Failure
		}
		for k, v := range map[string]string{"sent_by": r.SentBy, "called_from": r.CalledFrom, "server_action": r.ServerAction} {
			if v != "" {
				item[k] = v
			}
		}
		if len(r.Backend) > 0 {
			item["backend"] = r.Backend
		}
		failed = append(failed, item)
	}
	var consoleErrs []model.ConsoleEntry
	for _, e := range c.Console {
		if e.Level == "error" && len(consoleErrs) < 20 {
			if len(e.Stack) > 5 {
				e.Stack = e.Stack[:5]
			}
			consoleErrs = append(consoleErrs, e)
		}
	}
	var shots []map[string]any
	for _, s := range c.Screenshots {
		shots = append(shots, map[string]any{"time": s.Time, "reason": s.Reason, "url": s.URL})
	}
	return result(map[string]any{
		"source": source, "title": c.Title, "user_note": c.Note, "from": c.From, "to": c.To,
		"environment": c.Environment, "summary": c.Summary,
		"steps":           nonNilAny(capsule.Steps(c, steps)),
		"failed_requests": nonNilAny(failed),
		"console_errors":  nonNilAny(consoleErrs),
		"screenshots":     nonNilAny(shots),
		"hint":            "Use get_request_details <id> (live) for any request in full. Screenshots are only viewable by the user: devpeek capsule view <file>.",
		"redacted":        c.Redacted, "untrusted_content": true,
	})
}

func clipBody(s string, n int) string {
	if n <= 0 {
		n = 4000
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "… (truncated)"
	}
	return s
}

func nonNilAny[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

type actionsIn struct {
	Since string `json:"since,omitempty" jsonschema:"how far back, e.g. 2m (default 10m)"`
	Tab   string `json:"tab,omitempty" jsonschema:"only this tab"`
}

func (t *tools) getActions(ctx context.Context, _ *sdk.CallToolRequest, in actionsIn) (*sdk.CallToolResult, any, error) {
	if in.Since == "" {
		in.Since = "10m"
	}
	q := url.Values{"since": {in.Since}, "limit": {strconv.Itoa(max(t.maxItems, 50))}}
	setIf(q, "tab", in.Tab)
	var res api.ListResponse[model.Action]
	if err := get(ctx, "/v1/actions", q, &res); err != nil {
		return failure(err)
	}
	lines := make([]map[string]any, 0, len(res.Items))
	for _, a := range res.Items {
		lines = append(lines, map[string]any{"time": a.Time, "tab": a.TabID, "text": capsule.ActionText(a), "type": a.Type, "selector": a.Selector, "url": a.URL})
	}
	return result(map[string]any{"actions": lines, "note": "Typed values are never recorded.", "redacted": res.Redacted, "untrusted_content": true})
}

func (t *tools) listSessions(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
	all, err := history.List(config.HistoryDir())
	if err != nil {
		return failure(err)
	}
	if len(all) == 0 {
		cfg, _ := config.Load()
		if !cfg.History.Enabled {
			return failure(errors.New("history is off, so nothing is saved across restarts. The user can turn it on with `history: {enabled: true}` in ~/.devpeek/config.yaml"))
		}
	}
	if len(all) > t.maxItems {
		all = all[:t.maxItems]
	}
	return result(map[string]any{"sessions": nonNilAny(all)})
}

type historyIn struct {
	Text      string `json:"text,omitempty" jsonschema:"URL or body text to find (case-insensitive)"`
	Method    string `json:"method,omitempty"`
	Status    string `json:"status,omitempty" jsonschema:"500, 5xx, 4xx, failed or error"`
	Session   string `json:"session,omitempty" jsonschema:"one session: ID, name or last"`
	RequestID uint64 `json:"request_id,omitempty" jsonschema:"with session: return this request in full"`
}

func (t *tools) searchHistory(ctx context.Context, _ *sdk.CallToolRequest, in historyIn) (*sdk.CallToolResult, any, error) {
	dir := config.HistoryDir()
	if in.RequestID != 0 {
		if in.Session == "" {
			return failure(errors.New("request_id needs session (request IDs restart in every session)"))
		}
		s, err := history.Resolve(dir, in.Session)
		if err != nil {
			return failure(err)
		}
		reqs, err := history.Requests(dir, s.ID)
		if err != nil {
			return failure(err)
		}
		for _, q := range reqs {
			if q.ID == in.RequestID {
				q.RequestBody.Text = clipBody(q.RequestBody.Text, t.maxBody)
				q.ResponseBody.Text = clipBody(q.ResponseBody.Text, t.maxBody)
				return result(map[string]any{"session": s, "request": q, "redacted": true, "untrusted_content": true})
			}
		}
		return failure(errors.New("that request isn't in the session"))
	}
	if in.Text == "" && in.Method == "" && in.Status == "" {
		return failure(errors.New("give text, method or status"))
	}
	hits, err := history.Search(dir, history.SearchOptions{Text: in.Text, Method: in.Method, Status: in.Status, Session: in.Session, Limit: t.maxItems})
	if err != nil {
		return failure(err)
	}
	out := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		q := h.Request
		row := map[string]any{"session": h.Session.ID, "id": q.ID, "time": q.StartedAt, "method": q.Method, "url": q.URL, "status": q.Status, "state": q.State}
		if h.Session.Name != "" {
			row["session_name"] = h.Session.Name
		}
		if h.Where != "" {
			row["matched_in"] = h.Where
		}
		out = append(out, row)
	}
	return result(map[string]any{"hits": out, "hint": "search_history with session and request_id returns one request in full.", "redacted": true, "untrusted_content": true})
}
