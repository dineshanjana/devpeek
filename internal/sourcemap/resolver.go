// Package sourcemap maps the JavaScript call stack that started a request
// back to original source files (e.g. ProfileForm.tsx:58) using the
// source maps served by the local dev server.
//
// Local-only rule: scripts and source maps are fetched ONLY from loopback
// hosts (localhost, 127.0.0.0/8, ::1). Third-party scripts are left
// unresolved rather than making new outbound requests.
package sourcemap

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	gosm "github.com/go-sourcemap/sourcemap"

	"github.com/dineshanjana/devpeek/internal/model"
)

const (
	cacheTTL     = 60 * time.Second
	maxFetchSize = 64 << 20
)

// Resolver resolves stack frames. It is safe for concurrent use.
type Resolver struct {
	roots  []string
	client *http.Client

	mu    sync.Mutex
	cache map[string]cacheEntry // script URL -> consumer (nil = no map)
	dirs  map[string]dirsEntry  // root -> immediate subfolders
}

type dirsEntry struct {
	at   time.Time
	dirs []string
}

type cacheEntry struct {
	c  *gosm.Consumer
	at time.Time
}

// New creates a resolver. roots are folders used to locate source files.
func New(roots []string) *Resolver {
	return &Resolver{
		roots:  roots,
		client: &http.Client{Timeout: 5 * time.Second},
		cache:  map[string]cacheEntry{},
		dirs:   map[string]dirsEntry{},
	}
}

// Resolve fills Source* fields of the initiator's frames and picks the
// first frame from the user's own code as SentBy. It returns a new value.
func (r *Resolver) Resolve(ctx context.Context, in *model.Initiator) *model.Initiator {
	if in == nil || len(in.Stack) == 0 {
		return in
	}
	out := *in
	out.Stack = make([]model.StackFrame, len(in.Stack))
	for i, f := range in.Stack {
		out.Stack[i] = r.resolveFrame(ctx, f)
	}
	out.SentBy = nil
	for i := range out.Stack {
		if !out.Stack[i].Library {
			f := out.Stack[i]
			out.SentBy = &f
			break
		}
	}
	out.Resolved = true
	return &out
}

// ResolveFrames resolves a plain list of frames (console stacks).
func (r *Resolver) ResolveFrames(ctx context.Context, frames []model.StackFrame) []model.StackFrame {
	out := make([]model.StackFrame, len(frames))
	for i, f := range frames {
		out[i] = r.resolveFrame(ctx, f)
	}
	return out
}

func (r *Resolver) resolveFrame(ctx context.Context, f model.StackFrame) model.StackFrame {
	if strings.HasPrefix(f.URL, "webpack-internal:///") {
		// webpack eval-* devtools: the URL already names the module.
		f.SourceFile = r.localPath(strings.TrimPrefix(f.URL, "webpack-internal:///"))
		f.SourceLine, f.SourceColumn = f.Line, f.Column
		f.Library = IsLibraryPath(f.SourceFile)
		return f
	}
	if c := r.consumer(ctx, f.URL); c != nil {
		// go-sourcemap: generated line is 1-based, column 0-based.
		if src, name, line, col, ok := c.Source(f.Line, f.Column-1); ok && src != "" {
			f.SourceFile = r.localPath(src)
			f.SourceLine = line
			f.SourceColumn = col + 1
			if f.Function == "" && name != "" {
				f.Function = name
			}
		}
	}
	if f.SourceFile == "" && isLoopbackURL(f.URL) {
		// No source map: if the served file exists under a project root, point at it.
		if p := r.localPath(f.URL); filepath.IsAbs(p) && fileExists(p) {
			f.SourceFile, f.SourceLine, f.SourceColumn = p, f.Line, f.Column
		}
	}
	file, _ := f.Location()
	f.Library = IsLibraryPath(file) || IsLibraryPath(f.URL)
	return f
}

var libraryMarkers = []string{
	"/node_modules/", "node_modules/", "/.vite/deps/", "/@vite/", "/@react-refresh",
	"webpack/bootstrap", "webpack/runtime", "/_next/static/chunks/framework",
	"react-dom", "react.development", "scheduler.development", "zone.js",
	"chrome-extension://", "/polyfills", "<anonymous>",
	"[turbopack]/", "turbopack:///[turbopack]", "[next]/",
}

// IsLibraryPath reports whether a file looks like third-party or
// framework code rather than the user's own source.
func IsLibraryPath(p string) bool {
	if p == "" {
		return true
	}
	lp := strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	for _, m := range libraryMarkers {
		if strings.Contains(lp, m) {
			return true
		}
	}
	return false
}

// consumer returns the parsed source map for a script URL, or nil.
func (r *Resolver) consumer(ctx context.Context, scriptURL string) *gosm.Consumer {
	if !isLoopbackURL(scriptURL) {
		return nil
	}
	r.mu.Lock()
	if e, ok := r.cache[scriptURL]; ok && time.Since(e.at) < cacheTTL {
		r.mu.Unlock()
		return e.c
	}
	r.mu.Unlock()

	c := r.load(ctx, scriptURL)
	r.mu.Lock()
	r.cache[scriptURL] = cacheEntry{c: c, at: time.Now()}
	if len(r.cache) > 2000 {
		for k, e := range r.cache {
			if time.Since(e.at) > cacheTTL {
				delete(r.cache, k)
			}
		}
	}
	r.mu.Unlock()
	return c
}

var mapURLRe = regexp.MustCompile(`(?m)[#@]\s*sourceMappingURL=([^\s'"*]+)\s*(?:\*/)?\s*$`)

func (r *Resolver) load(ctx context.Context, scriptURL string) *gosm.Consumer {
	body, header, err := r.fetch(ctx, scriptURL)
	if err != nil {
		return nil
	}
	mapRef := header.Get("SourceMap")
	if mapRef == "" {
		mapRef = header.Get("X-SourceMap")
	}
	if mapRef == "" {
		all := mapURLRe.FindAllSubmatch(body, -1)
		if len(all) == 0 {
			return nil
		}
		mapRef = string(all[len(all)-1][1])
	}
	var data []byte
	mapURL := scriptURL + ".map"
	if strings.HasPrefix(mapRef, "data:") {
		data, err = decodeDataURI(mapRef)
		if err != nil {
			return nil
		}
		mapURL = scriptURL
	} else {
		base, err := url.Parse(scriptURL)
		if err != nil {
			return nil
		}
		ref, err := url.Parse(mapRef)
		if err != nil {
			return nil
		}
		mapURL = base.ResolveReference(ref).String()
		if !isLoopbackURL(mapURL) {
			return nil
		}
		data, _, err = r.fetch(ctx, mapURL)
		if err != nil {
			return nil
		}
	}
	c, err := gosm.Parse(mapURL, data)
	if err != nil {
		return nil
	}
	return c
}

func (r *Resolver) fetch(ctx context.Context, u string) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchSize))
	return b, resp.Header, err
}

func decodeDataURI(s string) ([]byte, error) {
	meta, payload, ok := strings.Cut(strings.TrimPrefix(s, "data:"), ",")
	if !ok {
		return nil, fmt.Errorf("bad data uri")
	}
	if strings.HasSuffix(meta, ";base64") {
		return base64.StdEncoding.DecodeString(payload)
	}
	dec, err := url.PathUnescape(payload)
	return []byte(dec), err
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	h := u.Hostname()
	if strings.EqualFold(h, "localhost") || strings.HasSuffix(strings.ToLower(h), ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// localPath turns a source-map source (URL or bundler path) into the most
// useful path: an existing file on disk if one can be found, otherwise a
// clean project-relative path such as "src/components/ProfileForm.tsx".
func (r *Resolver) localPath(src string) string {
	p := src
	if u, err := url.Parse(src); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		p = u.Path
	}
	// Turbopack: "turbopack:///[project]/apps/web/src/x.tsx" (older Next.js 15)
	// or "[project]/apps/web/src/x.tsx", relative to the workspace root.
	p = strings.TrimPrefix(p, "turbopack:///")
	p = strings.TrimPrefix(p, "turbopack://")
	p = strings.TrimPrefix(p, "[project]/")
	if i := strings.Index(p, " ["); i > 0 { // module IDs: "x.tsx [app-client] (ecmascript)"
		p = p[:i]
	}
	for _, prefix := range []string{"webpack:///", "webpack://", "file:///", "file://"} {
		if strings.HasPrefix(p, prefix) {
			p = strings.TrimPrefix(p, prefix)
			if prefix == "webpack://" {
				// webpack://<project-name>/./src/x.ts
				if i := strings.Index(p, "/"); i >= 0 {
					p = p[i+1:]
				}
			}
		}
	}
	p = strings.TrimPrefix(p, "/@fs/")
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	p, _ = url.PathUnescape(p)
	p = strings.TrimPrefix(p, "./")

	// Absolute path that exists (Vite often emits absolute file paths).
	if fileExists(p) {
		return filepath.Clean(p)
	}
	if len(p) > 3 && p[0] == '/' && p[2] == ':' { // "/C:/Users/..."
		if fileExists(p[1:]) {
			return filepath.Clean(p[1:])
		}
	}
	rel := strings.TrimLeft(p, "/")
	for _, root := range r.roots {
		cand := filepath.Join(root, filepath.FromSlash(rel))
		if fileExists(cand) {
			return cand
		}
	}
	// Devpeek is often started in a folder above the project (for example a
	// root holding frontend/ and backend/), so also try one level down.
	for _, root := range r.roots {
		for _, sub := range r.subdirs(root) {
			cand := filepath.Join(sub, filepath.FromSlash(rel))
			if fileExists(cand) {
				return cand
			}
		}
	}
	return rel
}

// LocalPath maps a bundler path, URL or file path to a file in the project
// when one exists (else a cleaned relative path).
func (r *Resolver) LocalPath(src string) string { return r.localPath(src) }

// Rel shows p relative to the project root that contains it, with forward
// slashes, or p unchanged when it lies outside every root.
func (r *Resolver) Rel(p string) string {
	for _, root := range r.roots {
		if root == "" {
			continue
		}
		rel, err := filepath.Rel(root, p)
		if err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(p)
}

// subdirs lists a root's immediate child folders (cached for a minute).
func (r *Resolver) subdirs(root string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.dirs[root]; ok && time.Since(c.at) < time.Minute {
		return c.dirs
	}
	var out []string
	if ents, err := os.ReadDir(root); err == nil {
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() && !strings.HasPrefix(n, ".") && n != "node_modules" {
				out = append(out, filepath.Join(root, n))
			}
		}
	}
	if len(out) > 200 {
		out = out[:200]
	}
	r.dirs[root] = dirsEntry{at: time.Now(), dirs: out}
	return out
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
