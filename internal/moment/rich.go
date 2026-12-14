package moment

import (
	"fmt"
	"strings"
	"time"
)

// Attach is what the user attached in the panel besides the note: the
// element they pointed at, a drawing and a "watch me" recording.
type Attach struct {
	Element   *Element
	Drawing   *Drawing
	Recording *Recording
}

// El returns the picked element, or nil.
func (a *Attach) El() *Element {
	if a == nil {
		return nil
	}
	return a.Element
}

// Draw returns the drawing, or nil.
func (a *Attach) Draw() *Drawing {
	if a == nil {
		return nil
	}
	return a.Drawing
}

// Rec returns the finished recording, or nil.
func (a *Attach) Rec() *Recording {
	if a == nil {
		return nil
	}
	return a.Recording
}

// Point is a position in CSS pixels, relative to the viewport.
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Kinds of marks.
const (
	MarkArrow = "arrow"
	MarkBox   = "box"
	MarkPen   = "pen"
)

// Mark is a shape the user drew over the page. Arrows have two points
// (tail, head), boxes two corners, freehand marks up to a few hundred points.
type Mark struct {
	N      int      `json:"n"`
	Kind   string   `json:"kind"`
	Points []Point  `json:"points"`
	Target *Element `json:"target,omitempty"` // the element at Anchor()
}

// Anchor is where a mark points: an arrow's head, otherwise the centre of
// the shape.
func (k Mark) Anchor() Point {
	if len(k.Points) == 0 {
		return Point{}
	}
	if k.Kind == MarkArrow {
		return k.Points[len(k.Points)-1]
	}
	minX, minY, maxX, maxY := k.Points[0].X, k.Points[0].Y, k.Points[0].X, k.Points[0].Y
	for _, p := range k.Points[1:] {
		minX, maxX = min(minX, p.X), max(maxX, p.X)
		minY, maxY = min(minY, p.Y), max(maxY, p.Y)
	}
	return Point{(minX + maxX) / 2, (minY + maxY) / 2}
}

// Drawing is a screenshot with the user's marks drawn in.
type Drawing struct {
	Time     time.Time
	Viewport Size
	Marks    []Mark
	Image    []byte // JPEG
}

// Recording is a finished "watch me" recording, before it becomes part of
// a moment. Its steps come from the recorded actions, requests and console.
type Recording struct {
	Start time.Time
	End   time.Time
	Notes []RecNote
	Shots []RecShot
}

// RecNote is a note the user typed while recording.
type RecNote struct {
	Time time.Time
	Text string
}

// RecShot is a screenshot taken while recording, after a step.
type RecShot struct {
	Time  time.Time
	Image []byte // JPEG
}

// Recorded is a recording inside a moment: a timeline.
type Recorded struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Steps []Step    `json:"steps"`
}

// Kinds of timeline entries.
const (
	StepAction  = "action"
	StepNote    = "note"
	StepRequest = "request"
	StepConsole = "console"
	StepShot    = "screenshot"
)

// Step is one entry of a recording's timeline.
type Step struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Text    string    `json:"text"`
	Failed  bool      `json:"failed,omitempty"`
	Request uint64    `json:"request,omitempty"`
	Image   int       `json:"image,omitempty"` // 1-based index into Moment.Images
}

// Image is an extra screenshot of a moment: a recording step or a screen
// size. The main screenshot stays in Moment.Screenshot.
type Image struct {
	Label string `json:"label"`
	Kind  string `json:"kind"` // step, size
	W     int    `json:"w,omitempty"`
	H     int    `json:"h,omitempty"`
	File  string `json:"file,omitempty"`
	Data  []byte `json:"-"` // until the store writes it
}

// Kinds of extra images.
const (
	ImageStep = "step"
	ImageSize = "size"
)

// markdownMarks describes the marks drawn on the screenshot.
func markdownMarks(b *strings.Builder, marks []Mark) {
	if len(marks) == 0 {
		return
	}
	b.WriteString("\n## What the user drew on the screenshot\n")
	fmt.Fprintf(b, "The screenshot has %d numbered red %s the user drew. Read them together with the note.\n", len(marks), plural(len(marks), "mark", "marks"))
	for _, k := range marks {
		what := map[string]string{MarkArrow: "arrow pointing at", MarkBox: "box around", MarkPen: "freehand mark around"}[k.Kind]
		if what == "" {
			what = "mark at"
		}
		a := k.Anchor()
		line := fmt.Sprintf("- **%d** · %s ", k.N, what)
		if e := k.Target; e != nil {
			line += code(elementLabel(e, 80))
			if c := e.Component; c != nil {
				if c.Name != "" {
					line += " in " + c.Name
				}
				if loc := c.Location(); loc != "" {
					line += " " + code(loc)
				}
			}
			if e.Selector != "" {
				line += " · selector " + code(e.Selector)
			}
		} else {
			line += "nothing Devpeek could identify"
		}
		line += fmt.Sprintf(" · at (%.0f, %.0f)", a.X, a.Y)
		b.WriteString(line + "\n")
	}
}

// markdownRecording writes the "watch me" timeline: numbered steps, with
// requests, console errors, notes and screenshots under the step they
// followed.
func markdownRecording(b *strings.Builder, r *Recorded) {
	if r == nil {
		return
	}
	dur := r.End.Sub(r.Start)
	fmt.Fprintf(b, "\n## Recording: what the user did, step by step (%s)\n", offset(dur))
	b.WriteString("The user recorded this with \"Watch me\". Times are from the start of the recording. Notes are the user's own words.\n")
	n := 0
	for _, s := range r.Steps {
		at := "[" + offset(s.Time.Sub(r.Start)) + "]"
		switch s.Kind {
		case StepAction:
			n++
			fmt.Fprintf(b, "%d. %s %s\n", n, at, clip(oneLine(s.Text), 180))
			continue
		}
		indent := "   - "
		if n == 0 {
			indent = "- "
		}
		switch s.Kind {
		case StepNote:
			fmt.Fprintf(b, "%s%s **user note:** %s\n", indent, at, quote(s.Text, 300))
		case StepRequest:
			line := s.Text
			if s.Failed {
				line += " ✗ failed"
			}
			fmt.Fprintf(b, "%s%s request %s\n", indent, at, clip(oneLine(line), 200))
		case StepConsole:
			fmt.Fprintf(b, "%s%s console error %s\n", indent, at, code(clip(oneLine(s.Text), 200)))
		case StepShot:
			fmt.Fprintf(b, "%s%s screenshot: image %d\n", indent, at, s.Image)
		default:
			fmt.Fprintf(b, "%s%s %s\n", indent, at, clip(oneLine(s.Text), 200))
		}
	}
	if n == 0 {
		b.WriteString("(No clicks or typing were recorded.)\n")
	}
}

// markdownImages lists the extra screenshots in the order an agent gets them.
func markdownImages(b *strings.Builder, m Moment) {
	if len(m.Images) == 0 {
		return
	}
	b.WriteString("\n## More screenshots\n")
	if m.Screenshot != "" {
		b.WriteString("After the main screenshot, these images follow in this order:\n")
	} else {
		b.WriteString("These images follow in this order:\n")
	}
	for i, im := range m.Images {
		line := fmt.Sprintf("%d. %s", i+1, im.Label)
		if im.W > 0 {
			line += fmt.Sprintf(" (%d×%d)", im.W, im.H)
		}
		if im.File != "" {
			line += " — " + im.File
		}
		b.WriteString(line + "\n")
	}
}

func elementLabel(e *Element, n int) string {
	label := "<" + e.Tag
	if e.ID != "" {
		label += "#" + e.ID
	} else if len(e.Classes) > 0 {
		label += "." + strings.Join(e.Classes[:min(2, len(e.Classes))], ".")
	}
	label += ">"
	if e.Text != "" {
		label += " " + quote(e.Text, n)
	}
	return label
}

// offset formats a duration as m:ss.
func offset(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	s := int(d.Round(time.Second) / time.Second)
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
