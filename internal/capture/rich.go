package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/moment"
)

// Richer input from the panel: drawing on the page, "watch me" recordings
// and screenshots at phone, tablet and desktop sizes.

const (
	maxMarks       = 12
	maxMarkPoints  = 500
	recMaxShots    = 12
	recMaxNotes    = 20
	recMaxDuration = 10 * time.Minute
	recShotDelay   = 900 * time.Millisecond // after the last step of a burst
)

// ---- drawing ----

type drawArgs struct {
	Marks []struct {
		Kind   string         `json:"kind"`
		Points []moment.Point `json:"points"`
	} `json:"marks"`
	VW float64 `json:"vw"` // the viewport the marks were drawn in
	VH float64 `json:"vh"`
}

// parseMarks validates the shapes from the panel and clamps them to the
// viewport.
func parseMarks(raw json.RawMessage) ([]moment.Mark, moment.Size, error) {
	var in drawArgs
	if json.Unmarshal(raw, &in) != nil {
		return nil, moment.Size{}, errors.New("invalid drawing")
	}
	if in.VW < 50 || in.VH < 50 || in.VW > 20000 || in.VH > 20000 {
		return nil, moment.Size{}, errors.New("invalid drawing size")
	}
	if len(in.Marks) == 0 {
		return nil, moment.Size{}, errors.New("draw something first")
	}
	if len(in.Marks) > maxMarks {
		return nil, moment.Size{}, fmt.Errorf("too many marks (%d at most)", maxMarks)
	}
	vp := moment.Size{W: int(math.Round(in.VW)), H: int(math.Round(in.VH))}
	marks := make([]moment.Mark, 0, len(in.Marks))
	for _, k := range in.Marks {
		need := 2
		switch k.Kind {
		case moment.MarkArrow, moment.MarkBox:
		case moment.MarkPen:
			need = 1
		default:
			return nil, vp, fmt.Errorf("unknown mark %q", k.Kind)
		}
		if len(k.Points) < need || len(k.Points) > maxMarkPoints {
			return nil, vp, errors.New("invalid mark")
		}
		pts := k.Points
		if k.Kind != moment.MarkPen {
			pts = []moment.Point{k.Points[0], k.Points[len(k.Points)-1]}
		}
		mk := moment.Mark{N: len(marks) + 1, Kind: k.Kind}
		for _, p := range pts {
			if math.IsNaN(p.X) || math.IsNaN(p.Y) {
				return nil, vp, errors.New("invalid mark")
			}
			mk.Points = append(mk.Points, moment.Point{
				X: math.Round(math.Max(0, math.Min(in.VW, p.X))*10) / 10,
				Y: math.Round(math.Max(0, math.Min(in.VH, p.Y))*10) / 10,
			})
		}
		marks = append(marks, mk)
	}
	return marks, vp, nil
}

// draw finds the element under each mark, takes a screenshot and draws the
// marks into it. The panel hides itself before it calls this, so the hit
// test and the screenshot see the page.
func (m *Manager) draw(ctx context.Context, sessionID, tab string, raw json.RawMessage) (any, error) {
	marks, vp, err := parseMarks(raw)
	if err != nil {
		return nil, err
	}
	if err := m.enableDOM(ctx, sessionID); err != nil {
		return nil, err
	}
	for i := range marks {
		a := marks[i].Anchor()
		var hit struct {
			BackendNodeID int `json:"backendNodeId"`
		}
		err := m.conn.Send(ctx, sessionID, "DOM.getNodeForLocation", map[string]any{
			"x": int(a.X), "y": int(a.Y), "includeUserAgentShadowDOM": false, "ignorePointerEventsNone": true,
		}, &hit)
		if err != nil || hit.BackendNodeID == 0 {
			continue
		}
		el, err := m.describeNode(ctx, sessionID, hit.BackendNodeID)
		if err != nil || el == nil || strings.EqualFold(el.Tag, "devpeek-panel") {
			continue
		}
		m.opts.Panel.ResolveElement(ctx, el)
		el.HTML, el.Styles = "", nil // the mark only needs to name the element
		marks[i].Target = el
	}
	sess := m.pageForTab(tab)
	if sess == nil {
		return nil, errors.New("the page is gone")
	}
	shot, err := m.capture(ctx, sess, nil, 85)
	if err != nil {
		return nil, err
	}
	img, err := moment.Annotate(shot, vp, marks)
	if err != nil {
		return nil, fmt.Errorf("drawing the marks: %w", err)
	}
	m.panel.mu.Lock()
	m.panel.drawing[tab] = &moment.Drawing{Time: time.Now(), Viewport: vp, Marks: marks, Image: img}
	m.panel.mu.Unlock()
	return map[string]any{"marks": len(marks)}, nil
}

// enableDOM turns on the DOM domain once per session (for hit tests and
// resolving nodes).
func (m *Manager) enableDOM(ctx context.Context, sessionID string) error {
	m.panel.mu.Lock()
	on := m.panel.domOn[sessionID]
	m.panel.mu.Unlock()
	if on {
		return nil
	}
	for _, method := range []string{"DOM.enable", "Overlay.enable"} {
		if err := m.conn.Send(ctx, sessionID, method, nil, nil); err != nil {
			return fmt.Errorf("can't read the page: %w", err)
		}
	}
	m.panel.mu.Lock()
	m.panel.domOn[sessionID] = true
	m.panel.mu.Unlock()
	return nil
}

// ---- "watch me" recordings ----

type recState struct {
	start, end time.Time
	notes      []moment.RecNote
	shots      []moment.RecShot
	steps      int
	lastStep   time.Time
	lastShot   time.Time
	timer      *time.Timer
}

// RecStatus is what the panel shows about a recording.
type RecStatus struct {
	Active  bool `json:"active"`
	Done    bool `json:"done"`    // finished, waiting to be sent
	Elapsed int  `json:"elapsed"` // milliseconds since it started
	Seconds int  `json:"seconds"` // length, once finished
	Steps   int  `json:"steps"`
	Notes   int  `json:"notes"`
	Shots   int  `json:"shots"`
}

func (r *recState) status(now time.Time) RecStatus {
	if r == nil {
		return RecStatus{}
	}
	s := RecStatus{Active: r.end.IsZero(), Done: !r.end.IsZero(), Steps: r.steps, Notes: len(r.notes), Shots: len(r.shots)}
	if s.Active {
		s.Elapsed = int(now.Sub(r.start) / time.Millisecond)
	} else {
		s.Seconds = int(r.end.Sub(r.start).Round(time.Second) / time.Second)
	}
	return s
}

func (m *Manager) recordOp(ctx context.Context, sessionID, tab, op string, raw json.RawMessage) (any, error) {
	now := time.Now()
	switch op {
	case "state":
		m.panel.mu.Lock()
		defer m.panel.mu.Unlock()
		r := m.panel.rec[tab]
		if r != nil && r.end.IsZero() && now.Sub(r.start) > recMaxDuration {
			m.finishLocked(r, r.start.Add(recMaxDuration))
		}
		return r.status(now), nil
	case "start":
		m.panel.mu.Lock()
		if r := m.panel.rec[tab]; r != nil && r.end.IsZero() {
			m.panel.mu.Unlock()
			return nil, errors.New("already recording")
		}
		r := &recState{start: now}
		m.panel.rec[tab] = r
		m.panel.mu.Unlock()
		m.recShot(ctx, tab, r) // how the page looked at the start
		return r.status(time.Now()), nil
	case "note":
		var in struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return nil, errors.New("invalid note")
		}
		text := strings.TrimSpace(in.Text)
		if text == "" {
			return nil, errors.New("write a note first")
		}
		m.panel.mu.Lock()
		defer m.panel.mu.Unlock()
		r := m.panel.rec[tab]
		if r == nil || !r.end.IsZero() {
			return nil, errors.New("not recording")
		}
		if len(r.notes) >= recMaxNotes {
			return nil, fmt.Errorf("%d notes at most", recMaxNotes)
		}
		r.notes = append(r.notes, moment.RecNote{Time: now, Text: clip(text, 500)})
		return r.status(now), nil
	case "stop":
		m.panel.mu.Lock()
		r := m.panel.rec[tab]
		if r == nil || !r.end.IsZero() {
			m.panel.mu.Unlock()
			return nil, errors.New("not recording")
		}
		needShot := r.lastStep.After(r.lastShot)
		if r.timer != nil {
			r.timer.Stop()
		}
		m.panel.mu.Unlock()
		if needShot {
			m.recShot(ctx, tab, r) // the last step's result
		}
		m.panel.mu.Lock()
		m.finishLocked(r, time.Now())
		st := r.status(time.Now())
		m.panel.mu.Unlock()
		return st, nil
	case "cancel", "clear":
		m.panel.mu.Lock()
		if r := m.panel.rec[tab]; r != nil && r.timer != nil {
			r.timer.Stop()
		}
		delete(m.panel.rec, tab)
		m.panel.mu.Unlock()
		return RecStatus{}, nil
	}
	return nil, fmt.Errorf("unknown recording operation %q", op)
}

func (m *Manager) finishLocked(r *recState, at time.Time) {
	if r.timer != nil {
		r.timer.Stop()
	}
	r.end = at
}

// recStep counts a user action in a recording tab and schedules a
// screenshot once the burst of input is over.
func (m *Manager) recStep(tab string) {
	if tab == "" || !m.panelOn() {
		return
	}
	m.panel.mu.Lock()
	r := m.panel.rec[tab]
	if r == nil || !r.end.IsZero() {
		m.panel.mu.Unlock()
		return
	}
	now := time.Now()
	if now.Sub(r.start) > recMaxDuration {
		m.finishLocked(r, r.start.Add(recMaxDuration))
		m.panel.mu.Unlock()
		return
	}
	r.steps++
	r.lastStep = now
	if r.timer != nil {
		r.timer.Stop()
	}
	ctx := m.panel.ctx
	r.timer = time.AfterFunc(recShotDelay, func() { m.recShot(ctx, tab, r) })
	st := r.status(now)
	m.panel.mu.Unlock()
	go func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		m.pushTab(c, tab, map[string]any{"type": "recording", "status": st})
	}()
}

// recShot adds a screenshot to a running recording.
func (m *Manager) recShot(ctx context.Context, tab string, r *recState) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	m.panel.mu.Lock()
	ok := m.panel.rec[tab] == r && r.end.IsZero() && len(r.shots) < recMaxShots
	m.panel.mu.Unlock()
	if !ok {
		return
	}
	sess := m.pageForTab(tab)
	if sess == nil {
		return
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	now := time.Now() // when the page looked like this, not when the image arrived
	img, err := m.capture(c, sess, nil, 60)
	if err != nil {
		m.log.Debug("recording screenshot", "err", err)
		return
	}
	m.panel.mu.Lock()
	defer m.panel.mu.Unlock()
	if m.panel.rec[tab] != r || len(r.shots) >= recMaxShots {
		return
	}
	r.shots = append(r.shots, moment.RecShot{Time: now, Image: img})
	r.lastShot = now
}

// finishedRecording returns the tab's finished recording, if any.
func (m *Manager) finishedRecording(tab string) *moment.Recording {
	m.panel.mu.Lock()
	defer m.panel.mu.Unlock()
	r := m.panel.rec[tab]
	if r == nil || r.end.IsZero() {
		return nil
	}
	out := &moment.Recording{Start: r.start, End: r.end}
	out.Notes = append(out.Notes, r.notes...)
	out.Shots = append(out.Shots, r.shots...)
	return out
}

// ---- screen sizes ----

// ScreenSize is one of the sizes ScreenSizes takes.
type ScreenSize struct {
	Label  string
	W, H   int
	Mobile bool
}

// ScreenSizesList: a common phone, a tablet in portrait and a laptop.
var ScreenSizesList = []ScreenSize{
	{"Phone", 390, 844, true},
	{"Tablet", 820, 1180, true},
	{"Desktop", 1280, 800, false},
}

// ScreenSizes takes a screenshot of the tab at each size in
// ScreenSizesList, then puts the window's own size back.
func (m *Manager) ScreenSizes(ctx context.Context, tabID string) ([]moment.Image, error) {
	sess := m.pageForTab(tabID)
	if sess == nil {
		return nil, errors.New("no recorded page for that tab")
	}
	m.panel.mu.Lock()
	if m.panel.sizing[sess.id] {
		m.panel.mu.Unlock()
		return nil, errors.New("already taking screen-size screenshots in this tab")
	}
	m.panel.sizing[sess.id] = true
	m.panel.mu.Unlock()
	defer func() {
		m.panel.mu.Lock()
		delete(m.panel.sizing, sess.id)
		m.panel.mu.Unlock()
	}()
	defer func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = m.conn.Send(c, sess.id, "Emulation.clearDeviceMetricsOverride", nil, nil)
	}()
	var out []moment.Image
	for _, sz := range ScreenSizesList {
		if err := m.conn.Send(ctx, sess.id, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": sz.W, "height": sz.H, "deviceScaleFactor": 1, "mobile": sz.Mobile,
		}, nil); err != nil {
			return nil, fmt.Errorf("resizing the page: %w", err)
		}
		// Let media queries, layout and lazy images settle.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(700 * time.Millisecond):
		}
		img, err := m.capture(ctx, sess, nil, 70)
		if err != nil {
			return nil, err
		}
		out = append(out, moment.Image{Label: sz.Label, Kind: moment.ImageSize, W: sz.W, H: sz.H, Data: img})
	}
	return out, nil
}
