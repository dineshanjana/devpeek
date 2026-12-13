package store

import (
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

func TestActionsAndScreenshots(t *testing.T) {
	s := New(Limits{MaxRequests: 10, MaxBytes: 1 << 20, MaxConsole: 10})
	base := time.Now().Add(-time.Minute)
	for i := 0; i < maxActions+5; i++ {
		tab := "A"
		if i%2 == 1 {
			tab = "B"
		}
		s.AddAction(model.Action{TabID: tab, Time: base.Add(time.Duration(i) * time.Millisecond), Type: "click"})
	}
	all := s.Actions(time.Time{}, "", 0)
	if len(all) != maxActions {
		t.Fatalf("kept %d actions, want %d", len(all), maxActions)
	}
	if !all[0].Time.Before(all[len(all)-1].Time) {
		t.Error("actions not chronological")
	}
	if got := s.Actions(time.Time{}, "A", 3); len(got) != 3 || got[2].TabID != "A" {
		t.Errorf("tab+limit filter: %+v", got)
	}
	if got := s.Actions(base.Add(time.Duration(maxActions+3)*time.Millisecond), "", 0); len(got) != 2 {
		t.Errorf("since filter: %d", len(got))
	}

	big := make([]byte, 2<<20)
	for i := 0; i < 6; i++ {
		s.AddScreenshot(model.Screenshot{TabID: "A", Time: time.Now(), Data: big})
	}
	shots := s.Screenshots(time.Time{}, "", false)
	total := len(shots) * len(big)
	if total > maxScreenshotBytes || len(shots) == 0 {
		t.Errorf("screenshots %d (%d bytes) exceed the bound", len(shots), total)
	}
	if shots[0].Data != nil {
		t.Error("withData=false returned image bytes")
	}
	if last, ok := s.LastScreenshot("A"); !ok || last.ID != 6 {
		t.Errorf("LastScreenshot = %+v %v", last.ID, ok)
	}
	s.Reset()
	if len(s.Actions(time.Time{}, "", 0)) != 0 || len(s.Screenshots(time.Time{}, "", false)) != 0 {
		t.Error("Reset kept actions or screenshots")
	}
}
