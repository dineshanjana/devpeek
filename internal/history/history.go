// Package history keeps captured traffic on disk across daemon restarts,
// when turned on (history.enabled in config.yaml). Each daemon run is a
// session: an append-only gzip JSON Lines file of redacted records plus a
// small summary file. Readers work without the daemon.
//
// Files are flushed every few seconds, so a crash loses at most the last
// few seconds; a truncated gzip stream is read up to the last flush.
package history

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Record is one line of a session file.
type Record struct {
	Type    string              `json:"type"` // meta, request, console, action
	Time    time.Time           `json:"time"`
	Meta    *Meta               `json:"meta,omitempty"`
	Request *model.Request      `json:"request,omitempty"`
	Console *model.ConsoleEntry `json:"console,omitempty"`
	Action  *model.Action       `json:"action,omitempty"`
}

// Meta is the first record of a session.
type Meta struct {
	Tool     string `json:"tool"`
	Redacted bool   `json:"redacted"`
}

// Session describes one recorded daemon run.
type Session struct {
	ID       string    `json:"id"` // 20261211-151300
	Name     string    `json:"name,omitempty"`
	Started  time.Time `json:"started"`
	Updated  time.Time `json:"updated"`
	Requests int       `json:"requests"`
	Errors   int       `json:"errors"`
	Console  int       `json:"console"`
	Actions  int       `json:"actions"`
	Hosts    []string  `json:"hosts,omitempty"`
	Size     int64     `json:"size"`
	Active   bool      `json:"active,omitempty"` // the running daemon is writing it
}

const (
	dataExt    = ".jsonl.gz"
	summaryExt = ".json"
	nameExt    = ".name"
	lockExt    = ".active"

	activeWindow = 30 * time.Second
)

func dataPath(dir, id string) string    { return filepath.Join(dir, id+dataExt) }
func summaryPath(dir, id string) string { return filepath.Join(dir, id+summaryExt) }
func namePath(dir, id string) string    { return filepath.Join(dir, id+nameExt) }
func activePath(dir, id string) string  { return filepath.Join(dir, id+lockExt) }

// List returns the sessions, newest first.
func List(dir string) ([]Session, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, dataExt) {
			continue
		}
		id := strings.TrimSuffix(name, dataExt)
		out = append(out, load(dir, id))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out, nil
}

func load(dir, id string) Session {
	s := Session{ID: id}
	if b, err := os.ReadFile(summaryPath(dir, id)); err == nil {
		_ = json.Unmarshal(b, &s)
		s.ID = id
	}
	if s.Started.IsZero() {
		if t, err := time.ParseInLocation("20060102-150405", strings.SplitN(id, "_", 2)[0], time.Local); err == nil {
			s.Started = t
		}
	}
	if b, err := os.ReadFile(namePath(dir, id)); err == nil {
		s.Name = strings.TrimSpace(string(b))
	}
	if st, err := os.Stat(dataPath(dir, id)); err == nil {
		s.Size = st.Size()
		if s.Updated.IsZero() {
			s.Updated = st.ModTime()
		}
	}
	// The recorder touches the marker on every flush (every few seconds).
	if st, err := os.Stat(activePath(dir, id)); err == nil && time.Since(st.ModTime()) < activeWindow {
		s.Active = true
	}
	return s
}

// Resolve finds a session by ID, ID prefix, name, or "last" / "latest".
func Resolve(dir, key string) (Session, error) {
	all, err := List(dir)
	if err != nil {
		return Session{}, err
	}
	if len(all) == 0 {
		return Session{}, errors.New("no history sessions yet (turn on history.enabled in config.yaml)")
	}
	key = strings.TrimSpace(key)
	if key == "" || key == "last" || key == "latest" {
		return all[0], nil
	}
	var hits []Session
	for _, s := range all {
		switch {
		case s.ID == key || strings.EqualFold(s.Name, key):
			return s, nil
		case strings.HasPrefix(s.ID, key):
			hits = append(hits, s)
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	if len(hits) > 1 {
		return Session{}, fmt.Errorf("%q matches %d sessions; use more of the ID", key, len(hits))
	}
	return Session{}, fmt.Errorf("no session %q (see: devpeek history)", key)
}

// Rename sets a session's name ("" removes it).
func Rename(dir, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		err := os.Remove(namePath(dir, id))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if strings.ContainsAny(name, "\r\n") || len(name) > 100 {
		return errors.New("a name is one line of at most 100 characters")
	}
	all, _ := List(dir)
	for _, s := range all {
		if s.ID != id && strings.EqualFold(s.Name, name) {
			return fmt.Errorf("session %s is already called %q", s.ID, s.Name)
		}
	}
	return os.WriteFile(namePath(dir, id), []byte(name+"\n"), 0o600)
}

// Remove deletes a session's files. The active session can't be removed.
func Remove(dir string, s Session) error {
	if s.Active {
		return fmt.Errorf("session %s is being recorded; stop Devpeek first", s.ID)
	}
	var errs []error
	for _, p := range []string{dataPath(dir, s.ID), summaryPath(dir, s.ID), namePath(dir, s.ID), activePath(dir, s.ID)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Read streams a session's records. A truncated file (the daemon is still
// writing, or crashed) is read up to its last complete record.
func Read(dir, id string, fn func(Record) bool) error {
	f, err := os.Open(dataPath(dir, id))
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil // nothing flushed yet
		}
		return fmt.Errorf("%s: %w", id, err)
	}
	defer zr.Close()
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if !fn(r) {
			return nil
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: %w", id, err)
	}
	return nil
}

// Requests returns a session's requests, oldest first.
func Requests(dir, id string) ([]model.Request, error) {
	var out []model.Request
	err := Read(dir, id, func(r Record) bool {
		if r.Type == "request" && r.Request != nil {
			out = append(out, *r.Request)
		}
		return true
	})
	return out, err
}

// SearchOptions filter Search.
type SearchOptions struct {
	Text     string    // URL or body contains (case-insensitive)
	Method   string    // exact, case-insensitive
	Status   string    // 500, 5xx, 4xx, failed, error
	Session  string    // one session (ID, prefix or name)
	Since    time.Time // sessions updated after this
	Limit    int       // newest N hits (default 50)
	MaxBytes int64     // stop after reading this much compressed data (0 = 2 GB)
}

// Hit is a matching request.
type Hit struct {
	Session Session       `json:"session"`
	Request model.Request `json:"request"`
	Where   string        `json:"where,omitempty"` // url, request body, response body
}

// Search finds requests across sessions, newest session first.
func Search(dir string, o SearchOptions) ([]Hit, error) {
	if o.Limit <= 0 {
		o.Limit = 50
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = 2 << 30
	}
	var sessions []Session
	if o.Session != "" {
		s, err := Resolve(dir, o.Session)
		if err != nil {
			return nil, err
		}
		sessions = []Session{s}
	} else {
		all, err := List(dir)
		if err != nil {
			return nil, err
		}
		sessions = all
	}
	text := strings.ToLower(o.Text)
	var hits []Hit
	var read int64
	for _, s := range sessions {
		if !o.Since.IsZero() && s.Updated.Before(o.Since) {
			continue
		}
		if read > o.MaxBytes {
			break
		}
		read += s.Size
		var sessHits []Hit
		err := Read(dir, s.ID, func(r Record) bool {
			if r.Type != "request" || r.Request == nil {
				return true
			}
			q := r.Request
			if o.Method != "" && !strings.EqualFold(q.Method, o.Method) {
				return true
			}
			if o.Status != "" && !statusMatches(q, o.Status) {
				return true
			}
			where := ""
			if text != "" {
				switch {
				case strings.Contains(strings.ToLower(q.URL), text):
					where = "url"
				case strings.Contains(strings.ToLower(q.RequestBody.Text), text):
					where = "request body"
				case strings.Contains(strings.ToLower(q.ResponseBody.Text), text):
					where = "response body"
				default:
					return true
				}
			}
			sessHits = append(sessHits, Hit{Session: s, Request: *q, Where: where})
			return true
		})
		if err != nil {
			return hits, err
		}
		// newest first within the session
		for i := len(sessHits) - 1; i >= 0 && len(hits) < o.Limit; i-- {
			hits = append(hits, sessHits[i])
		}
		if len(hits) >= o.Limit {
			break
		}
	}
	return hits, nil
}

func statusMatches(r *model.Request, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	switch want {
	case "failed":
		return r.State == model.StateFailed
	case "error", "errors":
		return r.IsError()
	}
	if len(want) == 3 && strings.HasSuffix(want, "xx") && want[0] >= '1' && want[0] <= '5' {
		lo := int(want[0]-'0') * 100
		return r.Status >= lo && r.Status < lo+100
	}
	return fmt.Sprint(r.Status) == want
}

// Prune removes sessions older than maxAge, then the oldest sessions until
// the total size is under maxBytes. The active session is kept.
func Prune(dir string, maxAge time.Duration, maxBytes int64) (removed []string, err error) {
	all, err := List(dir)
	if err != nil {
		return nil, err
	}
	var total int64
	for _, s := range all {
		total += s.Size
	}
	// oldest first
	for i := len(all) - 1; i >= 0; i-- {
		s := all[i]
		if s.Active {
			continue
		}
		tooOld := maxAge > 0 && time.Since(s.Updated) > maxAge
		tooBig := maxBytes > 0 && total > maxBytes
		if !tooOld && !tooBig {
			continue
		}
		if err := Remove(dir, s); err != nil {
			return removed, err
		}
		total -= s.Size
		removed = append(removed, s.ID)
	}
	return removed, nil
}
