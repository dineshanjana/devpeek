package capture

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/moment"
)

func TestParseMarks(t *testing.T) {
	marks, vp, err := parseMarks(json.RawMessage(`{"vw":800,"vh":600,"marks":[
		{"kind":"arrow","points":[{"x":10,"y":10},{"x":50,"y":40},{"x":900,"y":-5}]},
		{"kind":"box","points":[{"x":100,"y":100},{"x":200,"y":150}]},
		{"kind":"pen","points":[{"x":5,"y":5}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if vp != (moment.Size{W: 800, H: 600}) || len(marks) != 3 {
		t.Fatalf("vp %v, %d marks", vp, len(marks))
	}
	// An arrow keeps its tail and head, clamped to the viewport.
	if a := marks[0]; a.N != 1 || len(a.Points) != 2 || a.Points[1] != (moment.Point{X: 800, Y: 0}) {
		t.Errorf("arrow: %+v", a)
	}
	if marks[2].N != 3 || marks[2].Kind != moment.MarkPen {
		t.Errorf("pen: %+v", marks[2])
	}
	for _, bad := range []string{
		`{"vw":800,"vh":600,"marks":[]}`,
		`{"vw":10,"vh":600,"marks":[{"kind":"pen","points":[{"x":1,"y":1}]}]}`,
		`{"vw":800,"vh":600,"marks":[{"kind":"circle","points":[{"x":1,"y":1},{"x":2,"y":2}]}]}`,
		`{"vw":800,"vh":600,"marks":[{"kind":"arrow","points":[{"x":1,"y":1}]}]}`,
		`{"vw":800,"vh":600,"marks":[` + strings.Repeat(`{"kind":"pen","points":[{"x":1,"y":1}]},`, 12) + `{"kind":"pen","points":[{"x":1,"y":1}]}]}`,
		`not json`,
	} {
		if _, _, err := parseMarks(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// A recording runs across page loads, counts only the user's steps, and is
// attached once it is finished, then dropped after sending.
func TestRecordingLifecycle(t *testing.T) {
	m := panelManager(&countingHandler{}, Options{})
	ctx := context.Background()
	op := func(name string, args string) RecStatus {
		t.Helper()
		out, err := m.panelOp(ctx, "S1", "TX", panelCallMsg{ID: 1, Op: "record." + name, Args: json.RawMessage(args)})
		if err != nil {
			t.Fatalf("record.%s: %v", name, err)
		}
		return out.(RecStatus)
	}
	if st := op("state", ""); st.Active || st.Done {
		t.Fatalf("idle state: %+v", st)
	}
	op("start", "")
	if _, err := m.panelOp(ctx, "S1", "TX", panelCallMsg{ID: 1, Op: "record.start"}); err == nil {
		t.Error("a second recording started in the same tab")
	}
	m.recStep("TX")
	m.recStep("TX")
	m.recStep("OTHER") // another tab isn't recording
	op("note", `{"text":"  should save  "}`)
	if _, err := m.panelOp(ctx, "S1", "TX", panelCallMsg{ID: 1, Op: "record.note", Args: json.RawMessage(`{"text":"  "}`)}); err == nil {
		t.Error("empty note accepted")
	}
	if att := m.attachments("TX"); att.Recording != nil {
		t.Error("a running recording is attached")
	}
	st := op("state", "")
	if !st.Active || st.Steps != 2 || st.Notes != 1 {
		t.Fatalf("running: %+v", st)
	}
	st = op("stop", "")
	if !st.Done || st.Steps != 2 {
		t.Fatalf("stopped: %+v", st)
	}
	m.recStep("TX") // after stopping: not counted
	att := m.attachments("TX")
	if att.Recording == nil || len(att.Recording.Notes) != 1 || att.Recording.Notes[0].Text != "should save" || att.Recording.End.IsZero() {
		t.Fatalf("finished recording: %+v", att.Recording)
	}
	if _, err := m.panelOp(ctx, "S1", "TX", panelCallMsg{ID: 1, Op: "send"}); err != nil {
		t.Fatal(err)
	}
	if st := op("state", ""); st.Active || st.Done {
		t.Errorf("recording kept after sending: %+v", st)
	}

	// Cancel drops a running recording.
	op("start", "")
	op("cancel", "")
	if st := op("state", ""); st.Active {
		t.Error("cancel didn't stop the recording")
	}
}

func TestSendClearsDrawing(t *testing.T) {
	m := panelManager(&countingHandler{}, Options{})
	m.panel.drawing["T1"] = &moment.Drawing{Marks: []moment.Mark{{N: 1, Kind: moment.MarkPen}}}
	if att := m.attachments("T1"); att.Drawing == nil {
		t.Fatal("drawing not attached")
	}
	if _, err := m.panelOp(context.Background(), "S1", "T1", panelCallMsg{ID: 1, Op: "agent.send"}); err != nil {
		t.Fatal(err)
	}
	if m.panel.drawing["T1"] != nil {
		t.Error("drawing kept after the message went")
	}
}

// Every panel element that could cover the page is hidden for screenshots,
// including the drawing layer and the recording bar.
func TestPanelHidesNewLayersForScreenshots(t *testing.T) {
	b, err := os.ReadFile("panel.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	if !strings.Contains(js, "const hideable = [dock, tip, pickbar, panel, ctlbar, drawLayer, drawbar, recbar];") {
		t.Error("screenshots don't hide every panel layer")
	}
	// The draw layer must keep the page from scrolling under the marks.
	if !strings.Contains(js, `drawLayer.addEventListener("wheel", (e) => e.preventDefault(), { passive: false });`) {
		t.Error("the draw layer lets the page scroll")
	}
}
