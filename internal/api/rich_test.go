package api

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/capture"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/moment"
)

type sizeBrowser struct {
	*momentBrowser
	sized int
}

func (b *sizeBrowser) ScreenSizes(context.Context, string) ([]moment.Image, error) {
	b.sized++
	var out []moment.Image
	for _, sz := range capture.ScreenSizesList {
		out = append(out, moment.Image{Label: sz.Label, Kind: moment.ImageSize, W: sz.W, H: sz.H, Data: []byte(sz.Label)})
	}
	return out, nil
}

// A drawn arrow and a three-step recording reach the agent as numbered
// marks with the element under each, and as a timeline of steps with the
// requests, errors, notes and screenshots between them.
func TestMomentWithDrawingRecordingAndSizes(t *testing.T) {
	s, mb := momentServer(t)
	sb := &sizeBrowser{momentBrowser: mb}
	s.Browser = sb
	now := time.Now()
	start, end := now.Add(-20*time.Second), now.Add(-2*time.Second)
	s.St.AddAction(model.Action{TabID: "T1", Time: start.Add(time.Second), Type: "navigate", Detail: "load /settings/profile"})
	s.St.AddAction(model.Action{TabID: "T1", Time: start.Add(5 * time.Second), Type: "change", Target: `input "Date of birth"`, Detail: "1995-12-10"})
	s.St.AddAction(model.Action{TabID: "T1", Time: start.Add(8 * time.Second), Type: "click", Target: `button "Save profile"`})
	s.St.AddAction(model.Action{TabID: "T1", Time: start.Add(9 * time.Second), Type: "click", Target: `button "Agent thing"`, By: "agent"})
	s.St.Add(model.Request{TabID: "T1", Method: "PATCH", URL: "http://localhost:8080/api/profile", Host: "localhost:8080",
		Path: "/api/profile", ResourceType: "fetch", State: model.StateFinished, Status: 500, StartedAt: start.Add(8500 * time.Millisecond), DurationMs: 41})
	rec := &moment.Recording{Start: start, End: end,
		Notes: []moment.RecNote{{Time: start.Add(6 * time.Second), Text: "now I press save, token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJlc2lnbmF0dXJl"}},
		Shots: []moment.RecShot{{Time: start, Image: []byte("s1")}, {Time: start.Add(9 * time.Second), Image: []byte("s2")}}}
	save := &moment.Element{Tag: "button", Text: "Save profile", Selector: "#save",
		Component: &moment.Component{Framework: "react", Name: "ProfileForm", File: "src/ProfileForm.tsx", Line: 58}}
	drawing := &moment.Drawing{Viewport: moment.Size{W: 1280, H: 720}, Image: []byte("drawn"),
		Marks: []moment.Mark{{N: 1, Kind: moment.MarkArrow, Points: []moment.Point{{X: 900, Y: 500}, {X: 610, Y: 322}}, Target: save}}}

	prev, err := s.PanelOpen(context.Background(), "T1", &moment.Attach{Drawing: drawing, Recording: rec})
	if err != nil {
		t.Fatal(err)
	}
	pv := prev.(panelPreview)
	if pv.Drawing == nil || pv.Drawing.Marks != 1 || !strings.Contains(pv.Drawing.Lines[0], `1 → <button> "Save profile" · src/ProfileForm.tsx:58`) {
		t.Errorf("preview drawing: %+v", pv.Drawing)
	}
	if pv.Recording == nil || !strings.HasPrefix(pv.Recording.Line, "3 steps · 0:18 · 2 screenshots · 1 note") {
		t.Errorf("preview recording: %+v", pv.Recording)
	}
	if !pv.Sizes {
		t.Error("screen sizes not offered")
	}

	out, err := s.PanelSend(context.Background(), "T1", capture.PanelSend{
		Note: "saving fails", Dest: moment.ToTerminal, Sizes: true, Attach: &moment.Attach{Drawing: drawing, Recording: rec},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := s.Moments.Get(out.(map[string]any)["id"].(string))
	if !ok {
		t.Fatal("moment not stored")
	}
	if b, _ := os.ReadFile(m.Screenshot); string(b) != "drawn" {
		t.Errorf("the screenshot isn't the drawing: %q", b)
	}
	if mb.shots != 0 {
		t.Error("a fresh screenshot was taken although the user drew on one")
	}
	if len(m.Images) != 5 || m.Images[0].Label != "Recording start" || m.Images[2].Label != "Phone" || m.Images[4].W != 1280 {
		t.Fatalf("images: %+v", m.Images)
	}
	md := moment.Markdown(m, time.Now())
	for _, want := range []string{
		"- **1** · arrow pointing at `<button> \"Save profile\"` in ProfileForm `src/ProfileForm.tsx:58`",
		"## Recording: what the user did, step by step (0:18)",
		"1. [0:01] navigated load /settings/profile",
		"2. [0:05] changed input \"Date of birth\" (1995-12-10)",
		"**user note:** \"now I press save, token",
		"3. [0:08] clicked button \"Save profile\"",
		"PATCH /api/profile → 500 in 41ms ✗ failed",
		"screenshot: image 2",
		"3. Phone (390×844)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	for _, unwanted := range []string{"Agent thing", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0", "## What the user did (oldest first)"} {
		if strings.Contains(md, unwanted) {
			t.Errorf("markdown has %q", unwanted)
		}
	}
	labels := strings.Join(s.momentLabels(&m), "|")
	for _, want := range []string{"drawing · 1 mark", "recording · 3 steps · 0:18", "phone, tablet, desktop"} {
		if !strings.Contains(labels, want) {
			t.Errorf("labels %q lack %q", labels, want)
		}
	}
}

// With screenshots turned off, marks and steps still go, the images don't.
func TestRichMomentWithoutScreenshots(t *testing.T) {
	s, mb := momentServer(t)
	s.Browser = &sizeBrowser{momentBrowser: mb}
	s.Cfg.Agent.Screenshots = "never"
	drawing := &moment.Drawing{Image: []byte("drawn"), Marks: []moment.Mark{{N: 1, Kind: moment.MarkBox, Points: []moment.Point{{X: 1, Y: 1}, {X: 9, Y: 9}}}}}
	rec := &moment.Recording{Start: time.Now().Add(-5 * time.Second), End: time.Now(), Shots: []moment.RecShot{{Time: time.Now(), Image: []byte("s")}}}
	out, err := s.PanelSend(context.Background(), "T1", capture.PanelSend{Dest: moment.ToTerminal, Sizes: true, Attach: &moment.Attach{Drawing: drawing, Recording: rec}})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := s.Moments.Get(out.(map[string]any)["id"].(string))
	if m.Screenshot != "" || len(m.Images) != 0 || len(m.Marks) != 1 || m.Recording == nil {
		t.Errorf("screenshot %q, %d images, %d marks, recording %v", m.Screenshot, len(m.Images), len(m.Marks), m.Recording != nil)
	}
}
