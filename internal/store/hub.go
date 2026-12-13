package store

import (
	"sync"
	"sync/atomic"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Kind is the type of a live event.
type Kind string

const (
	KindRequest Kind = "request"
	KindConsole Kind = "console"
	KindTab     Kind = "tab"
	KindFrame   Kind = "frame"  // a WebSocket frame (Frame and FrameReq are set)
	KindReset   Kind = "reset"  // the store was cleared
	KindAction  Kind = "action" // a user action (Action is set)
)

// Change says whether a record was added or updated.
type Change string

const (
	ChangeAdded   Change = "added"
	ChangeUpdated Change = "updated"
)

// Event is a live store update.
type Event struct {
	Kind     Kind
	Change   Change
	Request  *model.Request
	Console  *model.ConsoleEntry
	Tab      *model.Tab
	Frame    *model.WSFrame
	FrameReq uint64
	Action   *model.Action
}

// Subscription receives live events.
type Subscription struct {
	id     int
	ch     chan Event
	lagged atomic.Bool
	hub    *hub
	once   sync.Once
}

// C is the event channel. It is closed on Close or when the subscriber lags.
func (s *Subscription) C() <-chan Event { return s.ch }

// Lagged reports whether the subscription was dropped for falling behind.
func (s *Subscription) Lagged() bool { return s.lagged.Load() }

// Close unsubscribes.
func (s *Subscription) Close() { s.hub.remove(s) }

type hub struct {
	mu   sync.Mutex
	subs map[int]*Subscription
	next int
}

func (h *hub) subscribe(buf int) *Subscription {
	if buf <= 0 {
		buf = 256
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	s := &Subscription{id: h.next, ch: make(chan Event, buf), hub: h}
	h.subs[s.id] = s
	return s
}

func (h *hub) remove(s *Subscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[s.id]; ok {
		delete(h.subs, s.id)
		s.once.Do(func() { close(s.ch) })
	}
}

func (h *hub) publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, s := range h.subs {
		select {
		case s.ch <- e:
		default:
			s.lagged.Store(true)
			delete(h.subs, id)
			s.once.Do(func() { close(s.ch) })
		}
	}
}
