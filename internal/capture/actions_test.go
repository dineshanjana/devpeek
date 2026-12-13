package capture

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/store"
)

func TestParseAction(t *testing.T) {
	a, ok := parseAction(`{"t":"click","target":"button \"Save\"","sel":"#save","url":"http://localhost:3000/p","d":""}`)
	if !ok || a.Type != "click" || a.Selector != "#save" || a.URL != "http://localhost:3000/p" {
		t.Fatalf("got %+v %v", a, ok)
	}
	for name, p := range map[string]string{
		"unknown type": `{"t":"eval","target":"x"}`,
		"not json":     `click`,
		"too long":     `{"t":"click","target":"` + strings.Repeat("a", 5000) + `"}`,
	} {
		if _, ok := parseAction(p); ok {
			t.Errorf("%s: accepted", name)
		}
	}
	a, _ = parseAction(`{"t":"click","url":"javascript:alert(1)","target":"` + strings.Repeat("x", 300) + `"}`)
	if a.URL != "" {
		t.Errorf("non-http URL kept: %q", a.URL)
	}
	if len([]rune(a.Target)) > 121 { // 120 bytes + "…"
		t.Errorf("target not clipped: %d", len(a.Target))
	}
}

func TestActionTime(t *testing.T) {
	now := time.Now()
	page := now.Add(-40 * time.Millisecond)
	if got := actionTime(fmt.Sprintf(`{"t":"click","ts":%d}`, page.UnixMilli()), now); got.UnixMilli() != page.UnixMilli() {
		t.Errorf("page time not used: %v", now.Sub(got))
	}
	for _, p := range []string{`{"t":"click"}`, `{"t":"click","ts":1}`, fmt.Sprintf(`{"t":"click","ts":%d}`, now.Add(time.Hour).UnixMilli())} {
		if got := actionTime(p, now); !got.Equal(now) {
			t.Errorf("%s: implausible page time used", p)
		}
	}
}

func TestActionLimiter(t *testing.T) {
	var l actionLimiter
	now := time.Now()
	n := 0
	for i := 0; i < 100; i++ {
		if l.allow("tab", now) {
			n++
		}
	}
	if n != 30 {
		t.Errorf("burst allowed %d, want 30", n)
	}
	if !l.allow("other", now) {
		t.Error("tabs share a budget")
	}
	if !l.allow("tab", now.Add(time.Second)) {
		t.Error("budget didn't refill")
	}
}

func TestFailureOf(t *testing.T) {
	ok := &model.Request{ID: 1, TabID: "T", State: model.StateFinished, Status: 200, ResourceType: "fetch"}
	bad := &model.Request{ID: 2, TabID: "T", Method: "PATCH", Path: "/api/p", State: model.StateFinished, Status: 500, ResourceType: "fetch"}
	img := &model.Request{ID: 3, TabID: "T", State: model.StateFinished, Status: 404, ResourceType: "image"}
	pending := &model.Request{ID: 4, TabID: "T", State: model.StatePending, Status: 500, ResourceType: "fetch"}
	for _, c := range []struct {
		r    *model.Request
		want bool
	}{{ok, false}, {bad, true}, {img, false}, {pending, false}} {
		tab, reason := failureOf(store.Event{Kind: store.KindRequest, Request: c.r})
		if (tab != "") != c.want {
			t.Errorf("#%d: got %q %q", c.r.ID, tab, reason)
		}
	}
	if _, reason := failureOf(store.Event{Kind: store.KindRequest, Request: bad}); reason != "request #2 PATCH /api/p failed (500)" {
		t.Errorf("reason = %q", reason)
	}
	tab, _ := failureOf(store.Event{Kind: store.KindConsole, Console: &model.ConsoleEntry{TabID: "T", Source: "exception", Text: "boom"}})
	if tab != "T" {
		t.Error("exception didn't trigger a screenshot")
	}
}

func TestActionScriptNeverReadsValues(t *testing.T) {
	// The page script may only read a value's length, a <select>'s chosen
	// text and a checkbox state, never what was typed.
	// el.value appears exactly twice: the label of a submit/button input,
	// and the length of an edited field.
	if n := strings.Count(actionScript, "el.value"); n != 2 {
		t.Errorf("el.value used %d times, want 2", n)
	}
	if !strings.Contains(actionScript, `/^(submit|button|reset)$/i.test(el.type)) return el.value;`) ||
		!strings.Contains(actionScript, "String(el.value).length") {
		t.Error("el.value used for something other than button labels and lengths")
	}
	if strings.Contains(actionScript, "innerHTML") {
		t.Error("action script reads innerHTML")
	}
}
