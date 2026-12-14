package moment

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"strings"
	"testing"
	"time"
)

func greyJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func isRed(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r>>8 > 180 && g>>8 < 130 && b>>8 < 130
}

func TestAnnotateDrawsMarksScaled(t *testing.T) {
	// A 2× screenshot of a 300×200 viewport.
	shot := greyJPEG(t, 600, 400)
	marks := []Mark{
		{N: 1, Kind: MarkArrow, Points: []Point{{20, 150}, {220, 150}}},
		{N: 2, Kind: MarkBox, Points: []Point{{40, 20}, {140, 80}}},
		{N: 12, Kind: MarkPen, Points: []Point{{250, 20}, {260, 40}, {280, 60}}},
	}
	out, err := Annotate(shot, Size{W: 300, H: 200}, marks)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 600 {
		t.Fatalf("size changed: %v", img.Bounds())
	}
	for _, p := range []image.Point{
		{240, 300}, // the arrow's shaft, in image pixels (×2)
		{434, 300}, // inside the head, near the tip at x=440
		{180, 40},  // the box's top edge
		{280, 100}, // its right edge
		{540, 100}, // the freehand stroke
	} {
		if !isRed(img.At(p.X, p.Y)) {
			t.Errorf("pixel %v isn't red: %v", p, img.At(p.X, p.Y))
		}
	}
	for _, p := range []image.Point{{180, 100}, {100, 380}, {590, 390}} {
		if isRed(img.At(p.X, p.Y)) {
			t.Errorf("pixel %v shouldn't be painted", p)
		}
	}
	// The badge of mark 2 sits at the box's top left corner, with a white
	// digit in a red disc.
	whiteInBadge := false
	for y := 20; y < 52; y++ {
		for x := 52; x < 84; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r>>8 > 235 && g>>8 > 235 && b>>8 > 235 {
				whiteInBadge = true
			}
		}
	}
	if !whiteInBadge {
		t.Error("no white digit or edge in the badge")
	}
	if _, err := Annotate([]byte("not a jpeg"), Size{W: 300}, marks); err == nil {
		t.Error("invalid image accepted")
	}
}

func TestMarkAnchor(t *testing.T) {
	a := Mark{Kind: MarkArrow, Points: []Point{{0, 0}, {50, 60}}}
	if p := a.Anchor(); p != (Point{50, 60}) {
		t.Errorf("arrow anchor %v", p)
	}
	b := Mark{Kind: MarkPen, Points: []Point{{10, 10}, {30, 50}, {20, 30}}}
	if p := b.Anchor(); p != (Point{20, 30}) {
		t.Errorf("pen anchor %v", p)
	}
}

func TestMarkdownMarksRecordingImages(t *testing.T) {
	start := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m := Moment{
		ID: "m_1", Time: start.Add(30 * time.Second), Source: "panel", URL: "http://localhost:5173/profile",
		Note: "the save fails after this", Screenshot: "C:/m/m_1.jpg",
		Marks: []Mark{{N: 1, Kind: MarkArrow, Points: []Point{{10, 10}, {120, 80}}, Target: &Element{
			Tag: "button", Text: "Save profile", Selector: "#save",
			Component: &Component{Framework: "react", Name: "ProfileForm", File: "src/ProfileForm.tsx", Line: 58},
		}}},
		Recording: &Recorded{Start: start, End: start.Add(23 * time.Second), Steps: []Step{
			{Time: start, Kind: StepShot, Image: 1},
			{Time: start.Add(2 * time.Second), Kind: StepAction, Text: "navigate · load /settings/profile"},
			{Time: start.Add(5 * time.Second), Kind: StepAction, Text: "change input#dob \"Date of birth\" · 1995-12-10"},
			{Time: start.Add(6 * time.Second), Kind: StepNote, Text: "now I press save"},
			{Time: start.Add(8 * time.Second), Kind: StepAction, Text: "click button \"Save profile\""},
			{Time: start.Add(8500 * time.Millisecond), Kind: StepRequest, Text: "#42 PATCH /api/profile → 500", Failed: true, Request: 42},
			{Time: start.Add(9 * time.Second), Kind: StepConsole, Text: "Saving profile failed: invalid date format"},
			{Time: start.Add(9 * time.Second), Kind: StepShot, Image: 2},
		}},
		Images: []Image{{Label: "Recording start", Kind: ImageStep, File: "C:/m/m_1-1.jpg"}, {Label: "After step 3", Kind: ImageStep}, {Label: "Phone", Kind: ImageSize, W: 390, H: 844}},
	}
	md := Markdown(m, m.Time)
	for _, want := range []string{
		"with the user's numbered marks drawn in",
		"## What the user drew on the screenshot",
		"- **1** · arrow pointing at `<button> \"Save profile\"` in ProfileForm `src/ProfileForm.tsx:58` · selector `#save` · at (120, 80)",
		"## Recording: what the user did, step by step (0:23)",
		"- [0:00] screenshot: image 1",
		"1. [0:02] navigate · load /settings/profile",
		"2. [0:05] change input#dob",
		"   - [0:06] **user note:** \"now I press save\"",
		"3. [0:08] click button \"Save profile\"",
		"   - [0:09] request #42 PATCH /api/profile → 500 ✗ failed",
		"   - [0:09] console error `Saving profile failed: invalid date format`",
		"   - [0:09] screenshot: image 2",
		"## More screenshots\nAfter the main screenshot, these images follow in this order:\n1. Recording start — C:/m/m_1-1.jpg\n2. After step 3\n3. Phone (390×844)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
}

func TestStoreWritesAndRemovesImages(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, 1)
	m := &Moment{ID: "m_aa", Images: []Image{{Label: "Phone", Kind: ImageSize, Data: []byte("p")}, {Label: "Tablet", Kind: ImageSize, Data: []byte("t")}}}
	if _, err := s.Add(m, []byte("main")); err != nil {
		t.Fatal(err)
	}
	b, im, err := s.Image("m_aa", 2)
	if err != nil || string(b) != "t" || im.Label != "Tablet" {
		t.Fatalf("image 2: %q %+v %v", b, im, err)
	}
	if m.Images[0].Data != nil {
		t.Error("image data kept in memory after writing")
	}
	if _, _, err := s.Image("m_aa", 3); err == nil {
		t.Error("image 3 should not exist")
	}
	files := []string{m.Screenshot, m.Images[0].File, m.Images[1].File}
	// A newer moment pushes this one out (max 1): its files go too.
	if _, err := s.Add(&Moment{ID: "m_bb"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s still exists", f)
		}
	}
}
