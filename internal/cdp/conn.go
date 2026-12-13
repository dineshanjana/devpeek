// Package cdp is a minimal Chrome DevTools Protocol client: a WebSocket
// transport with flat-session support, request/response matching and an
// event stream. Only the small set of protocol types Devpeek uses are
// modelled (see types.go).
package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/coder/websocket"
)

// Event is a CDP event. SessionID is empty for browser-level events.
type Event struct {
	SessionID string
	Method    string
	Params    json.RawMessage
}

// Error is a protocol error returned by the browser.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

func (e *Error) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("cdp error %d: %s (%s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

// ErrClosed is returned when the connection is closed.
var ErrClosed = errors.New("cdp: connection closed")

type message struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *Error          `json:"error,omitempty"`
}

type response struct {
	result json.RawMessage
	err    error
}

// Conn is a CDP connection to a browser endpoint.
type Conn struct {
	ws      *websocket.Conn
	nextID  atomic.Int64
	writeMu sync.Mutex

	mu      sync.Mutex
	pending map[int64]chan response

	events chan Event
	done   chan struct{}
	err    error
}

// Dial connects to a browser WebSocket endpoint
// (ws://127.0.0.1:PORT/devtools/browser/ID).
func Dial(ctx context.Context, wsURL string) (*Conn, error) {
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to browser: %w", err)
	}
	// Response bodies can be large; the protocol has no streaming for them.
	// Devpeek only asks for bodies under the configured cap, but a single
	// oversized message must not kill the whole connection.
	ws.SetReadLimit(1 << 30)
	c := &Conn{
		ws:      ws,
		pending: map[int64]chan response{},
		events:  make(chan Event, 16384),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// Events returns the event stream. It is closed when the connection ends.
func (c *Conn) Events() <-chan Event { return c.events }

// Done is closed when the connection ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns the reason the connection ended, if it has.
func (c *Conn) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// Close closes the connection.
func (c *Conn) Close() error {
	return c.ws.Close(websocket.StatusNormalClosure, "")
}

func (c *Conn) readLoop() {
	defer close(c.events)
	var err error
	defer func() {
		c.mu.Lock()
		c.err = err
		for id, ch := range c.pending {
			ch <- response{err: ErrClosed}
			delete(c.pending, id)
		}
		c.mu.Unlock()
		close(c.done)
	}()
	ctx := context.Background()
	for {
		var data []byte
		_, data, err = c.ws.Read(ctx)
		if err != nil {
			return
		}
		var msg message
		if jerr := json.Unmarshal(data, &msg); jerr != nil {
			continue
		}
		if msg.ID != 0 {
			c.mu.Lock()
			ch, ok := c.pending[msg.ID]
			delete(c.pending, msg.ID)
			c.mu.Unlock()
			if ok {
				if msg.Error != nil {
					ch <- response{err: msg.Error}
				} else {
					ch <- response{result: msg.Result}
				}
			}
			continue
		}
		if msg.Method != "" {
			// Blocking send: the consumer must never call Send from the
			// goroutine that drains Events, or the connection deadlocks.
			c.events <- Event{SessionID: msg.SessionID, Method: msg.Method, Params: msg.Params}
		}
	}
}

// Send calls a CDP method and decodes the result into out (which may be
// nil). sessionID selects a flat session; empty means the browser target.
func (c *Conn) Send(ctx context.Context, sessionID, method string, params, out any) error {
	id := c.nextID.Add(1)
	msg := message{ID: id, Method: method, SessionID: sessionID}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		msg.Params = raw
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	ch := make(chan response, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return ErrClosed
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()

	c.writeMu.Lock()
	err = c.ws.Write(ctx, websocket.MessageText, data)
	c.writeMu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("%s: %w", method, err)
	}

	select {
	case r := <-ch:
		if r.err != nil {
			return fmt.Errorf("%s: %w", method, r.err)
		}
		if out != nil && len(r.result) > 0 {
			return json.Unmarshal(r.result, out)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("%s: %w", method, ctx.Err())
	}
}
