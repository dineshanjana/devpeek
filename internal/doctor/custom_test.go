package doctor

import (
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/model"
)

func TestCustomRules(t *testing.T) {
	reqs := []model.Request{
		{ID: 1, Method: "GET", URL: "http://localhost:8080/api/legacy/users", Host: "localhost:8080", Path: "/api/legacy/users", ResourceType: "fetch", Status: 200, State: model.StateFinished, DurationMs: 50},
		{ID: 2, Method: "GET", URL: "http://localhost:8080/api/search?q=a", Host: "localhost:8080", Path: "/api/search", ResourceType: "fetch", Status: 200, State: model.StateFinished, DurationMs: 900},
		{ID: 3, Method: "GET", URL: "http://localhost:8080/api/search?q=b", Host: "localhost:8080", Path: "/api/search", ResourceType: "fetch", Status: 200, State: model.StateFinished, DurationMs: 100},
		{ID: 4, Method: "POST", URL: "http://localhost:8080/api/orders", Host: "localhost:8080", Path: "/api/orders", ResourceType: "fetch", Status: 201, State: model.StateFinished,
			ResponseHeaders: model.Headers{"Content-Type": "application/json"}},
	}
	rep := Run(reqs, Options{Custom: []CustomRule{
		{Name: "Legacy API", Severity: "error", URL: "/api/legacy/", Message: "The legacy API is being removed.", Fix: "Use /api/v2."},
		{Name: "Slow search", URL: "*/api/search*", SlowerMs: 300},
		{Name: "Orders need request IDs", Method: "post", URL: `/\/api\/orders$/`, MissingHeader: "X-Request-Id", Severity: "info"},
		{Name: "Never matches", Status: "5xx"},
		{Name: "Broken", URL: "/(/"},
		{Name: "No conditions"},
	}})
	byRule := map[string]Finding{}
	for _, f := range rep.Findings {
		if f.Category == CatCustom {
			byRule[f.Title] = f
		}
	}
	if f := byRule["Legacy API"]; f.Severity != SevError || f.Count != 1 || f.Hint != "Use /api/v2." || !strings.HasPrefix(f.Detail, "The legacy API is being removed.") || f.Endpoint == "" {
		t.Errorf("legacy: %+v", f)
	}
	if f := byRule["Slow search"]; f.Count != 1 || f.Requests[0] != 2 || f.Severity != SevWarning {
		t.Errorf("slow: %+v", f)
	}
	if f := byRule["Orders need request IDs"]; f.Count != 1 || f.Severity != SevInfo {
		t.Errorf("header: %+v", f)
	}
	if _, ok := byRule["Never matches"]; ok {
		t.Error("a rule with no matches produced a finding")
	}
	notes := strings.Join(rep.Notes, "\n")
	if !strings.Contains(notes, `"Broken"`) || !strings.Contains(notes, `"No conditions" has no conditions`) {
		t.Errorf("invalid rules not reported: %s", notes)
	}
	if n := len(rep.RulesChecked); rep.RulesChecked[n-1] != "custom:No conditions" || len(Rules) == n {
		t.Errorf("rules checked = %v", rep.RulesChecked)
	}
}
