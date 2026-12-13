package schema

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func mustInfer(t *testing.T, bodies ...string) *Schema {
	t.Helper()
	var s *Schema
	for _, b := range bodies {
		x, _, ok := FromJSON(b)
		if !ok {
			t.Fatalf("not JSON: %s", b)
		}
		s = Merge(s, x)
	}
	return s
}

func js(t *testing.T, m *Map) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInferObjectKeepsOrderAndRequired(t *testing.T) {
	s := mustInfer(t,
		`{"name":"Sam","id":12,"email":"sam@example.test","dob":"1995-12-10","nick":null,"tags":["a"]}`,
		`{"name":"Alex","id":13,"email":"alex@example.test","dob":"1990-01-02","nick":"al","score":1.5}`,
	)
	if got := strings.Join(s.PropOrder, ","); got != "name,id,email,dob,nick,tags,score" {
		t.Fatalf("order = %s", got)
	}
	if got := strings.Join(s.Required(), ","); got != "name,id,email,dob,nick" {
		t.Fatalf("required = %s", got)
	}
	out := js(t, s.JSONSchema())
	for _, want := range []string{
		`"id":{"type":"integer"}`,
		`"email":{"type":"string","format":"email"}`,
		`"dob":{"type":"string","format":"date"}`,
		`"nick":{"type":["string","null"]}`,
		`"tags":{"type":"array","items":{"type":"string"}}`,
		`"score":{"type":"number"}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}

func TestFormatDroppedOnMismatchAndRedactionIgnored(t *testing.T) {
	s := mustInfer(t, `{"d":"1995-12-10","t":"‹redacted›"}`, `{"d":"10-12-1995","t":"2026-01-02T03:04:05Z"}`)
	if s.Props["d"].HasFormat() {
		t.Error("date format kept despite a non-date sample")
	}
	if !s.Props["t"].HasFormat() || s.Props["t"].Format != "date-time" {
		t.Errorf("redacted sample should not break format: %+v", s.Props["t"])
	}
}

func TestIntegerWidensToNumber(t *testing.T) {
	s := mustInfer(t, `[1, 2]`, `[2.5]`)
	if !s.Items.Is("number") {
		t.Fatalf("items = %v", s.Items.Types)
	}
}

func TestIDKeyedObjectBecomesMap(t *testing.T) {
	s := mustInfer(t, `{"12":{"name":"a"},"13":{"name":"b"}}`)
	out := js(t, s.JSONSchema())
	if !strings.Contains(out, `"additionalProperties":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`) {
		t.Fatalf("got %s", out)
	}
}

func TestMapYAMLOrder(t *testing.T) {
	m := NewMap().Set("openapi", "3.1.0").Set("info", NewMap().Set("title", "x")).Set("n", json.Number("3"))
	b, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != "openapi: 3.1.0\ninfo:\n    title: x\nn: 3\n" {
		t.Fatalf("yaml:\n%s", got)
	}
}

func TestParseJSONRejectsTrailingData(t *testing.T) {
	if _, ok := ParseJSON(`{"a":1} {"b":2}`); ok {
		t.Fatal("trailing data accepted")
	}
	if _, ok := ParseJSON(`"just a string"`); ok {
		t.Fatal("scalar accepted")
	}
}
