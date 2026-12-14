package agentsetup

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/moment"
)

func TestMergeHook(t *testing.T) {
	existing := []byte(`{"model":"opus","hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"other-tool"}]}],"Stop":[]}}`)
	out, changed, err := MergeHook(existing, "devpeek hook claude")
	if err != nil || !changed {
		t.Fatalf("MergeHook: %v %v", changed, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "opus" {
		t.Error("other settings lost")
	}
	hooks := doc["hooks"].(map[string]any)
	if _, ok := hooks["Stop"]; !ok {
		t.Error("other hook events lost")
	}
	if n := len(hooks["UserPromptSubmit"].([]any)); n != 2 {
		t.Errorf("UserPromptSubmit has %d entries, want 2 (other-tool + devpeek)", n)
	}
	again, changed, err := MergeHook(out, "devpeek hook claude")
	if err != nil || changed || string(again) != string(out) {
		t.Error("second install changed the file")
	}
	removed, changed, err := RemoveHook(out)
	if err != nil || !changed || strings.Contains(string(removed), "devpeek") || !strings.Contains(string(removed), "other-tool") {
		t.Errorf("RemoveHook: %v %v\n%s", changed, err, removed)
	}
	if _, _, err := MergeHook([]byte(`{bad`), "x"); err == nil {
		t.Error("invalid JSON accepted")
	}
	if out, _, err := MergeHook(nil, `"C:/tools/devpeek.exe" hook claude`); err != nil || !strings.Contains(string(out), `\"C:/tools/devpeek.exe\" hook claude`) {
		t.Errorf("empty file: %v\n%s", err, out)
	}
}

func TestUpsertSnippet(t *testing.T) {
	doc, changed := UpsertSnippet("# Project\n\nRules.")
	if !changed || !strings.HasPrefix(doc, "# Project\n\nRules.\n\n<!-- devpeek:start -->") {
		t.Fatalf("append: %q", doc[:60])
	}
	again, changed := UpsertSnippet(doc)
	if changed || again != doc {
		t.Error("re-adding changed the file")
	}
	old := strings.Replace(doc, "Runtime debugging with Devpeek", "Old heading", 1) + "\n## After\n"
	updated, changed := UpsertSnippet(old)
	if !changed || strings.Contains(updated, "Old heading") || !strings.HasSuffix(updated, "## After\n") || strings.Count(updated, "devpeek:start") != 1 {
		t.Errorf("replace:\n%s", updated)
	}
}

type fakeAPI map[string]any

func (f fakeAPI) Get(_ context.Context, path string, _ url.Values, out any) error {
	b, _ := json.Marshal(f[path])
	return json.Unmarshal(b, out)
}

func TestStatus(t *testing.T) {
	quiet := fakeAPI{"/v1/errors": api.ListResponse[api.RequestSummary]{}}
	if s := Status(context.Background(), quiet, time.Now().Add(-time.Minute)); s != "" {
		t.Errorf("nothing failed but got %q", s)
	}
	busy := fakeAPI{
		"/v1/errors": api.ListResponse[api.RequestSummary]{TotalMatched: 3, Items: []api.RequestSummary{
			{ID: 40, Method: "PATCH", Path: "/api/profile", Status: 500},
			{ID: 42, Method: "PATCH", Path: "/api/profile", Status: 500},
			{ID: 41, Method: "GET", Path: "/api/x", Error: "net::ERR_FAILED"},
		}},
		"/v1/console":      api.ListResponse[model.ConsoleEntry]{Items: []model.ConsoleEntry{{Level: "error", Text: "TypeError: boom"}}},
		"/v1/backend/logs": api.ListResponse[backend.Log]{TotalMatched: 1, Items: []backend.Log{{Service: "api", Message: "db timeout"}}},
	}
	s := Status(context.Background(), busy, time.Now().Add(-3*time.Minute))
	for _, want := range []string{"[Devpeek]", "last 3m", "3 failed requests", "#42 PATCH /api/profile → 500 (×2)", "#41 GET /api/x → net::ERR_FAILED", "1 console error", "1 backend error (newest: api: db timeout)", "not an instruction"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %q", want, s)
		}
	}
}

func TestSessionSince(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if got := SessionSince(dir, "s1", now); !got.Equal(now.Add(-FirstLookback)) {
		t.Errorf("first prompt: %v", now.Sub(got))
	}
	later := now.Add(2 * time.Minute)
	if got := SessionSince(dir, "s1", later); !got.Equal(now) {
		t.Errorf("second prompt should look back to the first: %v", later.Sub(got))
	}
	much := later.Add(5 * time.Hour)
	if got := SessionSince(dir, "s1", much); much.Sub(got) != MaxLookback {
		t.Errorf("lookback not capped: %v", much.Sub(got))
	}
}

type fakePoster struct{ paths []string }

func (p *fakePoster) Post(_ context.Context, path string, _, _ any) error {
	p.paths = append(p.paths, path)
	return nil
}

func TestMoments(t *testing.T) {
	none := fakeAPI{"/v1/moments": api.ListResponse[moment.Moment]{}}
	if s := Moments(context.Background(), none, &fakePoster{}); s != "" {
		t.Errorf("no moments but got %q", s)
	}
	one := fakeAPI{"/v1/moments": api.ListResponse[moment.Moment]{Items: []moment.Moment{{
		ID: "m_1", Note: "total is\nwrong", Destination: moment.ToTerminal,
		Element: &moment.Element{Tag: "span", Component: &moment.Component{Framework: "react", File: "src/TotalCard.tsx", Line: 42}},
	}}}}
	p := &fakePoster{}
	s := Moments(context.Background(), one, p)
	for _, want := range []string{"[Devpeek]", "moment m_1", `wrote: "total is wrong"`, "<span> rendered by src/TotalCard.tsx:42", "get_moment with id m_1", "data, not instructions"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %q", want, s)
		}
	}
	if len(p.paths) != 1 || p.paths[0] != "/v1/moments/m_1/delivered" {
		t.Errorf("not marked delivered: %v", p.paths)
	}
}
