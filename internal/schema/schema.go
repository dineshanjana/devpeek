// Package schema infers JSON Schemas from sample JSON values, as seen in
// captured request and response bodies. Merging more samples refines the
// result: a property is required only if every object had it, a format is
// kept only if every string matched it, and integers widen to numbers.
package schema

import (
	"encoding/json"
	"math"
	"net/mail"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dineshanjana/devpeek/internal/endpoints"
)

// Limits keep inference bounded on large or deeply nested bodies.
const (
	maxDepth      = 24
	maxProps      = 400
	maxArrayItems = 100
)

// Schema is an inferred JSON Schema node.
type Schema struct {
	// Types seen, as JSON Schema type names: object, array, string,
	// integer, number, boolean, null. Empty means "any" (no samples).
	Types []string
	// Format is set while every string sample matched it: date,
	// date-time, email, uuid, uri.
	Format string

	Props     map[string]*Schema // object properties
	PropOrder []string           // first-seen order
	propSeen  map[string]int
	Objects   int // object samples merged (for Required)

	// MapValues is set instead of Props for objects keyed by IDs
	// ({"12": {...}, "13": {...}}).
	MapValues *Schema

	Items *Schema // array items

	Samples  int  // values merged into this node
	strings  int  // string samples (for Format)
	formatOK bool // Format still holds
}

// Infer builds a schema from one JSON value (as decoded by encoding/json
// with UseNumber, or plain float64).
func Infer(v any) *Schema {
	s := &Schema{}
	s.Add(v)
	return s
}

// FromJSON parses text and infers its schema. ok is false if text isn't JSON.
func FromJSON(text string) (*Schema, any, bool) {
	v, ok := ParseJSON(text)
	if !ok {
		return nil, nil, false
	}
	return Infer(v), v, true
}

// Object is a JSON object that keeps its key order.
type Object struct {
	Keys []string
	Vals map[string]any
}

// ParseJSON decodes a JSON object or array keeping numbers exact
// (json.Number) and key order (*Object).
func ParseJSON(text string) (any, bool) {
	text = strings.TrimSpace(text)
	if text == "" || (text[0] != '{' && text[0] != '[') {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	v, err := decodeValue(dec, 0)
	if err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err == nil {
		return nil, false // trailing data
	}
	return v, true
}

func decodeValue(dec *json.Decoder, depth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if depth > 200 {
		return nil, errTooDeep
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := &Object{Vals: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kt.(string)
				v, err := decodeValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				if _, dup := o.Vals[k]; !dup {
					o.Keys = append(o.Keys, k)
				}
				o.Vals[k] = v
			}
			_, err := dec.Token() // }
			return o, err
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := decodeValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			_, err := dec.Token() // ]
			return arr, err
		}
	}
	return tok, nil
}

type jsonErr string

func (e jsonErr) Error() string { return string(e) }

const errTooDeep = jsonErr("JSON nested too deeply")

// Add merges one sample value into s.
func (s *Schema) Add(v any) { s.add(v, 0) }

func (s *Schema) add(v any, depth int) {
	s.Samples++
	if depth > maxDepth {
		return
	}
	switch x := v.(type) {
	case nil:
		s.addType("null")
	case bool:
		s.addType("boolean")
	case json.Number:
		if isInteger(string(x)) {
			s.addType("integer")
		} else {
			s.addType("number")
		}
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			s.addType("integer")
		} else {
			s.addType("number")
		}
	case int, int64:
		s.addType("integer")
	case string:
		s.addType("string")
		s.addString(x)
	case []any:
		s.addType("array")
		if s.Items == nil {
			s.Items = &Schema{}
		}
		for i, it := range x {
			if i >= maxArrayItems {
				break
			}
			s.Items.add(it, depth+1)
		}
	case *Object:
		s.addType("object")
		s.addObject(x.Keys, x.Vals, depth)
	case map[string]any:
		s.addType("object")
		s.addObject(sortedKeys(x), x, depth)
	}
}

func (s *Schema) addObject(keys []string, m map[string]any, depth int) {
	s.Objects++
	if s.MapValues != nil || (s.Props == nil && looksLikeMap(m)) {
		if s.MapValues == nil {
			s.MapValues = &Schema{}
		}
		for _, k := range keys {
			s.MapValues.add(m[k], depth+1)
		}
		return
	}
	if s.Props == nil {
		s.Props = map[string]*Schema{}
		s.propSeen = map[string]int{}
	}
	for _, k := range keys {
		p := s.Props[k]
		if p == nil {
			if len(s.Props) >= maxProps {
				continue
			}
			p = &Schema{}
			s.Props[k] = p
			s.PropOrder = append(s.PropOrder, k)
		}
		s.propSeen[k]++
		p.add(m[k], depth+1)
	}
}

// looksLikeMap: an object whose keys are all IDs is a dictionary, not a
// record with fixed fields.
func looksLikeMap(m map[string]any) bool {
	if len(m) < 2 {
		return false
	}
	for k := range m {
		if !endpoints.IsIDSegment(k) {
			return false
		}
	}
	return true
}

func (s *Schema) addType(t string) {
	for _, x := range s.Types {
		if x == t {
			return
		}
	}
	// integer and number merge into number.
	if t == "integer" && s.has("number") {
		return
	}
	if t == "number" {
		s.remove("integer")
	}
	s.Types = append(s.Types, t)
	sort.Slice(s.Types, func(i, j int) bool { return typeRank(s.Types[i]) < typeRank(s.Types[j]) })
}

func (s *Schema) has(t string) bool {
	for _, x := range s.Types {
		if x == t {
			return true
		}
	}
	return false
}

func (s *Schema) remove(t string) {
	out := s.Types[:0]
	for _, x := range s.Types {
		if x != t {
			out = append(out, x)
		}
	}
	s.Types = out
}

func typeRank(t string) int {
	switch t {
	case "object":
		return 0
	case "array":
		return 1
	case "string":
		return 2
	case "integer":
		return 3
	case "number":
		return 4
	case "boolean":
		return 5
	}
	return 6 // null last
}

// Redacted values ("‹redacted …›") say nothing about the real format.
func isRedacted(v string) bool { return strings.HasPrefix(v, "‹redacted") }

func (s *Schema) addString(v string) {
	if isRedacted(v) {
		return
	}
	f := DetectFormat(v)
	s.strings++
	switch {
	case s.strings == 1:
		s.Format, s.formatOK = f, f != ""
	case s.formatOK && f != s.Format:
		s.Format, s.formatOK = "", false
	}
}

var (
	dateRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	uuidRe  = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

// DetectFormat returns the JSON Schema format a string matches, or "".
func DetectFormat(v string) string {
	switch {
	case dateRe.MatchString(v):
		if _, err := time.Parse("2006-01-02", v); err == nil {
			return "date"
		}
	case len(v) >= 20 && v[4] == '-' && v[10] == 'T':
		if _, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return "date-time"
		}
	case uuidRe.MatchString(v):
		return "uuid"
	case emailRe.MatchString(v):
		if _, err := mail.ParseAddress(v); err == nil {
			return "email"
		}
	case strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://"):
		if !strings.ContainsAny(v, " \n") {
			return "uri"
		}
	}
	return ""
}

// MatchesFormat reports whether v is valid for format (unknown formats pass).
func MatchesFormat(v, format string) bool {
	switch format {
	case "date", "date-time", "uuid", "email", "uri":
		return isRedacted(v) || DetectFormat(v) == format
	}
	return true
}

func isInteger(n string) bool {
	return !strings.ContainsAny(n, ".eE")
}

// Merge returns a new schema combining a and b (either may be nil).
func Merge(a, b *Schema) *Schema {
	switch {
	case a == nil && b == nil:
		return nil
	case a == nil:
		return b.clone()
	case b == nil:
		return a.clone()
	}
	out := a.clone()
	out.merge(b)
	return out
}

func (s *Schema) clone() *Schema {
	c := *s
	c.Types = append([]string(nil), s.Types...)
	c.PropOrder = append([]string(nil), s.PropOrder...)
	if s.Props != nil {
		c.Props = map[string]*Schema{}
		c.propSeen = map[string]int{}
		for k, v := range s.Props {
			c.Props[k] = v.clone()
			c.propSeen[k] = s.propSeen[k]
		}
	}
	if s.MapValues != nil {
		c.MapValues = s.MapValues.clone()
	}
	if s.Items != nil {
		c.Items = s.Items.clone()
	}
	return &c
}

func (s *Schema) merge(o *Schema) {
	for _, t := range o.Types {
		s.addType(t)
	}
	s.Samples += o.Samples
	// Formats: both must agree (or one side saw no strings).
	switch {
	case o.strings == 0:
	case s.strings == 0:
		s.Format, s.formatOK = o.Format, o.formatOK
	case !(s.formatOK && o.formatOK && s.Format == o.Format):
		s.Format, s.formatOK = "", false
	}
	s.strings += o.strings
	if o.Items != nil {
		if s.Items == nil {
			s.Items = &Schema{}
		}
		s.Items.merge(o.Items)
	}
	if o.MapValues != nil || s.MapValues != nil {
		// One side treated the object as a dictionary: fold everything in.
		if s.MapValues == nil {
			s.MapValues = &Schema{}
			for _, k := range s.PropOrder {
				s.MapValues.merge(s.Props[k])
			}
			s.Props, s.PropOrder, s.propSeen = nil, nil, nil
		}
		if o.MapValues != nil {
			s.MapValues.merge(o.MapValues)
		}
		for _, k := range o.PropOrder {
			s.MapValues.merge(o.Props[k])
		}
		s.Objects += o.Objects
		return
	}
	if o.Props != nil {
		if s.Props == nil {
			s.Props = map[string]*Schema{}
			s.propSeen = map[string]int{}
		}
		for _, k := range o.PropOrder {
			if p := s.Props[k]; p != nil {
				p.merge(o.Props[k])
			} else if len(s.Props) < maxProps {
				s.Props[k] = o.Props[k].clone()
				s.PropOrder = append(s.PropOrder, k)
			} else {
				continue
			}
			s.propSeen[k] += o.propSeen[k]
		}
	}
	s.Objects += o.Objects
}

// Required lists properties present in every object sample, in order.
func (s *Schema) Required() []string {
	var out []string
	for _, k := range s.PropOrder {
		if s.propSeen[k] >= s.Objects && s.Objects > 0 {
			out = append(out, k)
		}
	}
	return out
}

// IsRequired reports whether every object sample had property k.
func (s *Schema) IsRequired(k string) bool {
	return s.Objects > 0 && s.propSeen[k] >= s.Objects
}

// Nullable reports whether null was seen alongside other types.
func (s *Schema) Nullable() bool { return s.has("null") && len(s.Types) > 1 }

// NonNull returns the types except null.
func (s *Schema) NonNull() []string {
	var out []string
	for _, t := range s.Types {
		if t != "null" {
			out = append(out, t)
		}
	}
	return out
}

// Is reports whether the schema's only non-null type is t.
func (s *Schema) Is(t string) bool {
	nn := s.NonNull()
	return len(nn) == 1 && nn[0] == t
}

// JSONSchema renders s as a JSON Schema 2020-12 / OpenAPI 3.1 object.
func (s *Schema) JSONSchema() *Map {
	m := &Map{}
	if s == nil || len(s.Types) == 0 {
		return m // {} = any value
	}
	switch len(s.Types) {
	case 1:
		m.Set("type", s.Types[0])
	default:
		m.Set("type", append([]string(nil), s.Types...))
	}
	if s.Format != "" && s.formatOK {
		m.Set("format", s.Format)
	}
	if s.has("object") {
		switch {
		case s.MapValues != nil:
			m.Set("additionalProperties", s.MapValues.JSONSchema())
		case len(s.PropOrder) > 0:
			props := &Map{}
			for _, k := range s.PropOrder {
				props.Set(k, s.Props[k].JSONSchema())
			}
			m.Set("properties", props)
			if req := s.Required(); len(req) > 0 {
				m.Set("required", req)
			}
		}
	}
	if s.has("array") && s.Items != nil {
		m.Set("items", s.Items.JSONSchema())
	}
	return m
}

// HasFormat reports whether the format is reliable (every string matched).
func (s *Schema) HasFormat() bool { return s.Format != "" && s.formatOK }

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
