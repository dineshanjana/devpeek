// Package traffic loads captured API requests (with bodies) for the
// generators: from the running daemon (redacted unless asked otherwise)
// or from a saved snapshot, so they also work offline.
package traffic

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/client"
	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/history"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/snapshot"
)

// Query selects traffic.
type Query struct {
	Host     string // host contains
	URL      string // URL contains
	Since    string // 5m, 1h, RFC 3339
	Tab      string
	Snapshot string // load this saved snapshot instead of the daemon
	Session  string // load this history session instead of the daemon
	Reveal   bool   // unredacted (local CLI only; never from MCP)
}

// Result is the loaded traffic.
type Result struct {
	Requests []model.Request // oldest first
	Source   string          // "devpeek (live)" or "snapshot before"
	Redacted bool
	live     *client.Client
}

// Load fetches fetch/XHR requests with their bodies.
func Load(ctx context.Context, q Query) (*Result, error) {
	if q.Snapshot != "" && q.Session != "" {
		return nil, fmt.Errorf("use --snapshot or --session, not both")
	}
	if q.Snapshot != "" {
		return loadSnapshot(q)
	}
	if q.Session != "" {
		return loadSession(q)
	}
	c, err := client.New()
	if err != nil {
		return nil, err
	}
	v := url.Values{"format": {"json"}, "type": {"fetch,xhr"}}
	for k, val := range map[string]string{"host": q.Host, "url": q.URL, "since": q.Since, "tab": q.Tab} {
		if val != "" {
			v.Set(k, val)
		}
	}
	if q.Reveal {
		v.Set("reveal", "true")
	}
	var out struct {
		Requests []struct {
			Request model.Request `json:"request"`
		} `json:"requests"`
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := c.Get(ctx, "/v1/export", v, &out); err != nil {
		return nil, err
	}
	res := &Result{Source: "devpeek (live capture)", Redacted: !q.Reveal, live: c}
	for _, r := range out.Requests {
		res.Requests = append(res.Requests, r.Request)
	}
	return res, nil
}

func loadSession(q Query) (*Result, error) {
	if q.Reveal {
		return nil, fmt.Errorf("history sessions are stored redacted; --reveal needs the live capture")
	}
	dir := config.HistoryDir()
	s, err := history.Resolve(dir, q.Session)
	if err != nil {
		return nil, err
	}
	reqs, err := history.Requests(dir, s.ID)
	if err != nil {
		return nil, err
	}
	label := "history session " + s.ID
	if s.Name != "" {
		label += " (" + s.Name + ")"
	}
	return filterLoaded(q, reqs, label, true)
}

func loadSnapshot(q Query) (*Result, error) {
	st := snapshot.Store{Dir: filepath.Join(config.Dir(), "snapshots")}
	snap, err := st.Load(q.Snapshot)
	if err != nil {
		return nil, err
	}
	return filterLoaded(q, snap.Requests, "snapshot "+q.Snapshot, snap.Redacted)
}

// filterLoaded applies the query to requests loaded from disk.
func filterLoaded(q Query, reqs []model.Request, source string, redacted bool) (*Result, error) {
	var since time.Time
	var err error
	if q.Since != "" {
		if since, err = api.ParseSince(q.Since); err != nil {
			return nil, err
		}
	}
	res := &Result{Source: source, Redacted: redacted}
	for _, r := range reqs {
		switch {
		case r.ResourceType != "fetch" && r.ResourceType != "xhr":
		case q.Host != "" && !strings.Contains(r.Host, q.Host):
		case q.URL != "" && !strings.Contains(r.URL, q.URL):
		case q.Tab != "" && !strings.HasPrefix(r.TabID, q.Tab):
		case !since.IsZero() && r.StartedAt.Before(since):
		default:
			res.Requests = append(res.Requests, r)
		}
	}
	return res, nil
}

// Find returns the requests with the given IDs, in the order given.
func (r *Result) Find(ids []uint64) ([]model.Request, error) {
	by := map[uint64]int{}
	for i := range r.Requests {
		by[r.Requests[i].ID] = i
	}
	var out []model.Request
	for _, id := range ids {
		i, ok := by[id]
		if !ok {
			return nil, fmt.Errorf("request #%d not found among captured fetch/XHR requests (it may be another type, or dropped from memory)", id)
		}
		out = append(out, r.Requests[i])
	}
	return out, nil
}

// ServedBy asks the daemon which backend handler served the newest
// request of each endpoint ("METHOD /pattern" -> "file.go:12 (func)").
// It returns nothing for snapshots or when no backend is connected.
func (r *Result) ServedBy(ctx context.Context, max int) map[string]string {
	out := map[string]string{}
	if r.live == nil {
		return out
	}
	newest := map[string]uint64{}
	for i := range r.Requests {
		q := &r.Requests[i]
		newest[q.Method+" "+endpoints.Pattern(q.Path)] = q.ID
	}
	n := 0
	for label, id := range newest {
		if n >= max {
			break
		}
		n++
		var d api.DetailResponse
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := r.live.Get(cctx, "/v1/requests/"+strconv.FormatUint(id, 10), url.Values{"bodies": {"false"}, "max_backend_logs": {"0"}}, &d)
		cancel()
		if err == nil && d.Backend != nil && d.Backend.ServedBy != "" {
			out[label] = d.Backend.ServedBy
		}
	}
	return out
}

// ParseIDs parses "9", "#9" and "9,12".
func ParseIDs(args []string) ([]uint64, error) {
	var out []uint64
	for _, a := range args {
		for _, p := range strings.Split(a, ",") {
			p = strings.TrimPrefix(strings.TrimSpace(p), "#")
			if p == "" {
				continue
			}
			n, err := strconv.ParseUint(p, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%q is not a request ID", p)
			}
			out = append(out, n)
		}
	}
	return out, nil
}
