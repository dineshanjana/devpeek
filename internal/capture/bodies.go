package capture

import (
	"context"
	"encoding/base64"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dineshanjana/devpeek/internal/cdp"
	"github.com/dineshanjana/devpeek/internal/correlate"
	"github.com/dineshanjana/devpeek/internal/model"
)

// bodyWorker fetches bodies right after requests finish: Chrome evicts
// them from its buffer later (or on navigation), so waiting until someone
// asks would lose them.
func (m *Manager) bodyWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-m.jobs:
			m.fetchBody(ctx, j)
		}
	}
}

func (m *Manager) fetchBody(ctx context.Context, j correlate.BodyJob) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	maxBytes := m.cfg.Capture.MaxBodyKB * 1024

	if j.Kind == correlate.RequestBody {
		var res cdp.GetRequestPostDataResult
		err := m.conn.Send(c, j.SessionID, "Network.getRequestPostData", map[string]any{"requestId": j.CDPRequestID}, &res)
		body := m.makeBody(res.PostData, res.Base64Encoded, "", maxBytes, err)
		m.st.Update(j.ID, func(r *model.Request) { r.RequestBody = body })
		return
	}
	var res cdp.GetResponseBodyResult
	err := m.conn.Send(c, j.SessionID, "Network.getResponseBody", map[string]any{"requestId": j.CDPRequestID}, &res)
	body := m.makeBody(res.Body, res.Base64Encoded, j.MIMEType, maxBytes, err)
	m.st.Update(j.ID, func(r *model.Request) { r.ResponseBody = body })
}

func (m *Manager) makeBody(data string, b64 bool, mime string, maxBytes int, err error) model.Body {
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "No resource with given identifier"):
			return model.Body{State: model.BodyEvicted, Reason: "the browser discarded the body before it could be saved"}
		case strings.Contains(msg, "No data found"):
			return model.Body{State: model.BodyNotAvailable, Reason: "the browser has no data for this body"}
		default:
			return model.Body{State: model.BodyNotAvailable, Reason: msg}
		}
	}
	if data == "" {
		return model.Body{State: model.BodyEmpty}
	}
	if !b64 {
		text, trunc := correlate.TruncateUTF8(data, maxBytes)
		return model.Body{State: model.BodyCaptured, Size: int64(len(data)), Text: text, Truncated: trunc}
	}
	raw, derr := base64.StdEncoding.DecodeString(data)
	if derr != nil {
		return model.Body{State: model.BodyNotAvailable, Reason: "could not decode body"}
	}
	if isTextual(mime) && utf8.Valid(raw) {
		text, trunc := correlate.TruncateUTF8(string(raw), maxBytes)
		return model.Body{State: model.BodyCaptured, Size: int64(len(raw)), Text: text, Truncated: trunc}
	}
	trunc := false
	if len(raw) > maxBytes {
		raw, trunc = raw[:maxBytes], true
	}
	return model.Body{State: model.BodyCaptured, Size: int64(len(data) * 3 / 4), Base64: true,
		Text: base64.StdEncoding.EncodeToString(raw), Truncated: trunc}
}

func isTextual(mime string) bool {
	m := strings.ToLower(mime)
	return strings.HasPrefix(m, "text/") || strings.Contains(m, "json") || strings.Contains(m, "xml") ||
		strings.Contains(m, "javascript") || strings.Contains(m, "x-www-form-urlencoded") ||
		strings.Contains(m, "graphql")
}
