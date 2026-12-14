// Package moment holds "moments": snapshots of what the user was looking at
// in the browser and what had just happened, built when they ask their agent
// about the page from the Devpeek panel (or with `devpeek moment`).
//
// A moment refers to requests by ID instead of copying them, so the agent can
// ask for more with the existing tools. Moments live in memory; their
// screenshots are files in ~/.devpeek/moments, removed with the moment.
package moment

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/model"
)

// Rect is an element's box in CSS pixels, relative to the viewport.
type Rect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// Size is a viewport size in CSS pixels.
type Size struct {
	W   int     `json:"w"`
	H   int     `json:"h"`
	DPR float64 `json:"dpr,omitempty"`
}

// Element is the element the user pointed at.
type Element struct {
	Tag      string            `json:"tag"`
	ID       string            `json:"id,omitempty"`
	Classes  []string          `json:"classes,omitempty"`
	Selector string            `json:"selector,omitempty"`
	Text     string            `json:"text,omitempty"`
	HTML     string            `json:"html,omitempty"` // trimmed outer HTML
	Rect     Rect              `json:"rect"`
	Styles   map[string]string `json:"styles,omitempty"`
	Role     string            `json:"role,omitempty"`
	Name     string            `json:"name,omitempty"` // accessible name (approximate)
	// Component is the UI component that rendered the element, when the
	// page is a development build of React, Vue or Svelte.
	Component *Component `json:"component,omitempty"`
	URL       string     `json:"url,omitempty"`
	Title     string     `json:"title,omitempty"`
	Viewport  Size       `json:"viewport"`
}

// Component describes the component behind an element.
type Component struct {
	Framework string `json:"framework"` // react, vue, svelte
	Name      string `json:"name,omitempty"`
	File      string `json:"file,omitempty"` // source file, relative to the project when known
	Line      int    `json:"line,omitempty"`
	Column    int    `json:"column,omitempty"`
	// Likely is true when the location comes from a stack trace (React 19)
	// rather than from the framework's own source info.
	Likely  bool         `json:"likely,omitempty"`
	Parents []ParentComp `json:"parents,omitempty"` // nearest first
	Props   string       `json:"props,omitempty"`   // simple props as JSON, redacted, trimmed
	// Stack is the raw render stack (React 19), resolved by the daemon.
	Stack string `json:"-"`
}

// ParentComp is one component above the element's component.
type ParentComp struct {
	Name string `json:"name"`
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
}

// Location is "src/TotalCard.tsx:42", or "" when unknown.
func (c *Component) Location() string {
	if c == nil || c.File == "" {
		return ""
	}
	if c.Line > 0 {
		return c.File + ":" + itoa(c.Line)
	}
	return c.File
}

// Request is a request attached to a moment.
type Request struct {
	ID         uint64           `json:"id"`
	Method     string           `json:"method"`
	URL        string           `json:"url"`
	Status     int              `json:"status,omitempty"`
	Error      string           `json:"error,omitempty"`
	DurationMS float64          `json:"duration_ms,omitempty"`
	Time       time.Time        `json:"time"`
	Why        string           `json:"why"` // failed, fed element, recent
	SentBy     string           `json:"sent_by,omitempty"`
	Backend    *backend.Summary `json:"backend,omitempty"`
}

// Console is a console message attached to a moment.
type Console struct {
	Time     time.Time `json:"time"`
	Level    string    `json:"level"`
	Text     string    `json:"text"`
	Location string    `json:"location,omitempty"`
}

// Destinations of a moment.
const (
	ToTerminal = "terminal" // queued for the user's terminal agent
	ToReport   = "report"   // saved as a bug-report capsule
	ToPanel    = "panel"    // sent to the agent chatting in the panel
	ToNone     = ""         // created from the CLI or API
)

// Moment is one "what I'm looking at and what just happened".
type Moment struct {
	ID          string         `json:"id"`
	Time        time.Time      `json:"time"`
	Source      string         `json:"source"` // panel, cli
	Destination string         `json:"destination,omitempty"`
	TabID       string         `json:"tab_id,omitempty"`
	URL         string         `json:"url,omitempty"`
	Title       string         `json:"title,omitempty"`
	Viewport    Size           `json:"viewport"`
	Note        string         `json:"note,omitempty"`
	Element     *Element       `json:"element,omitempty"`
	Requests    []Request      `json:"requests"`
	Console     []Console      `json:"console"`
	Actions     []model.Action `json:"actions"`
	Marks       []Mark         `json:"marks,omitempty"`           // drawn on the screenshot
	Recording   *Recorded      `json:"recording,omitempty"`       // "watch me" timeline
	Screenshot  string         `json:"screenshot_file,omitempty"` // local JPEG file
	Images      []Image        `json:"images,omitempty"`          // step and screen-size screenshots
	Capsule     string         `json:"capsule_file,omitempty"`    // bug report file
	Delivered   *time.Time     `json:"delivered,omitempty"`       // handed to an agent
	Omitted     []string       `json:"omitted,omitempty"`         // parts the user left out
	Redacted    []string       `json:"redacted"`
	Untrusted   bool           `json:"untrusted_content"`
}

// Store keeps the newest moments in memory.
type Store struct {
	mu    sync.Mutex
	dir   string
	max   int
	items []*Moment // oldest first
}

// NewStore creates a store whose screenshots go to dir. Screenshots left by
// an earlier run are deleted: their moments only lived in memory.
func NewStore(dir string, max int) *Store {
	if max <= 0 {
		max = 50
	}
	s := &Store{dir: dir, max: max}
	s.removeFiles()
	return s
}

func (s *Store) removeFiles() {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "m_") && strings.HasSuffix(e.Name(), ".jpg") {
			_ = os.Remove(filepath.Join(s.dir, e.Name()))
		}
	}
}

// NewID returns a fresh moment ID like "m_7f3a2c91".
func NewID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "m_" + hex.EncodeToString(b[:])
}

// Add stores m (assigning an ID and time if empty), its screenshot and the
// data of its extra images, as files.
func (s *Store) Add(m *Moment, shot []byte) (*Moment, error) {
	if m.ID == "" {
		m.ID = NewID()
	}
	if m.Time.IsZero() {
		m.Time = time.Now()
	}
	write := func(name string, b []byte) (string, error) {
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			return "", err
		}
		p := filepath.Join(s.dir, name)
		return p, os.WriteFile(p, b, 0o600)
	}
	if len(shot) > 0 {
		p, err := write(m.ID+".jpg", shot)
		if err != nil {
			return nil, err
		}
		m.Screenshot = p
	}
	for i := range m.Images {
		im := &m.Images[i]
		if len(im.Data) == 0 {
			continue
		}
		p, err := write(m.ID+"-"+itoa(i+1)+".jpg", im.Data)
		if err != nil {
			removeFiles(m)
			return nil, err
		}
		im.File, im.Data = p, nil
	}
	s.mu.Lock()
	s.items = append(s.items, m)
	var drop []*Moment
	if n := len(s.items) - s.max; n > 0 {
		drop = append(drop, s.items[:n]...)
		s.items = slices.Clone(s.items[n:])
	}
	s.mu.Unlock()
	for _, d := range drop {
		removeFiles(d)
	}
	return m, nil
}

// removeFiles deletes a moment's screenshot files.
func removeFiles(m *Moment) {
	if m.Screenshot != "" {
		_ = os.Remove(m.Screenshot)
	}
	for _, im := range m.Images {
		if im.File != "" {
			_ = os.Remove(im.File)
		}
	}
}

// ErrNotFound is returned for unknown moment IDs.
var ErrNotFound = errors.New("no such moment")

// Get returns a copy of a moment by ID; "" or "last" is the newest.
func (s *Store) Get(id string) (Moment, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		return Moment{}, false
	}
	if id == "" || id == "last" || id == "latest" {
		return *s.items[len(s.items)-1], true
	}
	for i := len(s.items) - 1; i >= 0; i-- {
		if s.items[i].ID == id || strings.TrimPrefix(s.items[i].ID, "m_") == id {
			return *s.items[i], true
		}
	}
	return Moment{}, false
}

// List returns copies, newest first.
func (s *Store) List() []Moment {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Moment, 0, len(s.items))
	for i := len(s.items) - 1; i >= 0; i-- {
		out = append(out, *s.items[i])
	}
	return out
}

// Pending returns terminal-bound moments not yet handed to an agent, newer
// than since, oldest first.
func (s *Store) Pending(since time.Time) []Moment {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Moment
	for _, m := range s.items {
		if m.Destination == ToTerminal && m.Delivered == nil && m.Time.After(since) {
			out = append(out, *m)
		}
	}
	return out
}

// MarkDelivered records that an agent received the moment.
func (s *Store) MarkDelivered(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.items {
		if m.ID == id {
			if m.Delivered == nil {
				t := time.Now()
				m.Delivered = &t
			}
			return true
		}
	}
	return false
}

// Screenshot reads a moment's screenshot.
func (s *Store) Screenshot(id string) ([]byte, error) {
	m, ok := s.Get(id)
	if !ok {
		return nil, ErrNotFound
	}
	if m.Screenshot == "" {
		return nil, errors.New("this moment has no screenshot")
	}
	return os.ReadFile(m.Screenshot)
}

// Image reads a moment's extra image n (1-based).
func (s *Store) Image(id string, n int) ([]byte, Image, error) {
	m, ok := s.Get(id)
	if !ok {
		return nil, Image{}, ErrNotFound
	}
	if n < 1 || n > len(m.Images) || m.Images[n-1].File == "" {
		return nil, Image{}, errors.New("this moment has no such image")
	}
	b, err := os.ReadFile(m.Images[n-1].File)
	return b, m.Images[n-1], err
}

// Reset removes all moments and their screenshots.
func (s *Store) Reset() int {
	s.mu.Lock()
	items := s.items
	s.items = nil
	s.mu.Unlock()
	for _, m := range items {
		removeFiles(m)
	}
	return len(items)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
