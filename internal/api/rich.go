package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/capsule"
	"github.com/dineshanjana/devpeek/internal/moment"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/store"
)

// SizeShooter is implemented by browsers that can take screenshots at phone,
// tablet and desktop sizes.
type SizeShooter interface {
	ScreenSizes(ctx context.Context, tab string) ([]moment.Image, error)
}

const (
	recMaxActions  = 60
	recMaxRequests = 40
	recMaxConsole  = 20
)

// addDrawing puts the user's marks into the moment and returns the
// annotated screenshot (nil when screenshots are off).
func (s *Server) addDrawing(m *moment.Moment, d *moment.Drawing, shots bool, rep *redact.Report) []byte {
	m.Marks = make([]moment.Mark, 0, len(d.Marks))
	for _, k := range d.Marks {
		if k.Target != nil {
			el := *k.Target
			if el.Component != nil {
				c := *el.Component
				el.Component = &c
			}
			s.redactElement(&el, rep)
			k.Target = &el
		}
		m.Marks = append(m.Marks, k)
	}
	if m.Viewport.W == 0 {
		m.Viewport = d.Viewport
	}
	if !shots {
		return nil
	}
	return d.Image
}

// recordedTimeline turns a "watch me" recording into a timeline of the
// user's actions, the requests and console errors meanwhile, their notes
// and the screenshots taken after their steps (added to m.Images).
func (s *Server) recordedTimeline(m *moment.Moment, tab string, r *moment.Recording, shots bool, rep *redact.Report) *moment.Recorded {
	out := &moment.Recorded{Start: r.Start, End: r.End, Steps: []moment.Step{}}
	in := func(t time.Time) bool {
		return !t.Before(r.Start.Add(-500*time.Millisecond)) && !t.After(r.End.Add(time.Second))
	}

	acts := s.St.Actions(r.Start.Add(-500*time.Millisecond), tab, 0)
	n := 0
	for _, a := range acts {
		if a.By == "agent" || !in(a.Time) {
			continue
		}
		if n++; n > recMaxActions {
			break
		}
		a.Target = s.Redactor.Text(a.Target, "recording.action.target", rep)
		a.Detail = s.Redactor.Text(a.Detail, "recording.action.detail", rep)
		out.Steps = append(out.Steps, moment.Step{Time: a.Time, Kind: moment.StepAction, Text: capsule.ActionText(a)})
	}

	var reqs []moment.Step
	for _, rec := range s.St.All(store.Filter{Since: r.Start.Add(-500 * time.Millisecond), Tab: tab}) {
		if !rec.State.Terminal() || !in(rec.StartedAt) {
			continue
		}
		switch rec.ResourceType {
		case "fetch", "xhr", "document", "websocket", "eventsource":
		default:
			continue
		}
		line := fmt.Sprintf("#%d %s %s", rec.ID, rec.Method, clipText(s.Redactor.URL(rec.Path, fmt.Sprintf("requests[%d].path", rec.ID), rep), 120))
		switch {
		case rec.Status > 0:
			line += " → " + strconv.Itoa(rec.Status)
		case rec.Failure != nil:
			line += " → " + clipText(rec.Failure.ErrorText, 60)
		}
		if rec.DurationMs > 0 {
			line += fmt.Sprintf(" in %.0fms", rec.DurationMs)
		}
		reqs = append(reqs, moment.Step{Time: rec.StartedAt, Kind: moment.StepRequest, Text: line, Request: rec.ID,
			Failed: rec.IsError() && !rec.IsCanceled()})
	}
	// Keep every failure; drop the oldest successful ones beyond the cap.
	for len(reqs) > recMaxRequests {
		i := slices.IndexFunc(reqs, func(st moment.Step) bool { return !st.Failed })
		if i < 0 {
			reqs = reqs[len(reqs)-recMaxRequests:]
			break
		}
		reqs = slices.Delete(reqs, i, i+1)
	}
	out.Steps = append(out.Steps, reqs...)

	entries, _ := s.St.Console(r.Start.Add(-500*time.Millisecond), tab, 400)
	n = 0
	for _, e := range entries {
		if e.Level != "error" || !in(e.Time) {
			continue
		}
		if n++; n > recMaxConsole {
			break
		}
		e = s.Redactor.Console(e, rep)
		out.Steps = append(out.Steps, moment.Step{Time: e.Time, Kind: moment.StepConsole, Text: clipText(e.Text, 300)})
	}
	for _, note := range r.Notes {
		out.Steps = append(out.Steps, moment.Step{Time: note.Time, Kind: moment.StepNote, Text: s.Redactor.Text(note.Text, "recording.note", rep)})
	}
	if shots {
		for _, sh := range r.Shots {
			label := "Recording at " + offset(sh.Time.Sub(r.Start))
			if len(m.Images) == 0 && sh.Time.Sub(r.Start) < 2*time.Second {
				label = "Recording start"
			}
			m.Images = append(m.Images, moment.Image{Label: label, Kind: moment.ImageStep, Data: sh.Image})
			out.Steps = append(out.Steps, moment.Step{Time: sh.Time, Kind: moment.StepShot, Image: len(m.Images)})
		}
	}
	rank := map[string]int{moment.StepAction: 0, moment.StepRequest: 1, moment.StepConsole: 2, moment.StepNote: 3, moment.StepShot: 4}
	slices.SortStableFunc(out.Steps, func(a, b moment.Step) int {
		if c := a.Time.Compare(b.Time); c != 0 {
			return c
		}
		return cmp.Compare(rank[a.Kind], rank[b.Kind])
	})
	return out
}

// addSizes adds phone, tablet and desktop screenshots to the moment.
func (s *Server) addSizes(ctx context.Context, m *moment.Moment, tab string) error {
	ss, ok := s.Browser.(SizeShooter)
	if !ok {
		return fmt.Errorf("screen-size screenshots aren't available here")
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	imgs, err := ss.ScreenSizes(c, tab)
	if err != nil {
		return err
	}
	m.Images = append(m.Images, imgs...)
	return nil
}

// markLines describes marks for the panel and bug reports:
// "1 → <button> "Save profile" · ProfileForm.tsx:58".
func (s *Server) markLines(marks []moment.Mark, rep *redact.Report) []string {
	var out []string
	for _, k := range marks {
		line := strconv.Itoa(k.N) + " " + map[string]string{moment.MarkArrow: "→", moment.MarkBox: "▭", moment.MarkPen: "✎"}[k.Kind] + " "
		if e := k.Target; e != nil {
			line += elementChip(e, s, rep).Label
			if c := e.Component; c != nil && c.Location() != "" {
				line += " · " + s.shortLocation(c.Location())
			}
		} else {
			line += "(nothing identified)"
		}
		out = append(out, line)
	}
	return out
}

// recordingLine is "4 steps · 0:23 · 3 screenshots · 1 note".
func recordingLine(steps, seconds, shots, notes int) string {
	parts := []string{fmt.Sprintf("%d %s", steps, pluralWord(steps, "step", "steps")), offset(time.Duration(seconds) * time.Second)}
	if shots > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", shots, pluralWord(shots, "screenshot", "screenshots")))
	}
	if notes > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", notes, pluralWord(notes, "note", "notes")))
	}
	return strings.Join(parts, " · ")
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// offset formats a duration as m:ss.
func offset(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Round(time.Second) / time.Second)
	return fmt.Sprintf("%d:%02d", sec/60, sec%60)
}

// recSteps counts the user's actions in a recording (for the panel).
func (s *Server) recSteps(tab string, r *moment.Recording) int {
	n := 0
	for _, a := range s.St.Actions(r.Start.Add(-500*time.Millisecond), tab, 0) {
		if a.By != "agent" && !a.Time.After(r.End.Add(time.Second)) && !a.Time.Before(r.Start.Add(-500*time.Millisecond)) {
			n++
		}
	}
	return n
}
