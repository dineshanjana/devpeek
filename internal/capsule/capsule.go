// Package capsule defines Devpeek's bug capsule: one redacted JSON file with
// the last minutes of a session (what the user did, the requests, console
// errors, backend logs and screenshots) that a teammate or an agent can read
// without access to the original machine.
package capsule

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// FormatName identifies capsule files.
const FormatName = "devpeek-capsule"

// FormatVersion is bumped on incompatible changes.
const FormatVersion = 1

// MaxFileBytes bounds files Load accepts.
const MaxFileBytes = 64 << 20

// Capsule is the file format.
type Capsule struct {
	Format   string    `json:"format"`
	Version  int       `json:"version"`
	Tool     string    `json:"tool"`
	Created  time.Time `json:"created"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Title    string    `json:"title,omitempty"`
	Note     string    `json:"note,omitempty"`
	Redacted bool      `json:"redacted"`
	// Notice is shown by viewers: what the capsule contains and that
	// screenshots may show personal data that text redaction can't hide.
	Notice      string               `json:"notice"`
	Environment Environment          `json:"environment"`
	Summary     Summary              `json:"summary"`
	Timeline    []Event              `json:"timeline"`
	Tabs        []model.Tab          `json:"tabs"`
	Actions     []model.Action       `json:"actions"`
	Requests    []Request            `json:"requests"`
	Console     []model.ConsoleEntry `json:"console"`
	Logs        []json.RawMessage    `json:"backend_logs"`
	Screenshots []model.Screenshot   `json:"screenshots"`
}

// Environment describes where the capsule was recorded.
type Environment struct {
	OS        string `json:"os"`
	Browser   string `json:"browser,omitempty"`
	UserAgent string `json:"user_agent,omitempty"`
	Mode      string `json:"mode,omitempty"` // managed or attached
}

// Request is a captured request with what Devpeek knows about it.
type Request struct {
	Request      model.Request   `json:"request"`
	SentBy       string          `json:"sent_by,omitempty"`
	CalledFrom   string          `json:"called_from,omitempty"`
	ServerAction string          `json:"server_action,omitempty"`
	Backend      json.RawMessage `json:"backend,omitempty"`
	Redacted     []string        `json:"redacted,omitempty"`
}

// Summary is the at-a-glance part.
type Summary struct {
	Requests      int      `json:"requests"`
	Failed        int      `json:"failed"`
	ConsoleErrors int      `json:"console_errors"`
	BackendErrors int      `json:"backend_errors"`
	Actions       int      `json:"actions"`
	Screenshots   int      `json:"screenshots"`
	Headline      []string `json:"headline"` // "PATCH /api/profile → 500 after clicking button "Save""
}

// Event is one line of the merged timeline.
type Event struct {
	Time  time.Time `json:"time"`
	Kind  string    `json:"kind"`          // action, request, console, log, screenshot
	Ref   uint64    `json:"ref,omitempty"` // ID within its list (request ID, action ID…)
	Text  string    `json:"text"`
	Error bool      `json:"error,omitempty"` // shown highlighted
}

// Finish sorts everything, builds the timeline and summary, and fills the
// format fields. Call it after filling the lists.
func (c *Capsule) Finish() {
	c.Format, c.Version = FormatName, FormatVersion
	if c.Notice == "" {
		c.Notice = "Recorded by Devpeek. Secrets in headers, bodies, URLs and logs are redacted; input values are never recorded. Screenshots show the page as the user saw it and can contain personal data: check them before sharing."
	}
	sort.SliceStable(c.Actions, func(i, j int) bool { return c.Actions[i].Time.Before(c.Actions[j].Time) })
	sort.SliceStable(c.Requests, func(i, j int) bool { return c.Requests[i].Request.ID < c.Requests[j].Request.ID })
	sort.SliceStable(c.Console, func(i, j int) bool { return c.Console[i].Time.Before(c.Console[j].Time) })
	sort.SliceStable(c.Screenshots, func(i, j int) bool { return c.Screenshots[i].Time.Before(c.Screenshots[j].Time) })
	if c.Actions == nil {
		c.Actions = []model.Action{}
	}
	if c.Requests == nil {
		c.Requests = []Request{}
	}
	if c.Console == nil {
		c.Console = []model.ConsoleEntry{}
	}
	if c.Logs == nil {
		c.Logs = []json.RawMessage{}
	}
	if c.Screenshots == nil {
		c.Screenshots = []model.Screenshot{}
	}
	if c.Tabs == nil {
		c.Tabs = []model.Tab{}
	}
	c.Timeline = c.buildTimeline()
	c.Summary = c.buildSummary()
}

// logLine is the part of a backend log line the timeline needs.
type logLine struct {
	Seq     uint64    `json:"seq"`
	Time    time.Time `json:"time"`
	Service string    `json:"service"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

func isErrorLevel(l string) bool {
	l = strings.ToUpper(l)
	return l == "ERROR" || l == "FATAL" || l == "PANIC" || l == "CRITICAL"
}

func (c *Capsule) buildTimeline() []Event {
	var ev []Event
	for _, a := range c.Actions {
		ev = append(ev, Event{Time: a.Time, Kind: "action", Ref: a.ID, Text: ActionText(a)})
	}
	for _, r := range c.Requests {
		q := r.Request
		ev = append(ev, Event{Time: q.StartedAt, Kind: "request", Ref: q.ID, Text: RequestText(r), Error: q.IsError() && !q.IsCanceled()})
	}
	for _, e := range c.Console {
		ev = append(ev, Event{Time: e.Time, Kind: "console", Ref: e.ID, Text: e.Level + ": " + clip(e.Text, 200), Error: e.Level == "error"})
	}
	for _, raw := range c.Logs {
		var l logLine
		if json.Unmarshal(raw, &l) != nil || !isErrorLevel(l.Level) && !strings.EqualFold(l.Level, "WARN") {
			continue // only warnings and errors make the timeline; all lines stay in backend_logs
		}
		ev = append(ev, Event{Time: l.Time, Kind: "log", Ref: l.Seq, Text: l.Service + " " + strings.ToUpper(l.Level) + ": " + clip(l.Message, 200), Error: isErrorLevel(l.Level)})
	}
	for _, s := range c.Screenshots {
		ev = append(ev, Event{Time: s.Time, Kind: "screenshot", Ref: s.ID, Text: "screenshot: " + s.Reason})
	}
	sort.SliceStable(ev, func(i, j int) bool { return ev[i].Time.Before(ev[j].Time) })
	if ev == nil {
		ev = []Event{}
	}
	return ev
}

func (c *Capsule) buildSummary() Summary {
	s := Summary{Requests: len(c.Requests), Actions: len(c.Actions), Screenshots: len(c.Screenshots)}
	for _, e := range c.Console {
		if e.Level == "error" {
			s.ConsoleErrors++
		}
	}
	for _, raw := range c.Logs {
		var l logLine
		if json.Unmarshal(raw, &l) == nil && isErrorLevel(l.Level) {
			s.BackendErrors++
		}
	}
	for _, r := range c.Requests {
		q := r.Request
		if !q.IsError() || q.IsCanceled() {
			continue
		}
		s.Failed++
		if len(s.Headline) >= 5 {
			continue
		}
		h := RequestText(r)
		if a := c.lastActionBefore(q.TabID, q.StartedAt); a != nil {
			h += " after " + ActionText(*a)
		}
		s.Headline = append(s.Headline, h)
	}
	if s.Failed == 0 && s.ConsoleErrors > 0 {
		for _, e := range c.Console {
			if e.Level == "error" && len(s.Headline) < 3 {
				s.Headline = append(s.Headline, "console error: "+clip(e.Text, 140))
			}
		}
	}
	if s.Headline == nil {
		s.Headline = []string{}
	}
	return s
}

// lastActionBefore is the newest click/submit/key in the tab within 10s
// before t: usually what triggered the request.
func (c *Capsule) lastActionBefore(tab string, t time.Time) *model.Action {
	for i := len(c.Actions) - 1; i >= 0; i-- {
		a := &c.Actions[i]
		if a.Time.After(t) || a.TabID != tab || a.Type == "navigate" || a.Type == "change" {
			continue
		}
		if t.Sub(a.Time) > 10*time.Second {
			return nil
		}
		return a
	}
	return nil
}

// ActionText is a one-line description of an action. Actions an agent
// caused through Devpeek's browser tools say so.
func ActionText(a model.Action) string {
	if a.By == "agent" {
		a.By = ""
		return "[agent] " + ActionText(a)
	}
	switch a.Type {
	case "click":
		return "clicked " + orElse(a.Target, a.Selector)
	case "change":
		t := "changed " + orElse(a.Target, a.Selector)
		if a.Detail != "" {
			t += " (" + a.Detail + ")"
		}
		return t
	case "submit":
		return "submitted " + orElse(a.Target, "a form")
	case "key":
		return "pressed " + a.Detail + " in " + orElse(a.Target, a.Selector)
	case "navigate":
		return "navigated " + a.Detail
	}
	return a.Type + " " + a.Target
}

// RequestText is "PATCH /api/profile → 500" style.
func RequestText(r Request) string {
	q := r.Request
	path := q.Path
	if path == "" {
		path = q.URL
	}
	t := fmt.Sprintf("#%d %s %s", q.ID, q.Method, clip(path, 120))
	switch {
	case q.Status > 0:
		t += fmt.Sprintf(" → %d", q.Status)
	case q.State == model.StateFailed:
		reason := "failed"
		if q.Failure != nil && q.Failure.ErrorText != "" {
			reason = q.Failure.ErrorText
		}
		t += " → " + reason
	default:
		t += " → pending"
	}
	if r.ServerAction != "" {
		t += " (server action " + r.ServerAction + ")"
	}
	return t
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	if b != "" {
		return b
	}
	return "an element"
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// Write saves a capsule as indented JSON.
func Write(path string, c *Capsule) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// Load reads and validates a capsule file.
func Load(path string) (*Capsule, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > MaxFileBytes {
		return nil, fmt.Errorf("%s is larger than %d MB; not a capsule", path, MaxFileBytes>>20)
	}
	return Decode(io.LimitReader(f, MaxFileBytes))
}

// Decode parses a capsule.
func Decode(r io.Reader) (*Capsule, error) {
	var c Capsule
	if err := json.NewDecoder(r).Decode(&c); err != nil {
		return nil, errors.New("not a Devpeek capsule (invalid JSON)")
	}
	if c.Format != FormatName {
		return nil, errors.New("not a Devpeek capsule (missing \"format\": \"devpeek-capsule\")")
	}
	if c.Version > FormatVersion {
		return nil, fmt.Errorf("capsule format version %d is newer than this Devpeek supports (%d); update Devpeek", c.Version, FormatVersion)
	}
	return &c, nil
}

// DefaultName is "devpeek-capsule-20261211-151300.json".
func DefaultName(t time.Time) string {
	return "devpeek-capsule-" + t.Format("20060102-150405") + ".json"
}
