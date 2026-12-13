package backend

import (
	"encoding/binary"
	"math"
	"testing"
)

const otlpTraceJSON = `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"orders-api"}}]},
"scopeSpans":[{"scope":{"name":"otelhttp"},"spans":[
 {"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174","name":"PATCH /api/profile/{id}","kind":2,
  "startTimeUnixNano":"1765447200000000000","endTimeUnixNano":"1765447200120000000",
  "attributes":[{"key":"http.request.method","value":{"stringValue":"PATCH"}},{"key":"url.path","value":{"stringValue":"/api/profile/12"}},
   {"key":"http.route","value":{"stringValue":"/api/profile/{id}"}},{"key":"http.response.status_code","value":{"intValue":"500"}},
   {"key":"server.address","value":{"stringValue":"localhost"}},{"key":"server.port","value":{"intValue":8080}},
   {"key":"code.filepath","value":{"stringValue":"handlers/profile.go"}},{"key":"code.lineno","value":{"intValue":"112"}},
   {"key":"code.function","value":{"stringValue":"UpdateProfile"}},{"key":"user.id","value":{"intValue":"12"}}],
  "events":[{"timeUnixNano":"1765447200100000000","name":"exception","attributes":[{"key":"exception.type","value":{"stringValue":"*errors.errorString"}},{"key":"exception.message","value":{"stringValue":"invalid date"}}]}],
  "status":{"code":"STATUS_CODE_ERROR","message":"invalid date"}},
 {"traceId":"5b8efff798038103d269b633813fc60c","spanId":"aaa19b7ec3c1b174","parentSpanId":"eee19b7ec3c1b174","name":"UPDATE users","kind":"SPAN_KIND_CLIENT",
  "startTimeUnixNano":"1765447200010000000","endTimeUnixNano":"1765447200014000000",
  "attributes":[{"key":"db.system","value":{"stringValue":"postgresql"}},{"key":"db.query.text","value":{"stringValue":"UPDATE users SET dob = $1 WHERE id = $2"}}]}
]}]}]}`

func TestDecodeTracesJSON(t *testing.T) {
	spans, err := DecodeTraces([]byte(otlpTraceJSON), false)
	if err != nil || len(spans) != 2 {
		t.Fatalf("decode: %v %d", err, len(spans))
	}
	s := spans[0]
	if s.Service != "orders-api" || s.Kind != KindServer || s.Method != "PATCH" || s.Path != "/api/profile/12" ||
		s.Route != "/api/profile/{id}" || s.Status != 500 || s.Host != "localhost:8080" || s.DurationMs != 120 ||
		s.Handler != "handlers/profile.go:112 (UpdateProfile)" || s.Error != "*errors.errorString: invalid date" || s.Attrs["user.id"] != "12" {
		t.Fatalf("server span: %+v", s)
	}
	q := spans[1]
	if q.Kind != KindDB || q.ParentID != s.ID || q.Query == "" || q.DurationMs != 4 {
		t.Fatalf("db span: %+v", q)
	}
}

// ---- a tiny protobuf encoder for tests ----

type pb []byte

func (b pb) tag(num, wire int) pb { return binary.AppendUvarint(b, uint64(num<<3|wire)) }
func (b pb) bytes(num int, v []byte) pb {
	b = b.tag(num, 2)
	b = binary.AppendUvarint(b, uint64(len(v)))
	return append(b, v...)
}
func (b pb) str(num int, s string) pb    { return b.bytes(num, []byte(s)) }
func (b pb) varint(num int, v uint64) pb { return binary.AppendUvarint(b.tag(num, 0), v) }
func (b pb) fixed64(num int, v uint64) pb {
	return binary.LittleEndian.AppendUint64(b.tag(num, 1), v)
}

func kvStr(k, v string) []byte { return pb{}.str(1, k).bytes(2, pb{}.str(1, v)) }
func kvInt(k string, v int64) []byte {
	return pb{}.str(1, k).bytes(2, pb{}.varint(3, uint64(v)))
}

func TestDecodeTracesProtobuf(t *testing.T) {
	span := pb{}.
		bytes(1, []byte{0x5b, 0x8e, 0xff, 0xf7}).
		bytes(2, []byte{0xee, 0xe1}).
		str(5, "GET /api/users").
		varint(6, 2).
		fixed64(7, 1765447200000000000).
		fixed64(8, 1765447200050000000).
		bytes(9, kvStr("http.method", "GET")).
		bytes(9, kvStr("http.target", "/api/users?page=2")).
		bytes(9, kvInt("http.status_code", 200)).
		bytes(9, pb{}.str(1, "ratio").bytes(2, pb{}.fixed64(4, math.Float64bits(0.5)))).
		bytes(15, pb{}.str(2, "").varint(3, 1))
	resource := pb{}.bytes(1, kvStr("service.name", "users"))
	scopeSpans := pb{}.bytes(1, pb{}.str(1, "scope")).bytes(2, span)
	req := pb{}.bytes(1, pb{}.bytes(1, resource).bytes(2, scopeSpans))

	spans, err := DecodeTraces(req, true)
	if err != nil || len(spans) != 1 {
		t.Fatalf("decode: %v %d", err, len(spans))
	}
	s := spans[0]
	if s.TraceID != "5b8efff7" || s.ID != "eee1" || s.Service != "users" || s.Kind != KindServer || s.Method != "GET" ||
		s.Path != "/api/users" || s.Status != 200 || s.DurationMs != 50 || s.Attrs["ratio"] != "0.5" || s.Error != "" {
		t.Fatalf("span: %+v", s)
	}
	if _, err := DecodeTraces([]byte{0x0a, 0x10, 0x01}, true); err == nil {
		t.Fatal("truncated input should fail")
	}
}

func TestDecodeLogs(t *testing.T) {
	js := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}}]},"scopeLogs":[{"logRecords":[
	 {"timeUnixNano":"1765447200000000000","severityNumber":17,"severityText":"ERROR","body":{"stringValue":"payment failed"},
	  "attributes":[{"key":"http.method","value":{"stringValue":"POST"}},{"key":"url.path","value":{"stringValue":"/pay"}}],
	  "traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174"}]}]}]}`
	logs, err := DecodeLogs([]byte(js), false)
	if err != nil || len(logs) != 1 {
		t.Fatalf("decode json: %v %d", err, len(logs))
	}
	l := logs[0]
	if l.Service != "api" || l.Level != LevelError || l.Message != "payment failed" || l.Method != "POST" || l.Path != "/pay" || l.SpanID != "eee19b7ec3c1b174" {
		t.Fatalf("log: %+v", l)
	}

	rec := pb{}.fixed64(1, 1765447200000000000).varint(2, 13).bytes(5, pb{}.str(1, "slow")).bytes(9, []byte{1, 2}).bytes(6, kvStr("k", "v"))
	req := pb{}.bytes(1, pb{}.bytes(1, pb{}.bytes(1, kvStr("service.name", "w"))).bytes(2, pb{}.bytes(2, rec)))
	logs, err = DecodeLogs(req, true)
	if err != nil || len(logs) != 1 || logs[0].Level != LevelWarn || logs[0].Message != "slow" || logs[0].TraceID != "0102" || logs[0].Attrs["k"] != "v" || logs[0].Service != "w" {
		t.Fatalf("decode protobuf: %v %+v", err, logs)
	}
}
