package snapshot

import (
	"errors"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

func TestStore(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	for _, bad := range []string{"", "../x", "a/b", "a b", ".hidden", "x..y"} {
		if _, err := s.Save(&Snapshot{Name: bad}); err == nil {
			t.Errorf("name %q should be rejected", bad)
		}
	}
	snap := &Snapshot{Name: "before-fix", CreatedAt: time.Now(), LastID: 42,
		Requests: []model.Request{{ID: 1, URL: "http://x/a"}, {ID: 2, URL: "http://x/b"}}}
	if _, err := s.Save(snap); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("before-fix")
	if err != nil || got.LastID != 42 || len(got.Requests) != 2 {
		t.Fatalf("load = %+v, %v", got, err)
	}
	list, _ := s.List()
	if len(list) != 1 || list[0].Requests != 2 {
		t.Errorf("list = %+v", list)
	}
	if err := s.Delete("before-fix"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load("before-fix"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted snapshot: %v", err)
	}
}
