package backend

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

// OTLP/HTTP decoding (JSON and protobuf) for traces and logs. Only the
// fields Devpeek uses are read; protobuf is decoded with a small wire-format
// reader so no generated code or gRPC dependency is needed.

type otlpKV struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue *string  `json:"stringValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
	IntValue    *flexInt `json:"intValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
	ArrayValue  *otlpArr `json:"arrayValue,omitempty"`
	KvlistValue *otlpKVs `json:"kvlistValue,omitempty"`
	BytesValue  *string  `json:"bytesValue,omitempty"`
}

type otlpArr struct {
	Values []otlpAnyValue `json:"values"`
}

type otlpKVs struct {
	Values []otlpKV `json:"values"`
}

func (v otlpAnyValue) String() string {
	switch {
	case v.StringValue != nil:
		return *v.StringValue
	case v.BoolValue != nil:
		return strconv.FormatBool(*v.BoolValue)
	case v.IntValue != nil:
		return strconv.FormatInt(int64(*v.IntValue), 10)
	case v.DoubleValue != nil:
		return strconv.FormatFloat(*v.DoubleValue, 'f', -1, 64)
	case v.BytesValue != nil:
		return *v.BytesValue
	case v.ArrayValue != nil:
		parts := make([]string, 0, len(v.ArrayValue.Values))
		for _, x := range v.ArrayValue.Values {
			parts = append(parts, x.String())
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case v.KvlistValue != nil:
		m := map[string]string{}
		for _, kv := range v.KvlistValue.Values {
			m[kv.Key] = kv.Value.String()
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	return ""
}

// flexInt accepts JSON numbers and decimal strings (OTLP JSON encodes 64-bit
// integers as strings).
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		fl, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return err
		}
		n = int64(fl)
	}
	*f = flexInt(n)
	return nil
}

// flexEnum accepts enum numbers or names such as "SPAN_KIND_SERVER".
type flexEnum int

func (f *flexEnum) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if n, err := strconv.Atoi(s); err == nil {
		*f = flexEnum(n)
		return nil
	}
	names := map[string]int{
		"SPAN_KIND_INTERNAL": 1, "SPAN_KIND_SERVER": 2, "SPAN_KIND_CLIENT": 3, "SPAN_KIND_PRODUCER": 4, "SPAN_KIND_CONSUMER": 5,
		"STATUS_CODE_OK": 1, "STATUS_CODE_ERROR": 2,
	}
	*f = flexEnum(names[s])
	return nil
}

type otlpResource struct {
	Attributes []otlpKV `json:"attributes"`
}

type otlpEvent struct {
	TimeUnixNano flexInt  `json:"timeUnixNano"`
	Name         string   `json:"name"`
	Attributes   []otlpKV `json:"attributes"`
}

type otlpStatus struct {
	Message string   `json:"message"`
	Code    flexEnum `json:"code"`
}

type otlpSpan struct {
	TraceID      string      `json:"traceId"`
	SpanID       string      `json:"spanId"`
	ParentSpanID string      `json:"parentSpanId"`
	Name         string      `json:"name"`
	Kind         flexEnum    `json:"kind"`
	Start        flexInt     `json:"startTimeUnixNano"`
	End          flexInt     `json:"endTimeUnixNano"`
	Attributes   []otlpKV    `json:"attributes"`
	Events       []otlpEvent `json:"events"`
	Status       otlpStatus  `json:"status"`
}

type otlpTraces struct {
	ResourceSpans []struct {
		Resource   otlpResource `json:"resource"`
		ScopeSpans []struct {
			Spans []otlpSpan `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"resourceSpans"`
}

type otlpLogRecord struct {
	Time           flexInt      `json:"timeUnixNano"`
	ObservedTime   flexInt      `json:"observedTimeUnixNano"`
	SeverityNumber flexEnum     `json:"severityNumber"`
	SeverityText   string       `json:"severityText"`
	Body           otlpAnyValue `json:"body"`
	Attributes     []otlpKV     `json:"attributes"`
	TraceID        string       `json:"traceId"`
	SpanID         string       `json:"spanId"`
}

type otlpLogs struct {
	ResourceLogs []struct {
		Resource  otlpResource `json:"resource"`
		ScopeLogs []struct {
			LogRecords []otlpLogRecord `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}

// DecodeTraces converts an OTLP ExportTraceServiceRequest into spans.
func DecodeTraces(body []byte, protobuf bool) ([]Span, error) {
	var req otlpTraces
	var err error
	if protobuf {
		err = pbTraces(body, &req)
	} else {
		err = json.Unmarshal(body, &req)
	}
	if err != nil {
		return nil, err
	}
	var out []Span
	for _, rs := range req.ResourceSpans {
		svc := attrMap(rs.Resource.Attributes)["service.name"]
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				out = append(out, convertSpan(svc, s))
			}
		}
	}
	return out, nil
}

// DecodeLogs converts an OTLP ExportLogsServiceRequest into logs.
func DecodeLogs(body []byte, protobuf bool) ([]Log, error) {
	var req otlpLogs
	var err error
	if protobuf {
		err = pbLogs(body, &req)
	} else {
		err = json.Unmarshal(body, &req)
	}
	if err != nil {
		return nil, err
	}
	var out []Log
	for _, rl := range req.ResourceLogs {
		svc := attrMap(rl.Resource.Attributes)["service.name"]
		for _, sl := range rl.ScopeLogs {
			for _, r := range sl.LogRecords {
				out = append(out, convertLog(svc, r))
			}
		}
	}
	return out, nil
}

func attrMap(kvs []otlpKV) map[string]string {
	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		m[kv.Key] = kv.Value.String()
	}
	return m
}

func first(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := m[k]; v != "" {
			return v
		}
	}
	return ""
}

func nanos(n flexInt) time.Time {
	if n <= 0 {
		return time.Time{}
	}
	return time.Unix(0, int64(n))
}

var usedSpanAttrs = map[string]bool{}

func init() {
	for _, k := range []string{"http.request.method", "http.method", "url.path", "http.target", "url.full", "http.url",
		"http.route", "http.response.status_code", "http.status_code", "server.address", "server.port", "http.host",
		"net.host.name", "net.host.port", "code.filepath", "code.file.path", "code.lineno", "code.line.number",
		"code.function", "code.function.name", "code.namespace", "db.statement", "db.query.text", "url.query", "url.scheme"} {
		usedSpanAttrs[k] = true
	}
}

func convertSpan(svc string, s otlpSpan) Span {
	a := attrMap(s.Attributes)
	start, end := nanos(s.Start), nanos(s.End)
	sp := Span{
		ID: s.SpanID, TraceID: s.TraceID, ParentID: s.ParentSpanID, Service: svc, Name: s.Name,
		Start: start, Source: "otlp",
		Method: strings.ToUpper(first(a, "http.request.method", "http.method")),
		Route:  a["http.route"],
		Query:  first(a, "db.query.text", "db.statement"),
	}
	if !end.IsZero() && end.After(start) {
		sp.DurationMs = float64(end.Sub(start)) / float64(time.Millisecond)
	}
	if p := first(a, "url.path", "http.target"); p != "" {
		sp.Path = pathOnly(p)
	} else if u := first(a, "url.full", "http.url"); u != "" {
		sp.Path = pathOnly(u)
	}
	if st := first(a, "http.response.status_code", "http.status_code"); st != "" {
		sp.Status, _ = strconv.Atoi(st)
	}
	host := first(a, "server.address", "net.host.name")
	if port := first(a, "server.port", "net.host.port"); host != "" && port != "" {
		host = net.JoinHostPort(host, port)
	}
	if h := a["http.host"]; h != "" {
		host = h
	}
	sp.Host = host
	if f := first(a, "code.filepath", "code.file.path"); f != "" {
		loc := f
		if ln := first(a, "code.lineno", "code.line.number"); ln != "" {
			loc += ":" + ln
		}
		if fn := first(a, "code.function", "code.function.name"); fn != "" {
			if ns := a["code.namespace"]; ns != "" && !strings.Contains(fn, ns) {
				fn = ns + "." + fn
			}
			loc += " (" + fn + ")"
		}
		sp.Handler = loc
	}
	_, isDB := a["db.system"]
	if _, ok := a["db.system.name"]; ok {
		isDB = true
	}
	switch {
	case isDB || sp.Query != "":
		sp.Kind = KindDB
	case s.Kind == 2:
		sp.Kind = KindServer
	case s.Kind == 3 || s.Kind == 4:
		sp.Kind = KindClient
	default:
		sp.Kind = KindInternal
	}
	if s.Status.Code == 2 {
		sp.Error = s.Status.Message
		if sp.Error == "" {
			sp.Error = "error"
		}
	}
	for _, ev := range s.Events {
		if ev.Name != "exception" {
			continue
		}
		ea := attrMap(ev.Attributes)
		msg := strings.TrimPrefix(ea["exception.type"]+": "+ea["exception.message"], ": ")
		if msg != "" {
			sp.Error = msg
		}
		if st := ea["exception.stacktrace"]; st != "" {
			sp.Stack = st
		}
	}
	attrs := map[string]string{}
	for k, v := range a {
		if !usedSpanAttrs[k] && len(attrs) < 40 {
			attrs[k] = v
		}
	}
	if len(attrs) > 0 {
		sp.Attrs = attrs
	}
	return sp
}

func convertLog(svc string, r otlpLogRecord) Log {
	a := attrMap(r.Attributes)
	t := nanos(r.Time)
	if t.IsZero() {
		t = nanos(r.ObservedTime)
	}
	l := Log{Time: t, Service: svc, Message: r.Body.String(), TraceID: r.TraceID, SpanID: r.SpanID, Source: "otlp"}
	switch n := int(r.SeverityNumber); {
	case n >= 17:
		l.Level = LevelError
	case n >= 13:
		l.Level = LevelWarn
	case n >= 9:
		l.Level = LevelInfo
	case n >= 1:
		l.Level = LevelDebug
	default:
		l.Level = NormalizeLevel(r.SeverityText)
	}
	if m := first(a, "http.request.method", "http.method"); isHTTPMethod(m) {
		l.Method = strings.ToUpper(m)
	}
	if p := first(a, "url.path", "http.target", "http.route"); p != "" {
		l.Path = pathOnly(p)
	}
	if s := first(a, "http.response.status_code", "http.status_code"); s != "" {
		l.Status, _ = strconv.Atoi(s)
	}
	if len(a) > 0 {
		l.Attrs = a
	}
	return l
}

// ---- protobuf wire format ----

var errTruncated = errors.New("protobuf: truncated message")

type pbField struct {
	num  int
	wire int
	u    uint64 // varint, fixed32, fixed64
	b    []byte // length-delimited
}

func pbEach(b []byte, fn func(pbField) error) error {
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return errTruncated
		}
		b = b[n:]
		f := pbField{num: int(tag >> 3), wire: int(tag & 7)}
		switch f.wire {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return errTruncated
			}
			f.u, b = v, b[n:]
		case 1:
			if len(b) < 8 {
				return errTruncated
			}
			f.u, b = binary.LittleEndian.Uint64(b), b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				return errTruncated
			}
			f.b, b = b[n:n+int(l)], b[n+int(l):]
		case 5:
			if len(b) < 4 {
				return errTruncated
			}
			f.u, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		default:
			return fmt.Errorf("protobuf: unsupported wire type %d", f.wire)
		}
		if err := fn(f); err != nil {
			return err
		}
	}
	return nil
}

func pbTraces(b []byte, out *otlpTraces) error {
	return pbEach(b, func(f pbField) error {
		if f.num != 1 || f.wire != 2 {
			return nil
		}
		type rs = struct {
			Resource   otlpResource `json:"resource"`
			ScopeSpans []struct {
				Spans []otlpSpan `json:"spans"`
			} `json:"scopeSpans"`
		}
		var r rs
		err := pbEach(f.b, func(f pbField) error {
			switch {
			case f.num == 1 && f.wire == 2:
				return pbResource(f.b, &r.Resource)
			case f.num == 2 && f.wire == 2:
				var ss struct {
					Spans []otlpSpan `json:"spans"`
				}
				err := pbEach(f.b, func(f pbField) error {
					if f.num == 2 && f.wire == 2 {
						var s otlpSpan
						if err := pbSpan(f.b, &s); err != nil {
							return err
						}
						ss.Spans = append(ss.Spans, s)
					}
					return nil
				})
				r.ScopeSpans = append(r.ScopeSpans, ss)
				return err
			}
			return nil
		})
		out.ResourceSpans = append(out.ResourceSpans, r)
		return err
	})
}

func pbResource(b []byte, r *otlpResource) error {
	return pbEach(b, func(f pbField) error {
		if f.num == 1 && f.wire == 2 {
			var kv otlpKV
			if err := pbKV(f.b, &kv); err != nil {
				return err
			}
			r.Attributes = append(r.Attributes, kv)
		}
		return nil
	})
}

func pbKV(b []byte, kv *otlpKV) error {
	return pbEach(b, func(f pbField) error {
		switch {
		case f.num == 1 && f.wire == 2:
			kv.Key = string(f.b)
		case f.num == 2 && f.wire == 2:
			return pbAny(f.b, &kv.Value)
		}
		return nil
	})
}

func pbAny(b []byte, v *otlpAnyValue) error {
	return pbEach(b, func(f pbField) error {
		switch f.num {
		case 1:
			s := string(f.b)
			v.StringValue = &s
		case 2:
			x := f.u != 0
			v.BoolValue = &x
		case 3:
			x := flexInt(int64(f.u))
			v.IntValue = &x
		case 4:
			x := math.Float64frombits(f.u)
			v.DoubleValue = &x
		case 5:
			arr := &otlpArr{}
			err := pbEach(f.b, func(f pbField) error {
				if f.num == 1 && f.wire == 2 {
					var x otlpAnyValue
					if err := pbAny(f.b, &x); err != nil {
						return err
					}
					arr.Values = append(arr.Values, x)
				}
				return nil
			})
			v.ArrayValue = arr
			return err
		case 6:
			kvs := &otlpKVs{}
			err := pbEach(f.b, func(f pbField) error {
				if f.num == 1 && f.wire == 2 {
					var kv otlpKV
					if err := pbKV(f.b, &kv); err != nil {
						return err
					}
					kvs.Values = append(kvs.Values, kv)
				}
				return nil
			})
			v.KvlistValue = kvs
			return err
		case 7:
			s := hex.EncodeToString(f.b)
			v.BytesValue = &s
		}
		return nil
	})
}

func pbSpan(b []byte, s *otlpSpan) error {
	return pbEach(b, func(f pbField) error {
		switch f.num {
		case 1:
			s.TraceID = hex.EncodeToString(f.b)
		case 2:
			s.SpanID = hex.EncodeToString(f.b)
		case 4:
			s.ParentSpanID = hex.EncodeToString(f.b)
		case 5:
			s.Name = string(f.b)
		case 6:
			s.Kind = flexEnum(f.u)
		case 7:
			s.Start = flexInt(f.u)
		case 8:
			s.End = flexInt(f.u)
		case 9:
			var kv otlpKV
			if err := pbKV(f.b, &kv); err != nil {
				return err
			}
			s.Attributes = append(s.Attributes, kv)
		case 11:
			var ev otlpEvent
			err := pbEach(f.b, func(f pbField) error {
				switch f.num {
				case 1:
					ev.TimeUnixNano = flexInt(f.u)
				case 2:
					ev.Name = string(f.b)
				case 3:
					var kv otlpKV
					if err := pbKV(f.b, &kv); err != nil {
						return err
					}
					ev.Attributes = append(ev.Attributes, kv)
				}
				return nil
			})
			s.Events = append(s.Events, ev)
			return err
		case 15:
			return pbEach(f.b, func(f pbField) error {
				switch f.num {
				case 2:
					s.Status.Message = string(f.b)
				case 3:
					s.Status.Code = flexEnum(f.u)
				}
				return nil
			})
		}
		return nil
	})
}

func pbLogs(b []byte, out *otlpLogs) error {
	return pbEach(b, func(f pbField) error {
		if f.num != 1 || f.wire != 2 {
			return nil
		}
		type rl = struct {
			Resource  otlpResource `json:"resource"`
			ScopeLogs []struct {
				LogRecords []otlpLogRecord `json:"logRecords"`
			} `json:"scopeLogs"`
		}
		var r rl
		err := pbEach(f.b, func(f pbField) error {
			switch {
			case f.num == 1 && f.wire == 2:
				return pbResource(f.b, &r.Resource)
			case f.num == 2 && f.wire == 2:
				var sl struct {
					LogRecords []otlpLogRecord `json:"logRecords"`
				}
				err := pbEach(f.b, func(f pbField) error {
					if f.num == 2 && f.wire == 2 {
						var lr otlpLogRecord
						if err := pbLogRecord(f.b, &lr); err != nil {
							return err
						}
						sl.LogRecords = append(sl.LogRecords, lr)
					}
					return nil
				})
				r.ScopeLogs = append(r.ScopeLogs, sl)
				return err
			}
			return nil
		})
		out.ResourceLogs = append(out.ResourceLogs, r)
		return err
	})
}

func pbLogRecord(b []byte, r *otlpLogRecord) error {
	return pbEach(b, func(f pbField) error {
		switch f.num {
		case 1:
			r.Time = flexInt(f.u)
		case 2:
			r.SeverityNumber = flexEnum(f.u)
		case 3:
			r.SeverityText = string(f.b)
		case 5:
			return pbAny(f.b, &r.Body)
		case 6:
			var kv otlpKV
			if err := pbKV(f.b, &kv); err != nil {
				return err
			}
			r.Attributes = append(r.Attributes, kv)
		case 9:
			r.TraceID = hex.EncodeToString(f.b)
		case 10:
			r.SpanID = hex.EncodeToString(f.b)
		case 11:
			r.ObservedTime = flexInt(f.u)
		}
		return nil
	})
}
