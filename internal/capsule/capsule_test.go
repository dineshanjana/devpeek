package capsule

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

var t0 = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

func sample() *Capsule {
	c := &Capsule{Tool: "devpeek test", Created: t0.Add(time.Minute), From: t0, To: t0.Add(time.Minute), Redacted: true}
	c.Actions = []model.Action{
		{ID: 2, TabID: "T", Time: t0.Add(5 * time.Second), Type: "click", Target: `button "Save profile"`},
		{ID: 1, TabID: "T", Time: t0.Add(2 * time.Second), Type: "change", Target: `field "Date of birth"`, Detail: "typed 10 characters"},
	}
	c.Requests = []Request{
		{Request: model.Request{ID: 7, TabID: "T", Method: "PATCH", Path: "/api/profile", URL: "http://x/api/profile", Status: 500, State: model.StateFinished,
			StartedAt:    t0.Add(5100 * time.Millisecond),
			RequestBody:  model.Body{State: model.BodyCaptured, Text: `{"dob":"10-12-1995"}`},
			ResponseBody: model.Body{State: model.BodyCaptured, Text: "</script><script>alert(1)</script> ```"}},
			SentBy: "src/Profile.tsx:58"},
		{Request: model.Request{ID: 3, TabID: "T", Method: "GET", Path: "/api/users", Status: 200, State: model.StateFinished, StartedAt: t0.Add(time.Second)}},
	}
	c.Console = []model.ConsoleEntry{{ID: 1, Time: t0.Add(6 * time.Second), Level: "error", Text: "TypeError: x is undefined, ask @someone"}}
	c.Logs = []json.RawMessage{json.RawMessage(`{"seq":4,"time":"2026-12-11T10:00:05.2Z","service":"api","level":"ERROR","message":"invalid date"}`),
		json.RawMessage(`{"seq":5,"time":"2026-12-11T10:00:05.3Z","service":"api","level":"INFO","message":"GET /x 200"}`)}
	c.Finish()
	return c
}

func TestFinishTimelineAndSummary(t *testing.T) {
	c := sample()
	if c.Format != FormatName || c.Version != FormatVersion {
		t.Fatalf("format fields not set: %q %d", c.Format, c.Version)
	}
	var kinds []string
	for _, e := range c.Timeline {
		kinds = append(kinds, e.Kind)
	}
	// INFO log lines stay out of the timeline.
	if got := strings.Join(kinds, ","); got != "request,action,action,request,log,console" {
		t.Errorf("timeline order = %s", got)
	}
	s := c.Summary
	if s.Requests != 2 || s.Failed != 1 || s.ConsoleErrors != 1 || s.BackendErrors != 1 || s.Actions != 2 {
		t.Errorf("summary = %+v", s)
	}
	want := `#7 PATCH /api/profile → 500 after clicked button "Save profile"`
	if len(s.Headline) != 1 || s.Headline[0] != want {
		t.Errorf("headline = %q, want %q", s.Headline, want)
	}
	steps := Steps(c, 0)
	if len(steps) != 5 { // 2 actions, failed request, error log, console error
		t.Errorf("steps = %d: %+v", len(steps), steps)
	}
}

func TestMarkdownNeutralisesContent(t *testing.T) {
	md := Markdown(sample(), "cap.json")
	for _, want := range []string{"## Bug capsule:", "**What failed**", "sent by: `src/Profile.tsx:58`", "````", "devpeek capsule view cap.json"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in\n%s", want, md)
		}
	}
	// Outside code blocks an @mention would notify a GitHub user.
	if strings.Contains(md, "@someone") || !strings.Contains(md, "@\u200bsomeone") {
		t.Error("an @mention in step text wasn't neutralised")
	}
}

func TestHTMLCannotBreakOut(t *testing.T) {
	page, err := HTML(sample())
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	if strings.Count(s, "</script>") != 2 {
		t.Errorf("captured </script> ended a script element early")
	}
	if strings.Contains(s, "http://") && !strings.Contains(s, `</script`) {
		t.Errorf("unexpected content")
	}
	for _, bad := range []string{"src=\"http", "href=\"http", "@import", "fetch("} {
		if strings.Contains(s, bad) {
			t.Errorf("viewer makes a network request (%s)", bad)
		}
	}
	if !strings.Contains(s, "Content-Security-Policy") || !strings.Contains(s, "default-src 'none'") {
		t.Error("viewer has no restrictive CSP")
	}
	if strings.Contains(s, "innerHTML") {
		t.Error("viewer must not use innerHTML with capsule data")
	}
	// The embedded JSON still decodes to the same capsule.
	i := strings.Index(s, `id="capsule">`) + len(`id="capsule">`)
	j := strings.Index(s[i:], "</script>")
	c, err := Decode(strings.NewReader(s[i : i+j]))
	if err != nil || c.Summary.Failed != 1 {
		t.Fatalf("embedded data: %v %+v", err, c)
	}
}

func TestLoadValidates(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	if err := Write(p, sample()); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil || len(c.Requests) != 2 {
		t.Fatalf("Load: %v", err)
	}
	for name, body := range map[string]string{
		"other.json": `{"hello":1}`,
		"newer.json": `{"format":"devpeek-capsule","version":99}`,
		"bad.json":   `{`,
	} {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600)
		if _, err := Load(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	var buf bytes.Buffer
	json.NewEncoder(&buf).Encode(sample())
	if _, err := Decode(&buf); err != nil {
		t.Error(err)
	}
}
