package nextjs

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dineshanjana/devpeek/internal/model"
)

// Next.js writes server-reference-manifest.json into <app>/<distDir>/server/
// for both `next dev` and `next build`. It maps every server action ID to the
// exported function name and the file that defines it. The dist dir is
// ".next" unless the app configures distDir (often ".next-something").
const manifestRel = "server/server-reference-manifest.json"

const (
	cacheTTL      = 30 * time.Second
	resultTTL     = 10 * time.Second
	maxScanDepth  = 4    // how deep below a base dir to look for a .next dir
	maxScanDirs   = 4000 // directories visited per base dir scan
	maxUsageFiles = 8000 // source files read when looking for call sites
	maxUsages     = 5
	maxSourceSize = 1 << 20
)

// Index finds server action manifests near the user's project and answers
// "which function is action <id>?". It is safe for concurrent use.
type Index struct {
	roots []string
	now   func() time.Time

	mu        sync.Mutex
	bases     map[string]baseScan       // base dir -> manifests below it
	manifests map[string]*manifestCache // manifest path -> parsed content
	usages    map[string]usageCache     // appDir|name|defFile -> call sites
	results   map[string]resultCache    // action ID -> last successful lookup
	learned   []string                  // project dirs seen in resolved stacks
}

type resultCache struct {
	at time.Time
	sa *model.ServerAction
}

type baseScan struct {
	at    time.Time
	paths []string
}

type manifestCache struct {
	mtime   time.Time
	appDir  string
	actions map[string]rawAction
}

type usageCache struct {
	at    time.Time
	sites []string
}

type rawAction struct {
	name  string
	file  string
	pages []string
}

// NewIndex creates an Index. roots are directories to search for Next.js
// apps (normally the directory `devpeek start` ran in).
func NewIndex(roots []string) *Index {
	return &Index{
		roots: roots, now: time.Now,
		bases: map[string]baseScan{}, manifests: map[string]*manifestCache{}, usages: map[string]usageCache{},
		results: map[string]resultCache{},
	}
}

// Lookup returns the source of server action id, or nil if no manifest
// knows it. hints are extra directories to search, typically derived from
// the request's resolved stack with ProjectDirs.
func (x *Index) Lookup(id string, hints []string) *model.ServerAction {
	if x == nil || id == "" {
		return nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.learn(hints)
	if c, ok := x.results[id]; ok && x.now().Sub(c.at) <= resultTTL {
		return cloneAction(c.sa)
	}

	var best *manifestCache
	var found rawAction
	for _, p := range x.manifestPaths() {
		m := x.manifest(p)
		if m == nil {
			continue
		}
		if a, ok := m.actions[id]; ok && (best == nil || m.mtime.After(best.mtime)) {
			best, found = m, a
		}
	}
	if best == nil {
		return nil
	}
	sa := &model.ServerAction{Name: found.name, File: filepath.ToSlash(found.file), Pages: found.pages}
	if abs := locate(best.appDir, found.file); abs != "" {
		sa.File = filepath.ToSlash(abs)
		sa.Line = definitionLine(abs, found.name)
		sa.UsedIn = x.usedIn(best.appDir, found.name, abs)
	}
	x.results[id] = resultCache{at: x.now(), sa: sa}
	return cloneAction(sa)
}

// learn remembers project dirs from resolved stacks, so later lookups that
// have no stack (lists, endpoints) can still find the app.
func (x *Index) learn(hints []string) {
	for _, h := range hints {
		known := false
		for _, l := range x.learned {
			if strings.EqualFold(l, h) {
				known = true
				break
			}
		}
		if !known && h != "" {
			x.learned = append(x.learned, h)
			if len(x.learned) > 16 {
				x.learned = x.learned[1:]
			}
		}
	}
}

func cloneAction(sa *model.ServerAction) *model.ServerAction {
	c := *sa
	c.Pages = append([]string(nil), sa.Pages...)
	c.UsedIn = append([]string(nil), sa.UsedIn...)
	return &c
}

// manifestPaths returns every manifest below the roots and learned dirs.
func (x *Index) manifestPaths() []string {
	seen := map[string]bool{}
	var out []string
	bases := append(append([]string(nil), x.roots...), x.learned...)
	for _, base := range bases {
		if base == "" {
			continue
		}
		base = filepath.Clean(base)
		key := strings.ToLower(base)
		if seen[key] {
			continue
		}
		seen[key] = true
		sc, ok := x.bases[key]
		if !ok || x.now().Sub(sc.at) > cacheTTL {
			sc = baseScan{at: x.now(), paths: scanManifests(base)}
			x.bases[key] = sc
		}
		for _, p := range sc.paths {
			if !seen["m:"+p] {
				seen["m:"+p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// scanManifests walks base (bounded) looking for <dir>/.next*/server/
// server-reference-manifest.json.
func scanManifests(base string) []string {
	var out []string
	visited := 0
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if visited >= maxScanDirs {
			return
		}
		visited++
		ents, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, ".next") {
				p := filepath.Join(dir, name, filepath.FromSlash(manifestRel))
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					out = append(out, p)
				}
				continue
			}
			if depth >= maxScanDepth || skipDir(name) {
				continue
			}
			walk(filepath.Join(dir, name), depth+1)
		}
	}
	walk(base, 0)
	sort.Strings(out)
	return out
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "$") {
		return true
	}
	switch strings.ToLower(name) {
	case "node_modules", "vendor", "dist", "build", "out", "coverage", "target", "bin", "obj",
		"appdata", "windows", "program files", "program files (x86)", "library":
		return true
	}
	return false
}

func (x *Index) manifest(path string) *manifestCache {
	st, err := os.Stat(path)
	if err != nil {
		delete(x.manifests, path)
		return nil
	}
	if m, ok := x.manifests[path]; ok && m.mtime.Equal(st.ModTime()) {
		return m
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	actions, err := parseManifest(data)
	if err != nil {
		// Next rewrites the file while compiling; keep the last good copy.
		return x.manifests[path]
	}
	// <appDir>/<distDir>/server/server-reference-manifest.json
	appDir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	m := &manifestCache{mtime: st.ModTime(), appDir: appDir, actions: actions}
	x.manifests[path] = m
	return m
}

// parseManifest reads both the current format (exportedName + filename) and
// older ones where a worker entry is just a module ID string.
func parseManifest(data []byte) (map[string]rawAction, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	out := map[string]rawAction{}
	for _, runtime := range []string{"node", "edge"} {
		raw, ok := doc[runtime]
		if !ok {
			continue
		}
		var entries map[string]struct {
			Workers      map[string]json.RawMessage `json:"workers"`
			ExportedName string                     `json:"exportedName"`
			Filename     string                     `json:"filename"`
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			continue
		}
		for id, e := range entries {
			a := rawAction{name: e.ExportedName, file: e.Filename}
			for page, w := range e.Workers {
				a.pages = append(a.pages, routeOf(page))
				var wk struct {
					ExportedName string `json:"exportedName"`
					Filename     string `json:"filename"`
				}
				if json.Unmarshal(w, &wk) == nil {
					if a.name == "" {
						a.name = wk.ExportedName
					}
					if a.file == "" {
						a.file = wk.Filename
					}
				}
			}
			sort.Strings(a.pages)
			if prev, ok := out[id]; ok && prev.name != "" {
				continue
			}
			out[id] = a
		}
	}
	return out, nil
}

// routeOf turns a worker key like "app/app/[org]/clients/page" into the
// route "/app/[org]/clients". Route groups "(x)" and slots "@x" are dropped.
func routeOf(worker string) string {
	w := strings.TrimPrefix(worker, "app/")
	w = strings.TrimSuffix(w, "page")
	w = strings.TrimSuffix(w, "route")
	var segs []string
	for _, s := range strings.Split(w, "/") {
		if s == "" || (strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")")) || strings.HasPrefix(s, "@") {
			continue
		}
		segs = append(segs, s)
	}
	return "/" + strings.Join(segs, "/")
}

// locate finds the manifest's filename on disk. Turbopack writes it relative
// to the workspace root (e.g. "apps/web/src/x.ts" in a monorepo), webpack
// relative to the app, so try the app dir and then its parents.
func locate(appDir, file string) string {
	if file == "" {
		return ""
	}
	file = strings.TrimPrefix(filepath.FromSlash(file), "."+string(filepath.Separator))
	if filepath.IsAbs(file) {
		if fileExists(file) {
			return file
		}
		return ""
	}
	dir := appDir
	for i := 0; i < 5 && dir != ""; i++ {
		p := filepath.Join(dir, file)
		if fileExists(p) {
			return p
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// definitionLine returns the 1-based line where name is defined, or 0.
func definitionLine(path, name string) int {
	if name == "" {
		return 0
	}
	data, err := readSmall(path)
	if err != nil {
		return 0
	}
	q := regexp.QuoteMeta(name)
	var res []*regexp.Regexp
	if name == "default" {
		res = []*regexp.Regexp{regexp.MustCompile(`^\s*export\s+default\b`)}
	} else {
		res = []*regexp.Regexp{
			regexp.MustCompile(`^\s*export\s+(?:async\s+)?function\s*\*?\s*` + q + `\b`),
			regexp.MustCompile(`^\s*export\s+(?:const|let|var)\s+` + q + `\b`),
			regexp.MustCompile(`\b(?:async\s+)?function\s*\*?\s*` + q + `\b`),
			regexp.MustCompile(`\b(?:const|let|var)\s+` + q + `\s*=`),
		}
	}
	lines := strings.Split(string(data), "\n")
	for _, re := range res {
		for i, l := range lines {
			if re.MatchString(l) {
				return i + 1
			}
		}
	}
	return 0
}

var sourceExts = map[string]bool{".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true}

// usedIn lists up to maxUsages "file:line" places in the app's source that
// reference the action, skipping imports and the definition file.
func (x *Index) usedIn(appDir, name, defFile string) []string {
	if name == "" || name == "default" {
		return nil
	}
	key := strings.ToLower(appDir) + "|" + name + "|" + strings.ToLower(defFile)
	if c, ok := x.usages[key]; ok && x.now().Sub(c.at) <= cacheTTL {
		return c.sites
	}
	word := regexp.MustCompile(`(^|[^A-Za-z0-9_$])` + regexp.QuoteMeta(name) + `($|[^A-Za-z0-9_$])`)
	var sites []string
	files := 0
	_ = filepath.WalkDir(appDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != appDir && (skipDir(d.Name()) || strings.HasPrefix(d.Name(), ".next")) {
				return filepath.SkipDir
			}
			return nil
		}
		if len(sites) >= maxUsages || files >= maxUsageFiles {
			return filepath.SkipAll
		}
		if !sourceExts[strings.ToLower(filepath.Ext(p))] || strings.EqualFold(p, defFile) {
			return nil
		}
		files++
		data, err := readSmall(p)
		if err != nil || !strings.Contains(string(data), name) {
			return nil
		}
		sc := bufio.NewScanner(strings.NewReader(string(data)))
		sc.Buffer(make([]byte, 64*1024), maxSourceSize)
		inImport := false
		for n := 1; sc.Scan(); n++ {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "import ") || strings.HasPrefix(line, "export {") || strings.HasPrefix(line, "export *") {
				// A multi-line "import {" list continues until its "}".
				inImport = strings.Contains(line, "{") && !strings.Contains(line, "}")
				continue
			}
			if inImport {
				if strings.Contains(line, "}") {
					inImport = false
				}
				continue
			}
			if strings.HasPrefix(line, "//") || strings.HasPrefix(line, "*") {
				continue
			}
			if word.MatchString(line) {
				sites = append(sites, filepath.ToSlash(p)+":"+itoa(n))
				if len(sites) >= maxUsages {
					break
				}
			}
		}
		return nil
	})
	x.usages[key] = usageCache{at: x.now(), sites: sites}
	return sites
}

func readSmall(p string) ([]byte, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.Size() > maxSourceSize {
		return nil, fs.ErrInvalid
	}
	return os.ReadFile(p)
}

func itoa(n int) string {
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			break
		}
	}
	return string(b[i:])
}

// ProjectDirs derives directories worth searching from resolved stack
// frames: the folder that holds node_modules for library frames, and the
// parents of the user's own source files.
func ProjectDirs(frames []model.StackFrame) []string {
	var out []string
	seen := map[string]bool{}
	add := func(d string) {
		if d != "" && !seen[strings.ToLower(d)] {
			seen[strings.ToLower(d)] = true
			out = append(out, d)
		}
	}
	for _, f := range frames {
		src := filepath.ToSlash(f.SourceFile)
		if src == "" || !filepath.IsAbs(filepath.FromSlash(src)) {
			continue
		}
		if i := strings.Index(src, "/node_modules/"); i > 0 {
			add(filepath.FromSlash(src[:i]))
			continue
		}
		// For app code, the app dir is a few levels up from the file
		// (e.g. <app>/src/features/x/y.tsx); start from the file's folder
		// and let the bounded scan find the .next dir.
		d := filepath.Dir(filepath.FromSlash(src))
		for i := 0; i < 4; i++ {
			parent := filepath.Dir(d)
			if parent == d {
				break
			}
			d = parent
			if fileExists(filepath.Join(d, "package.json")) {
				break
			}
		}
		add(d)
	}
	return out
}
