package agentrun

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRelInsideProject(t *testing.T) {
	root := t.TempDir()
	cases := map[string]string{
		filepath.Join(root, "src", "App.tsx"):     "src/App.tsx",
		filepath.Join(root, "..foo"):              "..foo",
		filepath.Join(filepath.Dir(root), "x.go"): filepath.Join(filepath.Dir(root), "x.go"),
		"relative/path.go":                        "relative/path.go",
	}
	for in, want := range cases {
		if got := rel(root, in); got != want {
			t.Errorf("rel(%q) = %q, want %q", in, got, want)
		}
	}
}

// The project is opened through a symbolic link but the agent reports files
// by their real path, as happens with /var → /private/var on macOS.
func TestRelThroughSymlink(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symbolic links not available:", err)
	}
	if err := os.WriteFile(filepath.Join(real, "src", "App.tsx"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(real, "src", "App.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	if got := rel(link, resolved); got != "src/App.tsx" {
		t.Errorf("real path under linked project: got %q", got)
	}
	if got := rel(resolved[:len(resolved)-len("src/App.tsx")-1], filepath.Join(link, "src", "App.tsx")); got != "src/App.tsx" {
		t.Errorf("linked path under real project: got %q", got)
	}
}
