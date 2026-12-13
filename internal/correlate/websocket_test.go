package correlate

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/cdp"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/store"
)

func TestWebSocketLifecycle(t *testing.T) {
	st := store.New(store.Limits{})
	c := New(st, Options{IgnoreURLs: []string{"*/_next/webpack-hmr*"}})
	send := func(method string, p any) {
		b, _ := json.Marshal(p)
		c.Handle(cdp.Event{SessionID: "S", Method: method, Params: b})
	}
	// App socket.
	send("Network.webSocketCreated", map[string]any{"requestId": "w1", "url": "ws://localhost:8080/live"})
	send("Network.webSocketWillSendHandshakeRequest", map[string]any{"requestId": "w1", "timestamp": 10.0, "wallTime": 1800000000.0,
		"request": map[string]any{"headers": map[string]any{"Cookie": "sid=1"}}})
	send("Network.webSocketHandshakeResponseReceived", map[string]any{"requestId": "w1", "timestamp": 10.02,
		"response": map[string]any{"status": 101, "statusText": "Switching Protocols", "headers": map[string]any{"Upgrade": "websocket"}}})
	send("Network.webSocketFrameSent", map[string]any{"requestId": "w1", "timestamp": 11.0,
		"response": map[string]any{"opcode": 1, "mask": true, "payloadData": `{"type":"subscribe"}`}})
	send("Network.webSocketFrameReceived", map[string]any{"requestId": "w1", "timestamp": 11.5,
		"response": map[string]any{"opcode": 1, "payloadData": strings.Repeat("x", MaxFrameChars+10)}})
	send("Network.webSocketFrameReceived", map[string]any{"requestId": "w1", "timestamp": 12.0,
		"response": map[string]any{"opcode": 2, "payloadData": "AAEC"}})
	send("Network.webSocketFrameError", map[string]any{"requestId": "w1", "timestamp": 12.5, "errorMessage": "invalid UTF-8"})

	r, _ := st.Get(1)
	if r.ResourceType != "websocket" || r.Status != 101 || r.State != model.StateResponded || r.RequestHeaders["Cookie"] != "sid=1" {
		t.Fatalf("open socket = %+v", r)
	}
	frames, total, stats := st.Frames(1, 0, "", 0)
	if total != 4 || stats.Sent != 1 || stats.Received != 2 || stats.Errors != 1 {
		t.Fatalf("frames=%d stats=%+v", total, stats)
	}
	if frames[0].Text != `{"type":"subscribe"}` || frames[0].Direction != "sent" || frames[0].Time.Unix() != 1800000001 {
		t.Errorf("first frame = %+v", frames[0])
	}
	if !frames[1].Truncated || len(frames[1].Text) != MaxFrameChars || frames[1].Size != MaxFrameChars+10 {
		t.Errorf("long frame not truncated: size=%d len=%d", frames[1].Size, len(frames[1].Text))
	}
	if !frames[2].Base64 || frames[2].Size != 3 || frames[3].Error != "invalid UTF-8" {
		t.Errorf("binary/error frames = %+v %+v", frames[2], frames[3])
	}
	if got, _, _ := st.Frames(1, 0, "sent", 0); len(got) != 1 {
		t.Errorf("direction filter: %d", len(got))
	}
	send("Network.webSocketClosed", map[string]any{"requestId": "w1", "timestamp": 20.0})
	r, _ = st.Get(1)
	if r.State != model.StateFinished || r.DurationMs != 10000 {
		t.Errorf("closed socket = state %s dur %v", r.State, r.DurationMs)
	}

	// Dev-server sockets are ignored, by URL or by subprotocol.
	send("Network.webSocketCreated", map[string]any{"requestId": "hmr", "url": "ws://localhost:3000/_next/webpack-hmr?id=1"})
	send("Network.webSocketFrameReceived", map[string]any{"requestId": "hmr", "timestamp": 1, "response": map[string]any{"opcode": 1, "payloadData": "{}"}})
	send("Network.webSocketCreated", map[string]any{"requestId": "vite", "url": "ws://localhost:5173/?token=x"})
	send("Network.webSocketWillSendHandshakeRequest", map[string]any{"requestId": "vite", "timestamp": 1.0, "wallTime": 1800000000.0,
		"request": map[string]any{"headers": map[string]any{"Sec-WebSocket-Protocol": "vite-hmr"}}})
	send("Network.webSocketFrameReceived", map[string]any{"requestId": "vite", "timestamp": 2, "response": map[string]any{"opcode": 1, "payloadData": "{}"}})
	if n := st.Stats().Requests; n != 1 {
		t.Errorf("dev sockets should be ignored, store has %d requests", n)
	}

	// A socket that never got a handshake response fails on close.
	send("Network.webSocketCreated", map[string]any{"requestId": "w2", "url": "ws://localhost:9999/down"})
	send("Network.webSocketWillSendHandshakeRequest", map[string]any{"requestId": "w2", "timestamp": 1.0, "wallTime": 1800000000.0,
		"request": map[string]any{"headers": map[string]any{}}})
	send("Network.webSocketClosed", map[string]any{"requestId": "w2", "timestamp": 1.5})
	r, _ = st.Get(2)
	if r.State != model.StateFailed || r.Failure == nil {
		t.Errorf("failed socket = %+v", r)
	}
}
