package store

import (
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Bounds for user actions and screenshots. Screenshots are kept few and
// small: they exist to show the moment of a failure, not to film a session.
const (
	maxActions         = 1000
	maxScreenshots     = 8
	maxScreenshotBytes = 6 << 20
)

// AddAction records a user action.
func (s *Store) AddAction(a model.Action) model.Action {
	s.mu.Lock()
	s.nextActionID++
	a.ID = s.nextActionID
	s.actions = append(s.actions, a)
	if over := len(s.actions) - maxActions; over > 0 {
		s.actions = append([]model.Action(nil), s.actions[over:]...)
	}
	s.mu.Unlock()
	cp := a
	s.hub.publish(Event{Kind: KindAction, Change: ChangeAdded, Action: &cp})
	return a
}

// Actions returns the newest `limit` actions since a time (zero = all) for a
// tab ("" = all), chronological.
func (s *Store) Actions(since time.Time, tab string, limit int) []model.Action {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []model.Action
	for i := len(s.actions) - 1; i >= 0; i-- {
		a := s.actions[i]
		if !since.IsZero() && a.Time.Before(since) {
			break
		}
		if !tabMatch(a.TabID, tab) {
			continue
		}
		if limit > 0 && len(out) >= limit {
			break
		}
		out = append(out, a)
	}
	reverse(out)
	return out
}

// AddScreenshot keeps a screenshot, dropping the oldest beyond the bounds.
func (s *Store) AddScreenshot(sh model.Screenshot) model.Screenshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextShotID++
	sh.ID = s.nextShotID
	s.shots = append(s.shots, sh)
	total := 0
	for _, x := range s.shots {
		total += len(x.Data)
	}
	for len(s.shots) > 1 && (len(s.shots) > maxScreenshots || total > maxScreenshotBytes) {
		total -= len(s.shots[0].Data)
		s.shots = append([]model.Screenshot(nil), s.shots[1:]...)
	}
	return sh
}

// Screenshots returns the screenshots since a time for a tab ("" = all),
// chronological. withData=false leaves out the image bytes.
func (s *Store) Screenshots(since time.Time, tab string, withData bool) []model.Screenshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []model.Screenshot
	for _, x := range s.shots {
		if (!since.IsZero() && x.Time.Before(since)) || !tabMatch(x.TabID, tab) {
			continue
		}
		if !withData {
			x.Data = nil
		}
		out = append(out, x)
	}
	return out
}

// LastScreenshot returns the newest screenshot of a tab, if any.
func (s *Store) LastScreenshot(tab string) (model.Screenshot, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := len(s.shots) - 1; i >= 0; i-- {
		if tabMatch(s.shots[i].TabID, tab) {
			return s.shots[i], true
		}
	}
	return model.Screenshot{}, false
}

// tabMatch: "" matches every tab; otherwise the ID or a prefix of it (the
// CLI shows short IDs), like Filter.Tab.
func tabMatch(id, want string) bool {
	return want == "" || id == want || strings.HasPrefix(id, want)
}

func reverse[T any](xs []T) {
	for i, j := 0, len(xs)-1; i < j; i, j = i+1, j-1 {
		xs[i], xs[j] = xs[j], xs[i]
	}
}
