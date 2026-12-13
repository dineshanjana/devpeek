package devpeek

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// SlogHandler wraps a slog.Handler: every record still goes to next
// unchanged, and a copy is sent to Devpeek. Records logged with a request's
// context (slog.InfoContext(ctx, …), logger.ErrorContext(r.Context(), …))
// are linked to that request exactly.
//
//	logger := slog.New(devpeek.SlogHandler(slog.NewJSONHandler(os.Stderr, nil)))
//	slog.SetDefault(logger)
func SlogHandler(next slog.Handler, opts ...Option) slog.Handler {
	o := buildOptions(opts)
	return &slogHandler{next: next, client: o.client}
}

type slogHandler struct {
	next   slog.Handler
	client *Client
	attrs  []slog.Attr
	groups []string
}

func (h *slogHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *slogHandler) Handle(ctx context.Context, r slog.Record) error {
	rec := logRecord{Time: r.Time, Level: slogLevel(r.Level), Message: r.Message}
	attrs := map[string]string{}
	prefix := strings.Join(h.groups, ".")
	for _, a := range h.attrs {
		flattenAttr(attrs, prefix, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		flattenAttr(attrs, prefix, a)
		return true
	})
	if len(attrs) > 0 {
		rec.Attrs = attrs
	}
	if rs := fromContext(ctx); rs != nil {
		rs.mu.Lock()
		rec.TraceID, rec.SpanID = rs.TraceID, rs.ID
		rs.mu.Unlock()
	}
	h.client.addLog(rec)
	return h.next.Handle(ctx, r)
}

func (h *slogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	cp := *h
	cp.next = h.next.WithAttrs(as)
	cp.attrs = append(append([]slog.Attr(nil), h.attrs...), as...)
	return &cp
}

func (h *slogHandler) WithGroup(name string) slog.Handler {
	cp := *h
	cp.next = h.next.WithGroup(name)
	cp.groups = append(append([]string(nil), h.groups...), name)
	return &cp
}

func flattenAttr(dst map[string]string, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	key := a.Key
	if prefix != "" {
		key = prefix + "." + key
	}
	if a.Value.Kind() == slog.KindGroup {
		for _, g := range a.Value.Group() {
			flattenAttr(dst, key, g)
		}
		return
	}
	if key == "" {
		return
	}
	dst[key] = fmt.Sprint(a.Value.Any())
}

func slogLevel(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "error"
	case l >= slog.LevelWarn:
		return "warn"
	case l >= slog.LevelInfo:
		return "info"
	}
	return "debug"
}
