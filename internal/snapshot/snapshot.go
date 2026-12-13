// Package snapshot saves named, redacted copies of captured traffic to
// ~/.devpeek/snapshots so they can be compared later ("before" and
// "after" a fix) and survive daemon restarts.
package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Snapshot is a saved set of requests.
type Snapshot struct {
	Name      string    `json:"name"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Version   string    `json:"devpeek_version"`
	Host      string    `json:"host,omitempty"` // filter used when saving
	Tab       string    `json:"tab,omitempty"`
	Since     time.Time `json:"since,omitempty"`
	LastID    uint64    `json:"last_request_id"` // newest request ID when saved
	// DaemonStarted identifies the daemon run that saved the snapshot.
	// Request IDs restart with every run, so LastID only applies to it.
	DaemonStarted time.Time       `json:"daemon_started,omitempty"`
	ConsoleErrors int             `json:"console_errors"`
	Redacted      bool            `json:"redacted"`
	Requests      []model.Request `json:"requests"`
}

// Info is the list view of a snapshot.
type Info struct {
	Name      string    `json:"name"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Requests  int       `json:"requests"`
	Host      string    `json:"host,omitempty"`
	Path      string    `json:"path"`
	SizeBytes int64     `json:"size_bytes"`
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidName checks a snapshot name.
func ValidName(name string) error {
	if !nameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid snapshot name %q: use letters, digits, '.', '_' or '-' (max 64)", name)
	}
	return nil
}

// ErrNotFound is returned for unknown snapshots.
var ErrNotFound = errors.New("snapshot not found")

// Store reads and writes snapshots in a directory.
type Store struct{ Dir string }

func (s Store) path(name string) string { return filepath.Join(s.Dir, name+".json") }

// Exists reports whether a snapshot exists.
func (s Store) Exists(name string) bool {
	_, err := os.Stat(s.path(name))
	return err == nil
}

// Save writes a snapshot atomically (private file).
func (s Store) Save(snap *Snapshot) (string, error) {
	if err := ValidName(snap.Name); err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return "", err
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(s.Dir, ".tmp-*")
	if err != nil {
		return "", err
	}
	_ = os.Chmod(tmp.Name(), 0o600)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return "", err
	}
	tmp.Close()
	p := s.path(snap.Name)
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return p, nil
}

// Load reads a snapshot.
func (s Store) Load(name string) (*Snapshot, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(s.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %q (devpeek snapshot list shows saved ones)", ErrNotFound, name)
	}
	if err != nil {
		return nil, err
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("snapshot %q is damaged: %v", name, err)
	}
	return &snap, nil
}

// Delete removes a snapshot.
func (s Store) Delete(name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	err := os.Remove(s.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	return err
}

// List returns saved snapshots, newest first.
func (s Store) List() ([]Info, error) {
	ents, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Info{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Info{}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || ValidName(name) != nil {
			continue
		}
		snap, err := s.Load(name)
		if err != nil {
			continue
		}
		fi, _ := e.Info()
		var size int64
		if fi != nil {
			size = fi.Size()
		}
		out = append(out, Info{Name: name, Note: snap.Note, CreatedAt: snap.CreatedAt, Requests: len(snap.Requests),
			Host: snap.Host, Path: s.path(name), SizeBytes: size})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}
