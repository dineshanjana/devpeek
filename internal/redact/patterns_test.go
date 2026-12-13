package redact

import (
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/model"
)

func TestCustomPatterns(t *testing.T) {
	p, err := CompilePattern("customer-id", `CUST-\d{6}`)
	if err != nil {
		t.Fatal(err)
	}
	rd := New(Options{JSONFields: []string{"password"}, Patterns: []Pattern{p}})
	rep := &Report{}
	got := rd.Text("order for CUST-123456 and CUST-654321", "x", rep)
	if got != "order for ‹redacted customer-id› and ‹redacted customer-id›" {
		t.Errorf("Text = %q", got)
	}
	if len(rep.Paths()) != 1 {
		t.Errorf("report = %v", rep.Paths())
	}
	r := rd.Request(model.Request{URL: "http://x/api/customers/CUST-111111?ref=CUST-222222",
		ResponseBody: model.Body{State: model.BodyCaptured, Text: `{"id":"CUST-333333","password":"p"}`}}, &Report{})
	for _, leak := range []string{"111111", "222222", "333333"} {
		if strings.Contains(r.URL+r.ResponseBody.Text, leak) {
			t.Errorf("%s leaked: %s %s", leak, r.URL, r.ResponseBody.Text)
		}
	}
	// A pattern that matches marker text must not mangle earlier redactions.
	greedy, _ := CompilePattern("word", `redacted`)
	rd2 := New(Options{Patterns: []Pattern{greedy}})
	if got := rd2.Text("‹redacted key›", "x", &Report{}); got != "‹redacted key›" {
		t.Errorf("marker rewritten: %q", got)
	}
	// A stray ‹ in app content doesn't shield what follows it.
	if got := rd.Text("price ‹ 5 for CUST-777777", "x", &Report{}); strings.Contains(got, "777777") {
		t.Errorf("stray ‹ disabled redaction: %q", got)
	}
	for _, bad := range [][2]string{{"x", `(`}, {"empty", `a*`}, {"‹bad›", `x`}} {
		if _, err := CompilePattern(bad[0], bad[1]); err == nil {
			t.Errorf("CompilePattern(%q, %q) accepted", bad[0], bad[1])
		}
	}
}
