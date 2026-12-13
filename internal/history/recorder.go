package history

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/store"
)

// Options configure a Recorder.
type Options struct {
	Dir string
	// Static keeps successful scripts, stylesheets, images and fonts too
	// (default: only API calls, documents, WebSockets and failures).
	Static bool
	// MaxBody truncates stored bodies (default 64 KB).
	MaxBody int
	Tool    string
}

// settle is how long a finished request waits before it is written, so its
// bodies (fetched after loadingFinished) are included.
const (
	settle        = 3 * time.Second
	flushInterval = 2 * time.Second
)

var staticTypes = map[string]bool{"script": true, "stylesheet": true, "image": true, "font": true, "media": true, "manifest": true, "texttrack": true}

// Recorder writes the daemon's traffic to a session file.
type Recorder struct {
	o   Options
	st  *store.Store
	rd  *redact.Redactor
	log *slog.Logger

	mu      sync.Mutex
	f       *os.File
	gz      *gzip.Writer
	bw      *bufio.Writer
	sum     Session
	hosts   map[string]int
	pending map[uint64]time.Time
	written map[uint64]bool // recently written IDs, so a sweep can't duplicate them
	closed  bool
	done    chan struct{}
	sub     *store.Subscription
}

// Start creates a new session and records until ctx ends or Close is called.
func Start(ctx context.Context, o Options, st *store.Store, rd *redact.Redactor, log *slog.Logger) (*Recorder, error) {
	if o.MaxBody <= 0 {
		o.MaxBody = 64 << 10
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, err
	}
	now := time.Now()
	id := now.Format("20060102-150405")
	for i := 2; ; i++ {
		if _, err := os.Stat(dataPath(o.Dir, id)); os.IsNotExist(err) {
			break
		}
		id = fmt.Sprintf("%s_%d", now.Format("20060102-150405"), i)
	}
	f, err := os.OpenFile(dataPath(o.Dir, id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	r := &Recorder{o: o, st: st, rd: rd, log: log, f: f, hosts: map[string]int{}, pending: map[uint64]time.Time{}, written: map[uint64]bool{}, done: make(chan struct{})}
	r.bw = bufio.NewWriterSize(f, 64<<10)
	r.gz = gzip.NewWriter(r.bw)
	r.sum = Session{ID: id, Started: now, Updated: now}
	r.write(Record{Type: "meta", Time: now, Meta: &Meta{Tool: o.Tool, Redacted: true}})
	r.flushLocked()
	// Subscribe before returning so nothing recorded after Start is missed.
	r.sub = st.Subscribe(4096)
	go r.run(ctx)
	return r, nil
}

// ID is the session being written.
func (r *Recorder) ID() string { return r.sum.ID }

func (r *Recorder) run(ctx context.Context) {
	defer close(r.done)
	defer func() { r.subscription().Close() }()
	tick := time.NewTicker(flushInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			r.Close()
			return
		case ev, ok := <-r.subscription().C():
			if !ok {
				// Fell behind (a burst of traffic). Resubscribe; requests
				// that finished meanwhile are picked up by the sweep below.
				r.log.Warn("history recorder fell behind; some console entries may be missing")
				r.mu.Lock()
				r.sub = r.st.Subscribe(4096)
				r.mu.Unlock()
				r.sweep()
				continue
			}
			r.onEvent(ev)
		case <-tick.C:
			if r.tick(false) {
				return
			}
		}
	}
}

func (r *Recorder) onEvent(ev store.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	switch ev.Kind {
	case store.KindRequest:
		if q := ev.Request; q != nil && q.State.Terminal() && !r.written[q.ID] {
			if _, ok := r.pending[q.ID]; !ok {
				r.pending[q.ID] = time.Now()
			}
		}
	case store.KindConsole:
		if ev.Console != nil {
			rep := &redact.Report{}
			c := r.rd.Console(*ev.Console, rep)
			r.write(Record{Type: "console", Time: c.Time, Console: &c})
			r.sum.Console++
		}
	case store.KindAction:
		if ev.Action != nil {
			rep := &redact.Report{}
			a := *ev.Action
			a.Target = r.rd.Text(a.Target, "action.target", rep)
			a.Detail = r.rd.Text(a.Detail, "action.detail", rep)
			a.URL = r.rd.URL(a.URL, "action.url", rep)
			r.write(Record{Type: "action", Time: a.Time, Action: &a})
			r.sum.Actions++
		}
	}
}

// sweep queues finished requests that arrived while the subscription lagged.
func (r *Recorder) sweep() {
	items := r.st.All(store.Filter{Since: time.Now().Add(-2 * time.Minute), IncludeCanceled: true})
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range items {
		if q.State.Terminal() && !r.written[q.ID] {
			if _, ok := r.pending[q.ID]; !ok {
				r.pending[q.ID] = time.Now().Add(-settle)
			}
		}
	}
}

// tick writes settled requests and flushes. all=true writes every pending
// request (shutdown). Returns true when the recorder is closed.
func (r *Recorder) tick(all bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return true
	}
	now := time.Now()
	ids := make([]uint64, 0, len(r.pending))
	for id, t := range r.pending {
		if all || now.Sub(t) >= settle {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		delete(r.pending, id)
		r.markWritten(id)
		q, ok := r.st.Get(id)
		if !ok || !r.keep(&q) {
			continue
		}
		rep := &redact.Report{}
		q = r.rd.Request(q, rep)
		truncate(&q.RequestBody, r.o.MaxBody)
		truncate(&q.ResponseBody, r.o.MaxBody)
		r.write(Record{Type: "request", Time: q.StartedAt, Request: &q})
		r.sum.Requests++
		if q.IsError() && !q.IsCanceled() {
			r.sum.Errors++
		}
		if q.Host != "" {
			r.hosts[q.Host]++
		}
	}
	r.flushLocked()
	return false
}

func (r *Recorder) markWritten(id uint64) {
	r.written[id] = true
	if len(r.written) > 20000 {
		for k := range r.written {
			if k+20000 < id {
				delete(r.written, k)
			}
		}
	}
}

func (r *Recorder) keep(q *model.Request) bool {
	if q.IsCanceled() && q.Status == 0 {
		return false
	}
	return r.o.Static || !staticTypes[q.ResourceType] || q.IsError()
}

func truncate(b *model.Body, max int) {
	if len(b.Text) > max {
		b.Text = b.Text[:max]
		b.Truncated = true
	}
}

func (r *Recorder) write(rec Record) {
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	b = append(b, '\n')
	if _, err := r.gz.Write(b); err != nil {
		r.log.Warn("history write failed", "err", err)
	}
}

// flushLocked makes everything written so far readable and updates the
// summary and the active marker.
func (r *Recorder) flushLocked() {
	if err := r.gz.Flush(); err == nil {
		_ = r.bw.Flush()
	}
	r.sum.Updated = time.Now()
	r.sum.Hosts = topHosts(r.hosts, 5)
	if b, err := json.Marshal(r.sum); err == nil {
		tmp := summaryPath(r.o.Dir, r.sum.ID) + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, summaryPath(r.o.Dir, r.sum.ID))
		}
	}
	if !r.closed {
		_ = os.WriteFile(activePath(r.o.Dir, r.sum.ID), []byte(fmt.Sprint(os.Getpid())), 0o600)
	}
}

// Close writes pending requests and finishes the file. Safe to call twice.
func (r *Recorder) Close() {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return
	}
	// Handle events still queued, then pick up finished requests straight
	// from the store in case their events were dropped.
	r.drain()
	r.sweep()
	r.tick(true)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	_ = r.gz.Close()
	_ = r.bw.Flush()
	_ = r.f.Close()
	r.flushLocked()
	_ = os.Remove(activePath(r.o.Dir, r.sum.ID))
}

func (r *Recorder) subscription() *store.Subscription {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sub
}

func (r *Recorder) drain() {
	c := r.subscription().C()
	for {
		select {
		case ev, ok := <-c:
			if !ok {
				return
			}
			r.onEvent(ev)
		default:
			return
		}
	}
}

func topHosts(m map[string]int, n int) []string {
	hosts := make([]string, 0, len(m))
	for h := range m {
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool {
		if m[hosts[i]] != m[hosts[j]] {
			return m[hosts[i]] > m[hosts[j]]
		}
		return hosts[i] < hosts[j]
	})
	if len(hosts) > n {
		hosts = hosts[:n]
	}
	return hosts
}
