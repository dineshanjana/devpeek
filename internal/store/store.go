// Package store keeps captured requests, console entries and tabs in a
// bounded in-memory ring and fans out live updates to subscribers.
//
// Concurrency rule: records are updated in place under the write lock, but
// reference fields (maps, slices, pointers) are always replaced, never
// mutated. Readers get shallow copies, which therefore stay consistent.
package store

import (
	"sort"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Limits bounds memory use.
type Limits struct {
	MaxRequests int
	MaxBytes    int64
	MaxConsole  int
	// WebSocket frames: kept per connection (oldest dropped first) and
	// bounded overall by MaxFrameBytes.
	MaxFramesPerConn int
	MaxFrameBytes    int64
}

// Stats describes the store's current contents.
type Stats struct {
	Requests       int       `json:"requests"`
	DroppedOldest  uint64    `json:"dropped_oldest"`
	Console        int       `json:"console"`
	DroppedConsole uint64    `json:"dropped_console"`
	Bytes          int64     `json:"bytes"`
	CapturingSince time.Time `json:"capturing_since"`
	OldestID       uint64    `json:"oldest_id,omitempty"`
	NewestID       uint64    `json:"newest_id,omitempty"`
}

// Store is safe for concurrent use.
type Store struct {
	mu     sync.RWMutex
	limits Limits

	reqs    []*model.Request // ascending by ID
	byID    map[uint64]*model.Request
	sizes   map[uint64]int64
	bytes   int64
	nextID  uint64
	dropped uint64

	console        []model.ConsoleEntry
	nextConsoleID  uint64
	droppedConsole uint64

	tabs     map[string]*model.Tab
	tabOrder []string

	actions      []model.Action
	nextActionID uint64
	shots        []model.Screenshot
	nextShotID   uint64

	frames     map[uint64]*frameLog // WebSocket request ID -> frames
	frameBytes int64

	started time.Time
	hub     hub
}

// New creates a store.
func New(l Limits) *Store {
	if l.MaxRequests <= 0 {
		l.MaxRequests = 5000
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = 200 << 20
	}
	if l.MaxConsole <= 0 {
		l.MaxConsole = 1000
	}
	if l.MaxFramesPerConn <= 0 {
		l.MaxFramesPerConn = 1000
	}
	if l.MaxFrameBytes <= 0 {
		l.MaxFrameBytes = 32 << 20
	}
	return &Store{
		limits:  l,
		byID:    map[uint64]*model.Request{},
		sizes:   map[uint64]int64{},
		tabs:    map[string]*model.Tab{},
		frames:  map[uint64]*frameLog{},
		started: time.Now(),
		hub:     hub{subs: map[int]*Subscription{}},
	}
}

func recordSize(r *model.Request) int64 {
	n := int64(512 + len(r.URL)*2 + len(r.RequestBody.Text) + len(r.ResponseBody.Text))
	for k, v := range r.RequestHeaders {
		n += int64(len(k) + len(v))
	}
	for k, v := range r.ResponseHeaders {
		n += int64(len(k) + len(v))
	}
	if r.Initiator != nil {
		n += int64(len(r.Initiator.Stack) * 160)
	}
	return n
}

// Add stores a new request, assigns its ID and returns it.
func (s *Store) Add(r model.Request) uint64 {
	s.mu.Lock()
	s.nextID++
	r.ID = s.nextID
	rp := &r
	s.reqs = append(s.reqs, rp)
	s.byID[r.ID] = rp
	size := recordSize(rp)
	s.sizes[r.ID] = size
	s.bytes += size
	if t, ok := s.tabs[r.TabID]; ok {
		t.Requests++
	}
	s.evictLocked()
	cp := r
	s.mu.Unlock()
	s.hub.publish(Event{Kind: KindRequest, Change: ChangeAdded, Request: &cp})
	return r.ID
}

// Update applies fn to a stored request. fn must replace (not mutate) maps
// and slices. It returns false if the request has been evicted.
func (s *Store) Update(id uint64, fn func(r *model.Request)) bool {
	s.mu.Lock()
	rp, ok := s.byID[id]
	if !ok {
		s.mu.Unlock()
		return false
	}
	fn(rp)
	newSize := recordSize(rp)
	s.bytes += newSize - s.sizes[id]
	s.sizes[id] = newSize
	cp := *rp
	s.evictLocked()
	s.mu.Unlock()
	s.hub.publish(Event{Kind: KindRequest, Change: ChangeUpdated, Request: &cp})
	return true
}

func (s *Store) evictLocked() {
	for len(s.reqs) > 0 && (len(s.reqs) > s.limits.MaxRequests || s.bytes > s.limits.MaxBytes) {
		old := s.reqs[0]
		s.reqs[0] = nil
		s.reqs = s.reqs[1:]
		s.bytes -= s.sizes[old.ID]
		delete(s.sizes, old.ID)
		delete(s.byID, old.ID)
		s.dropFramesLocked(old.ID)
		s.dropped++
	}
	// Re-slice occasionally so the backing array does not grow forever.
	if cap(s.reqs) > 4*s.limits.MaxRequests && len(s.reqs) < cap(s.reqs)/2 {
		s.reqs = append([]*model.Request(nil), s.reqs...)
	}
}

// Get returns a copy of one request.
func (s *Store) Get(id uint64) (model.Request, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rp, ok := s.byID[id]
	if !ok {
		return model.Request{}, false
	}
	return *rp, true
}

// Query returns the newest `Limit` matching requests in chronological order
// plus the total number that matched.
func (s *Store) Query(f Filter) (items []model.Request, total int) {
	f.Methods = append([]string(nil), f.Methods...)
	f.normalize()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := len(s.reqs) - 1; i >= 0; i-- {
		r := s.reqs[i]
		if !f.Match(r) {
			continue
		}
		total++
		if f.Limit <= 0 || len(items) < f.Limit {
			items = append(items, *r)
		}
	}
	// reverse to chronological
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	return items, total
}

// All returns copies of all requests matching f with no limit, chronological.
func (s *Store) All(f Filter) []model.Request {
	f.Limit = 0
	items, _ := s.Query(f)
	return items
}

// Stats returns store statistics.
func (s *Store) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st := Stats{
		Requests:       len(s.reqs),
		DroppedOldest:  s.dropped,
		Console:        len(s.console),
		DroppedConsole: s.droppedConsole,
		Bytes:          s.bytes,
		CapturingSince: s.started,
	}
	if len(s.reqs) > 0 {
		st.OldestID = s.reqs[0].ID
		st.NewestID = s.reqs[len(s.reqs)-1].ID
	}
	return st
}

// ---- console ----

// AddConsole stores a console entry.
func (s *Store) AddConsole(e model.ConsoleEntry) {
	s.mu.Lock()
	s.nextConsoleID++
	e.ID = s.nextConsoleID
	s.console = append(s.console, e)
	if over := len(s.console) - s.limits.MaxConsole; over > 0 {
		s.console = append([]model.ConsoleEntry(nil), s.console[over:]...)
		s.droppedConsole += uint64(over)
	}
	s.mu.Unlock()
	cp := e
	s.hub.publish(Event{Kind: KindConsole, Change: ChangeAdded, Console: &cp})
}

// Console returns the newest `limit` entries matching the filters,
// chronological.
func (s *Store) Console(since time.Time, tab string, limit int) (items []model.ConsoleEntry, total int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := len(s.console) - 1; i >= 0; i-- {
		e := s.console[i]
		if !since.IsZero() && e.Time.Before(since) {
			continue
		}
		if !tabMatch(e.TabID, tab) {
			continue
		}
		total++
		if limit <= 0 || len(items) < limit {
			items = append(items, e)
		}
	}
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	return items, total
}

// ---- tabs ----

// UpsertTab creates or updates a tab.
func (s *Store) UpsertTab(t model.Tab) {
	s.mu.Lock()
	if cur, ok := s.tabs[t.ID]; ok {
		t.Requests = cur.Requests
		if t.OpenedAt.IsZero() {
			t.OpenedAt = cur.OpenedAt
		}
		*cur = t
	} else {
		if t.OpenedAt.IsZero() {
			t.OpenedAt = time.Now()
		}
		tp := t
		s.tabs[t.ID] = &tp
		s.tabOrder = append(s.tabOrder, t.ID)
	}
	cp := *s.tabs[t.ID]
	s.mu.Unlock()
	s.hub.publish(Event{Kind: KindTab, Change: ChangeUpdated, Tab: &cp})
}

// UpdateTab applies fn to an existing tab.
func (s *Store) UpdateTab(id string, fn func(t *model.Tab)) {
	s.mu.Lock()
	t, ok := s.tabs[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	fn(t)
	cp := *t
	s.mu.Unlock()
	s.hub.publish(Event{Kind: KindTab, Change: ChangeUpdated, Tab: &cp})
}

// CloseAllTabs marks every tab closed (browser disconnected).
func (s *Store) CloseAllTabs() {
	s.mu.Lock()
	for _, t := range s.tabs {
		t.State = "closed"
	}
	s.mu.Unlock()
}

// Tabs returns all known tabs, open tabs first, then by opening time.
func (s *Store) Tabs() []model.Tab {
	s.mu.RLock()
	out := make([]model.Tab, 0, len(s.tabOrder))
	for _, id := range s.tabOrder {
		out = append(out, *s.tabs[id])
	}
	s.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].State == "open" && out[j].State != "open"
	})
	return out
}

// Tab returns one tab.
func (s *Store) Tab(id string) (model.Tab, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tabs[id]
	if !ok {
		return model.Tab{}, false
	}
	return *t, true
}

// Reset clears captured requests, console entries and WebSocket frames
// (tabs are kept). IDs keep counting up so old IDs never get reused.
func (s *Store) Reset() {
	s.mu.Lock()
	s.reqs = nil
	s.byID = map[uint64]*model.Request{}
	s.sizes = map[uint64]int64{}
	s.bytes = 0
	s.dropped = 0
	s.console = nil
	s.droppedConsole = 0
	s.actions = nil
	s.shots = nil
	s.frames = map[uint64]*frameLog{}
	s.frameBytes = 0
	s.started = time.Now()
	for _, t := range s.tabs {
		t.Requests = 0
	}
	s.mu.Unlock()
	s.hub.publish(Event{Kind: KindReset})
}

// Subscribe registers for live events. buf is the channel size; a
// subscriber that falls more than buf events behind is disconnected
// (Lagged() becomes true and the channel is closed) so capture never blocks.
func (s *Store) Subscribe(buf int) *Subscription { return s.hub.subscribe(buf) }
