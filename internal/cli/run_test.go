package cli

import (
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/backend"
)

func TestLineGrouperKeepsPanicTogether(t *testing.T) {
	var got []backend.Log
	g := &lineGrouper{stream: "stderr", out: func(l backend.Log) { got = append(got, l) }}
	in := `2026/12/11 10:00:00 listening on :8089
2026/12/11 10:00:01 http: panic serving [::1]:5123: assignment to entry in nil map
goroutine 21 [running]:
net/http.(*conn).serve.func1()
	C:/Program Files/Go/src/net/http/server.go:1947 +0xbe
panic({0x7ff6a2c0e0a0?, 0x7ff6a2d4b5c0?})
	C:/Program Files/Go/src/runtime/panic.go:792 +0x132
main.main.func3({0x7ff6a2d50a28, 0xc0001a2000}, 0xc0001b0000)
	C:/src/devpeek/examples/demo/main.go:91 +0x2e

{"level":"INFO","msg":"next request","path":"/api/users"}`
	for _, l := range strings.Split(in, "\n") {
		g.line(l)
	}
	g.close()
	if len(got) != 3 {
		for _, l := range got {
			t.Logf("%s | %q", l.Level, l.Message)
		}
		t.Fatalf("got %d entries, want 3", len(got))
	}
	p := got[1]
	if p.Level != backend.LevelError || !strings.Contains(p.Message, "panic serving") || !strings.Contains(p.Attrs["stack"], "demo/main.go:91") || p.Stream != "stderr" {
		t.Fatalf("panic entry: %+v", p)
	}
	if got[2].Path != "/api/users" || got[2].Attrs["stack"] != "" {
		t.Fatalf("entry after the panic: %+v", got[2])
	}
}

func TestServiceName(t *testing.T) {
	cases := map[string]string{
		"go run ./cmd/api":              "api",
		"go run ./cmd/worker -v":        "worker",
		"node src/server.js":            "",
		"python manage.py runserver":    "",
		"C:/bin/orders-service.exe":     "",
		"go run ./examples/demo -web x": "demo",
	}
	for in, want := range cases {
		got := serviceName(strings.Fields(in))
		if want == "" {
			if got == "" {
				t.Errorf("serviceName(%q) is empty", in)
			}
			continue
		}
		if got != want {
			t.Errorf("serviceName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFirstUserFrame(t *testing.T) {
	stack := "goroutine 7 [running]:\nruntime/debug.Stack()\n\tC:/Go/src/runtime/debug/stack.go:26 +0x5e\n" +
		"github.com/dineshanjana/devpeek/middleware.Handler.func1.1()\n\tc:/x/devpeek/middleware/devpeek.go:143 +0x4fd\n" +
		"main.main.func7({0x7ff6?, 0x3f71?}, 0x3f71?)\n\t/home/me/app/main.go:112 +0x4a\n"
	if got := firstUserFrame(stack); got != "main.main.func7 at /home/me/app/main.go:112" {
		t.Fatalf("got %q", got)
	}
}
