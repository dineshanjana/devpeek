package sourcemap

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Mappings "AAAA;AACA;AAEA": generated lines 1,2,3 (col 0) map to original
// lines 1,2,4 of src/components/ProfileForm.tsx.
const testMap = `{"version":3,"sources":["../src/components/ProfileForm.tsx"],"names":[],"mappings":"AAAA;AACA;AAEA"}`

func TestResolveViaSourceMap(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/assets/app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("a();\nb();\nfetch('/api/profile');\n//# sourceMappingURL=app.js.map\n"))
	})
	mux.HandleFunc("/assets/app.js.map", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(testMap)) })
	srv := httptest.NewServer(mux) // listens on 127.0.0.1: loopback, so allowed
	defer srv.Close()

	r := New(nil)
	in := &model.Initiator{Type: "script", Stack: []model.StackFrame{
		{Function: "fetch", URL: srv.URL + "/node_modules/.vite/deps/react-dom.js", Line: 10, Column: 1},
		{Function: "handleSave", URL: srv.URL + "/assets/app.js", Line: 3, Column: 1},
	}}
	out := r.Resolve(context.Background(), in)
	if !out.Resolved || out.SentBy == nil {
		t.Fatalf("not resolved: %+v", out)
	}
	if out.SentBy.SourceFile != "src/components/ProfileForm.tsx" || out.SentBy.SourceLine != 4 {
		t.Errorf("sent by = %s:%d", out.SentBy.SourceFile, out.SentBy.SourceLine)
	}
	if !out.Stack[0].Library {
		t.Error("react-dom frame should be marked as library")
	}
	if in.Stack[1].SourceFile != "" {
		t.Error("Resolve must not mutate its input")
	}
}

func TestInlineDataURIMap(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/src/App.tsx", func(w http.ResponseWriter, r *http.Request) {
		// Vite-style inline map (base64 of testMap).
		w.Write([]byte("x\ny\nz\n//# sourceMappingURL=data:application/json;base64,eyJ2ZXJzaW9uIjozLCJzb3VyY2VzIjpbIi4uL3NyYy9jb21wb25lbnRzL1Byb2ZpbGVGb3JtLnRzeCJdLCJuYW1lcyI6W10sIm1hcHBpbmdzIjoiQUFBQTtBQUNBO0FBRUEifQ==\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := New(nil).resolveFrame(context.Background(), model.StackFrame{URL: srv.URL + "/src/App.tsx", Line: 2, Column: 1})
	if f.SourceLine != 2 || f.SourceFile == "" {
		t.Errorf("inline map: %+v", f)
	}
}

func TestNonLoopbackIsNotFetched(t *testing.T) {
	if isLoopbackURL("https://cdn.example.com/app.js") {
		t.Error("remote URL treated as loopback")
	}
	for _, u := range []string{"http://localhost:3000/a.js", "http://127.0.0.1:5173/a.js", "http://[::1]:8080/a.js", "http://app.localhost/a.js"} {
		if !isLoopbackURL(u) {
			t.Errorf("%s should be loopback", u)
		}
	}
}

func TestLocalPathCleanup(t *testing.T) {
	r := New(nil)
	cases := map[string]string{
		"webpack://my-app/./src/api/client.ts":     "src/api/client.ts",
		"http://localhost:3000/src/App.tsx?t=1234": "src/App.tsx",
		"/@fs/does/not/exist/src/x.ts":             "does/not/exist/src/x.ts",
	}
	for in, want := range cases {
		if got := r.localPath(in); got != want {
			t.Errorf("localPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLocalPathTurbopack(t *testing.T) {
	// Started in a parent folder (like C:\projects\myapp) that
	// holds the frontend repo one level down.
	root := t.TempDir()
	file := filepath.Join(root, "frontend", "apps", "web", "src", "app", "page.tsx")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := New([]string{root})
	for _, in := range []string{
		"turbopack:///[project]/apps/web/src/app/page.tsx",
		"[project]/apps/web/src/app/page.tsx",
		"[project]/apps/web/src/app/page.tsx [app-client] (ecmascript)",
	} {
		if got := r.localPath(in); !strings.EqualFold(filepath.Clean(got), file) {
			t.Errorf("localPath(%q) = %q, want %q", in, got, file)
		}
	}
	if !IsLibraryPath("turbopack:///[turbopack]/browser/runtime.ts") {
		t.Error("turbopack runtime should count as library code")
	}
}
