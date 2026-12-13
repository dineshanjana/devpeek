package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/snapdiff"
	"github.com/dineshanjana/devpeek/internal/snapshot"
	"github.com/dineshanjana/devpeek/internal/store"
	"github.com/dineshanjana/devpeek/internal/version"
)

// snapshotBodyChars caps each saved body so snapshots stay small.
const snapshotBodyChars = 64 << 10

// SaveSnapshotRequest is the body of POST /v1/snapshots.
type SaveSnapshotRequest struct {
	Name      string `json:"name"`
	Note      string `json:"note,omitempty"`
	Since     string `json:"since,omitempty"`
	Host      string `json:"host,omitempty"`
	Tab       string `json:"tab,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

func (s *Server) snapshots() snapshot.Store { return snapshot.Store{Dir: s.SnapshotDir} }

func (s *Server) saveSnapshot(w http.ResponseWriter, r *http.Request) {
	var req SaveSnapshotRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := snapshot.ValidName(req.Name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st := s.snapshots()
	if st.Exists(req.Name) && !req.Overwrite {
		writeErr(w, http.StatusConflict, fmt.Sprintf("snapshot %q already exists (use --force to replace it)", req.Name))
		return
	}
	since, err := ParseSince(req.Since)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f := store.Filter{Host: req.Host, Tab: req.Tab, Since: since}
	recs := s.St.All(f)
	snap := &snapshot.Snapshot{Name: req.Name, Note: req.Note, CreatedAt: time.Now(), Version: version.Version,
		Host: req.Host, Tab: req.Tab, Since: since, LastID: s.St.Stats().NewestID, DaemonStarted: s.StartedAt, Redacted: true,
		Requests: make([]model.Request, 0, len(recs))}
	for _, rec := range recs {
		d, ok := s.Detail(r.Context(), rec.ID, DetailOptions{Bodies: true, MaxBody: snapshotBodyChars, Source: false})
		if !ok {
			continue
		}
		it := d.Item
		it.Initiator = nil // stacks aren't needed for diffs and are large
		snap.Requests = append(snap.Requests, it)
	}
	console, _ := s.St.Console(since, req.Tab, 0)
	snap.ConsoleErrors = countErrors(console)
	path, err := st.Save(snap)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snapshot.Info{Name: snap.Name, Note: snap.Note, CreatedAt: snap.CreatedAt,
		Requests: len(snap.Requests), Host: snap.Host, Path: path})
}

func countErrors(c []model.ConsoleEntry) int {
	n := 0
	for _, e := range c {
		if e.Level == "error" {
			n++
		}
	}
	return n
}

func (s *Server) listSnapshots(w http.ResponseWriter, r *http.Request) {
	list, err := s.snapshots().List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list, "dir": s.SnapshotDir})
}

func (s *Server) deleteSnapshot(w http.ResponseWriter, r *http.Request) {
	if err := s.snapshots().Delete(r.PathValue("name")); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, snapshot.ErrNotFound) {
			code = http.StatusNotFound
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// Diff compares snapshot `before` with snapshot `after`, or with the
// traffic captured since `before` was saved when after is "" or "now".
func (s *Server) Diff(r *http.Request, before, after string) (*snapdiff.Result, int, error) {
	st := s.snapshots()
	b, err := st.Load(before)
	if err != nil {
		if errors.Is(err, snapshot.ErrNotFound) {
			return nil, http.StatusNotFound, err
		}
		return nil, http.StatusBadRequest, err
	}
	var afterReqs []model.Request
	afterConsole := 0
	afterName := after
	if after == "" || strings.EqualFold(after, "now") {
		afterName = "now (since " + b.CreatedAt.Local().Format("15:04:05") + ")"
		f := store.Filter{Host: b.Host, Tab: b.Tab, AfterID: b.LastID}
		if !b.DaemonStarted.Equal(s.StartedAt) {
			// Saved by an earlier daemon run: its request IDs mean nothing
			// now, so compare by time instead.
			f.AfterID, f.Since = 0, b.CreatedAt
		}
		recs := s.St.All(f)
		afterReqs = make([]model.Request, 0, len(recs))
		for _, rec := range recs {
			if d, ok := s.Detail(r.Context(), rec.ID, DetailOptions{Bodies: true, MaxBody: snapshotBodyChars, Source: false}); ok {
				afterReqs = append(afterReqs, d.Item)
			}
		}
		console, _ := s.St.Console(b.CreatedAt, b.Tab, 0)
		afterConsole = countErrors(console)
	} else {
		a, err := st.Load(after)
		if err != nil {
			if errors.Is(err, snapshot.ErrNotFound) {
				return nil, http.StatusNotFound, err
			}
			return nil, http.StatusBadRequest, err
		}
		afterReqs, afterConsole = a.Requests, a.ConsoleErrors
	}
	res := snapdiff.Compare(before, afterName, b.Requests, afterReqs, b.ConsoleErrors, afterConsole)
	return &res, http.StatusOK, nil
}

func (s *Server) diff(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	before := q.Get("before")
	if before == "" {
		writeErr(w, http.StatusBadRequest, "before is required (a snapshot name)")
		return
	}
	res, code, err := s.Diff(r, before, q.Get("after"))
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
