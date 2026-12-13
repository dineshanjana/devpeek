package store

import (
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

func TestEvictionByCountAndBytes(t *testing.T) {
	s := New(Limits{MaxRequests: 3, MaxBytes: 1 << 30})
	for i := 0; i < 5; i++ {
		s.Add(model.Request{URL: "http://x/"})
	}
	st := s.Stats()
	if st.Requests != 3 || st.DroppedOldest != 2 || st.OldestID != 3 {
		t.Errorf("stats = %+v", st)
	}
	if _, ok := s.Get(1); ok {
		t.Error("#1 should be evicted")
	}

	s = New(Limits{MaxRequests: 100, MaxBytes: 10_000})
	big := strings.Repeat("x", 4000)
	for i := 0; i < 5; i++ {
		s.Add(model.Request{ResponseBody: model.Body{State: model.BodyCaptured, Text: big}})
	}
	if st := s.Stats(); st.Bytes > 10_000 || st.Requests >= 5 {
		t.Errorf("byte cap not enforced: %+v", st)
	}
}

func TestQueryFilters(t *testing.T) {
	s := New(Limits{})
	now := time.Now()
	s.Add(model.Request{Method: "GET", URL: "http://localhost:8080/api/users", Host: "localhost:8080", Status: 200, State: model.StateFinished, ResourceType: "fetch", StartedAt: now})
	s.Add(model.Request{Method: "PATCH", URL: "http://localhost:8080/api/profile", Host: "localhost:8080", Status: 500, State: model.StateFinished, ResourceType: "fetch", StartedAt: now,
		ResponseBody: model.Body{State: model.BodyCaptured, Text: `{"error":"invalid date format"}`}})
	s.Add(model.Request{Method: "GET", URL: "http://localhost:3000/app.js", Host: "localhost:3000", Status: 200, State: model.StateFinished, ResourceType: "script", StartedAt: now.Add(-time.Hour)})
	s.Add(model.Request{Method: "GET", URL: "http://localhost:8080/api/slow", Host: "localhost:8080", State: model.StateFailed, ResourceType: "xhr", StartedAt: now,
		Failure: &model.Failure{ErrorText: "net::ERR_ABORTED", Canceled: true}})

	check := func(name string, f Filter, want int) {
		t.Helper()
		items, total := s.Query(f)
		if total != want || len(items) != want {
			t.Errorf("%s: got %d/%d, want %d", name, len(items), total, want)
		}
	}
	check("all", Filter{}, 4)
	check("method", Filter{Methods: []string{"patch"}}, 1)
	check("5xx", Filter{Status: "5xx"}, 1)
	check("range", Filter{Status: "200-299"}, 2)
	check("failed", Filter{Status: "failed"}, 1)
	check("errors", Filter{OnlyErrors: true}, 1)
	check("errors+canceled", Filter{OnlyErrors: true, IncludeCanceled: true}, 2)
	check("host", Filter{Host: "3000"}, 1)
	check("types", Filter{Type: "fetch,xhr"}, 3)
	check("since", Filter{Since: now.Add(-time.Minute)}, 3)
	check("body text", Filter{Text: "INVALID DATE"}, 1)

	items, total := s.Query(Filter{Limit: 2})
	if total != 4 || len(items) != 2 || items[0].ID != 3 || items[1].ID != 4 {
		t.Errorf("limit keeps newest in order: %d %v", total, []uint64{items[0].ID, items[1].ID})
	}
}

func TestParseStatus(t *testing.T) {
	for in, want := range map[string][2]int{"404": {404, 404}, "5xx": {500, 599}, "400-499": {400, 499}} {
		lo, hi, _, err := ParseStatus(in)
		if err != nil || lo != want[0] || hi != want[1] {
			t.Errorf("%s: %d %d %v", in, lo, hi, err)
		}
	}
	if _, _, _, err := ParseStatus("abc"); err == nil {
		t.Error("expected error")
	}
}

func TestSlowSubscriberIsDropped(t *testing.T) {
	s := New(Limits{})
	sub := s.Subscribe(2)
	for i := 0; i < 5; i++ {
		s.Add(model.Request{})
	}
	if !sub.Lagged() {
		t.Fatal("subscriber should be marked lagged")
	}
	n := 0
	for range sub.C() {
		n++
	}
	if n != 2 {
		t.Errorf("buffered events = %d", n)
	}
}
