package correlate

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/cdp"
	"github.com/dineshanjana/devpeek/internal/model"
)

// MaxFrameChars caps the stored payload of one WebSocket frame.
const MaxFrameChars = 16 << 10

type wsEntry struct {
	id        uint64 // 0 until the record is created (at the handshake)
	session   string
	url       string
	initiator *cdp.NetInitiator
	createdAt time.Time
	// Frame timestamps are monotonic seconds; wallOffset converts them.
	startTS    float64
	wallOffset time.Duration
	hasOffset  bool
	ignored    bool
}

func (w *wsEntry) wall(ts float64, now time.Time) time.Time {
	if !w.hasOffset || ts <= 0 {
		return now
	}
	return time.Unix(0, int64(ts*1e9)).Add(w.wallOffset)
}

// devSockets are dev-server live-reload sockets, recognised by subprotocol.
var devSocketProtocols = []string{"vite-hmr", "vite-ping", "webpack-hmr"}

func (c *Correlator) handleWebSocket(ev cdp.Event) bool {
	var err error
	switch ev.Method {
	case "Network.webSocketCreated":
		var p cdp.WebSocketCreated
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			k := key(ev.SessionID, p.RequestID)
			c.sockets[k] = &wsEntry{session: ev.SessionID, url: p.URL, initiator: p.Initiator,
				createdAt: c.opts.Now(), ignored: c.isIgnored(p.URL)}
		}
	case "Network.webSocketWillSendHandshakeRequest":
		var p cdp.WebSocketWillSendHandshakeRequest
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.wsHandshakeRequest(ev.SessionID, &p)
		}
	case "Network.webSocketHandshakeResponseReceived":
		var p cdp.WebSocketHandshakeResponseReceived
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.wsHandshakeResponse(ev.SessionID, &p)
		}
	case "Network.webSocketFrameSent", "Network.webSocketFrameReceived":
		var p cdp.WebSocketFrame
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			dir := "received"
			if ev.Method == "Network.webSocketFrameSent" {
				dir = "sent"
			}
			c.wsFrame(ev.SessionID, &p, dir)
		}
	case "Network.webSocketFrameError":
		var p cdp.WebSocketFrameError
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			if w := c.socket(ev.SessionID, p.RequestID); w != nil && !w.ignored {
				c.st.AddFrame(w.id, model.WSFrame{Time: w.wall(p.Timestamp, c.opts.Now()), Direction: "received", Error: p.ErrorMessage})
			}
		}
	case "Network.webSocketClosed":
		var p cdp.WebSocketClosed
		if err = json.Unmarshal(ev.Params, &p); err == nil {
			c.wsClosed(ev.SessionID, &p)
		}
	default:
		return false
	}
	return true
}

// socket returns the entry, creating its record first if needed.
func (c *Correlator) socket(sess, reqID string) *wsEntry {
	w := c.sockets[key(sess, reqID)]
	if w == nil || w.ignored {
		return w
	}
	if w.id == 0 {
		c.createSocketRecord(w, nil, c.opts.Now())
	}
	return w
}

func (c *Correlator) createSocketRecord(w *wsEntry, headers model.Headers, started time.Time) {
	tab := c.opts.TabOf(w.session)
	rec := model.Request{
		TabID: tab, SessionID: w.session, NavigationID: c.opts.NavigationOf(tab),
		State: model.StatePending, StartedAt: started, Method: "GET", ResourceType: "websocket",
		RequestHeaders: headers,
	}
	if w.initiator != nil {
		rec.Initiator = convertInitiator(*w.initiator)
	}
	setURL(&rec, w.url)
	w.id = c.st.Add(rec)
}

func (c *Correlator) wsHandshakeRequest(sess string, p *cdp.WebSocketWillSendHandshakeRequest) {
	w := c.sockets[key(sess, p.RequestID)]
	if w == nil || w.ignored {
		return
	}
	now := c.opts.Now()
	started := wallTime(p.WallTime, now)
	if p.WallTime > 0 && p.Timestamp > 0 {
		w.wallOffset = started.Sub(time.Unix(0, int64(p.Timestamp*1e9)))
		w.hasOffset = true
	}
	w.startTS = p.Timestamp
	h := convertHeaders(p.Request.Headers)
	if proto := strings.ToLower(headerValue(h, "sec-websocket-protocol")); proto != "" {
		for _, dev := range devSocketProtocols {
			if strings.Contains(proto, dev) {
				w.ignored = true
				return
			}
		}
	}
	if w.id == 0 {
		c.createSocketRecord(w, h, started)
		return
	}
	c.st.Update(w.id, func(r *model.Request) { r.RequestHeaders = h })
}

func (c *Correlator) wsHandshakeResponse(sess string, p *cdp.WebSocketHandshakeResponseReceived) {
	w := c.socket(sess, p.RequestID)
	if w == nil || w.ignored {
		return
	}
	resp := convertHeaders(p.Response.Headers)
	reqH := convertHeaders(p.Response.RequestHeaders)
	c.st.Update(w.id, func(r *model.Request) {
		r.Status, r.StatusText = p.Response.Status, p.Response.StatusText
		r.ResponseHeaders = resp
		if len(reqH) > 0 {
			r.RequestHeaders = reqH
		}
		if w.startTS > 0 && p.Timestamp > w.startTS {
			r.DurationMs = round2((p.Timestamp - w.startTS) * 1000)
		}
		if p.Response.Status == 101 {
			r.State = model.StateResponded // open
		} else {
			r.State = model.StateFailed
			r.Failure = &model.Failure{ErrorText: "WebSocket handshake rejected"}
		}
	})
}

func (c *Correlator) wsFrame(sess string, p *cdp.WebSocketFrame, dir string) {
	w := c.socket(sess, p.RequestID)
	if w == nil || w.ignored {
		return
	}
	op := int(p.Response.Opcode)
	f := model.WSFrame{Time: w.wall(p.Timestamp, c.opts.Now()), Direction: dir, Opcode: op}
	payload := p.Response.PayloadData
	if op == 1 {
		f.Size = len(payload)
		f.Text, f.Truncated = TruncateUTF8(payload, MaxFrameChars)
	} else {
		// Binary (and control) payloads arrive base64-encoded.
		f.Size = len(payload) * 3 / 4
		f.Base64 = payload != ""
		if len(payload) > MaxFrameChars {
			payload, f.Truncated = payload[:MaxFrameChars-MaxFrameChars%4], true
		}
		f.Text = payload
	}
	c.st.AddFrame(w.id, f)
}

func (c *Correlator) wsClosed(sess string, p *cdp.WebSocketClosed) {
	k := key(sess, p.RequestID)
	w := c.sockets[k]
	delete(c.sockets, k)
	if w == nil || w.ignored || w.id == 0 {
		return
	}
	c.st.Update(w.id, func(r *model.Request) {
		if w.startTS > 0 && p.Timestamp > w.startTS {
			r.DurationMs = round2((p.Timestamp - w.startTS) * 1000)
		}
		switch {
		case r.State == model.StateFailed:
		case r.Status == 0:
			r.State = model.StateFailed
			r.Failure = &model.Failure{ErrorText: "WebSocket connection failed (no handshake response)"}
		default:
			r.State = model.StateFinished
		}
	})
}

// closeSessionSockets marks a closed tab's open sockets as finished.
func (c *Correlator) closeSessionSockets(sess string) {
	for k, w := range c.sockets {
		if w.session != sess {
			continue
		}
		delete(c.sockets, k)
		if w.ignored || w.id == 0 {
			continue
		}
		c.st.Update(w.id, func(r *model.Request) {
			if !r.State.Terminal() {
				r.State = model.StateFinished
				if r.Status == 0 {
					r.State = model.StateFailed
					r.Failure = &model.Failure{ErrorText: "tab closed", Canceled: true}
				}
			}
		})
	}
}
