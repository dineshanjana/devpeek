package textdiff

import (
	"strings"
	"testing"
)

func TestUnified(t *testing.T) {
	a := "{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": 3,\n  \"d\": 4,\n  \"e\": 5\n}"
	b := "{\n  \"a\": 1,\n  \"b\": 20,\n  \"c\": 3,\n  \"d\": 4,\n  \"e\": 5,\n  \"f\": 6\n}"
	got := Unified(a, b, 1, 0)
	for _, want := range []string{"-   \"b\": 2,", "+   \"b\": 20,", "+   \"f\": 6"} {
		if !strings.Contains(got, want) {
			t.Errorf("diff missing %q:\n%s", want, got)
		}
	}
	gap := Unified("1\n2\n3\n4\n5\n6\n7\n8\n", "X\n2\n3\n4\n5\n6\n7\nY\n", 1, 0)
	if !strings.Contains(gap, "…") || strings.Contains(gap, "  4") {
		t.Errorf("unchanged middle should be elided:\n%s", gap)
	}
	if Unified(a, a, 2, 0) != "" {
		t.Error("equal inputs should give empty diff")
	}
	if got := Unified("x\ny\n", "x\nz\n", 0, 1); !strings.Contains(got, "truncated") {
		t.Errorf("maxLines not applied:\n%s", got)
	}
}
