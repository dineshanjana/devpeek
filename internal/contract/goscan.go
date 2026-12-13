package contract

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// GoIndex is a parsed Go source tree: routes, handlers and struct types.
// It uses go/ast only (no type checking), so it works on any project
// without building it.
type GoIndex struct {
	Root    string
	fset    *token.FileSet
	files   []*goFile
	types   map[string]map[string]*typeDecl // dir -> name -> decl
	byName  map[string][]*typeDecl
	funcs   map[string]map[string]*ast.FuncDecl // dir -> name -> func
	methods map[string][]*ast.FuncDecl          // method name -> decls
	custom  map[string]bool                     // dir+"."+type with UnmarshalJSON
	fileOf  map[ast.Node]*goFile
	Routes  []*Route
}

type goFile struct {
	path    string // absolute
	rel     string // relative to Root, slash-separated
	dir     string
	pkg     string
	ast     *ast.File
	imports map[string]string // local name -> import path
}

type typeDecl struct {
	name string
	spec *ast.TypeSpec
	file *goFile
}

// Route is a registered HTTP route.
type Route struct {
	Method  string // "" = any method
	Path    string // as registered, with group prefixes
	segs    []string
	wild    bool // ends with a catch-all
	handler ast.Expr
	file    *goFile
	Line    int
}

// Label is "PATCH /api/profile".
func (r *Route) Label() string {
	m := r.Method
	if m == "" {
		m = "ANY"
	}
	return m + " " + r.Path
}

const maxGoFiles = 5000

// ScanGo parses every .go file under root (skipping tests, vendor,
// node_modules and hidden folders).
func ScanGo(root string) (*GoIndex, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", root)
	}
	idx := &GoIndex{Root: abs, fset: token.NewFileSet(), types: map[string]map[string]*typeDecl{},
		byName: map[string][]*typeDecl{}, funcs: map[string]map[string]*ast.FuncDecl{},
		methods: map[string][]*ast.FuncDecl{}, custom: map[string]bool{}, fileOf: map[ast.Node]*goFile{}}
	err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != abs && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "vendor" || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		if len(idx.files) >= maxGoFiles {
			return filepath.SkipAll
		}
		f, err := parser.ParseFile(idx.fset, path, nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return nil // skip files that don't parse
		}
		rel, _ := filepath.Rel(abs, path)
		gf := &goFile{path: path, rel: filepath.ToSlash(rel), dir: filepath.Dir(path), pkg: f.Name.Name, ast: f, imports: map[string]string{}}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			local := p[strings.LastIndex(p, "/")+1:]
			if im.Name != nil {
				local = im.Name.Name
			}
			gf.imports[local] = p
		}
		idx.files = append(idx.files, gf)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(idx.files) == 0 {
		return nil, fmt.Errorf("no Go files found under %s", root)
	}
	for _, f := range idx.files {
		idx.collect(f)
	}
	for _, f := range idx.files {
		idx.findRoutes(f)
	}
	return idx, nil
}

func (idx *GoIndex) collect(f *goFile) {
	for _, d := range f.ast.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, s := range d.Specs {
				ts, ok := s.(*ast.TypeSpec)
				if !ok {
					continue
				}
				td := &typeDecl{name: ts.Name.Name, spec: ts, file: f}
				if idx.types[f.dir] == nil {
					idx.types[f.dir] = map[string]*typeDecl{}
				}
				idx.types[f.dir][td.name] = td
				idx.byName[td.name] = append(idx.byName[td.name], td)
			}
		case *ast.FuncDecl:
			idx.fileOf[d] = f
			if d.Recv == nil {
				if idx.funcs[f.dir] == nil {
					idx.funcs[f.dir] = map[string]*ast.FuncDecl{}
				}
				idx.funcs[f.dir][d.Name.Name] = d
				continue
			}
			idx.methods[d.Name.Name] = append(idx.methods[d.Name.Name], d)
			if d.Name.Name == "UnmarshalJSON" && len(d.Recv.List) == 1 {
				if n := recvTypeName(d.Recv.List[0].Type); n != "" {
					idx.custom[f.dir+"."+n] = true
				}
			}
		}
	}
}

func recvTypeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvTypeName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return recvTypeName(t.X)
	}
	return ""
}

func (idx *GoIndex) pos(n ast.Node) token.Position { return idx.fset.Position(n.Pos()) }

// loc is "rel/file.go:12".
func (idx *GoIndex) loc(f *goFile, n ast.Node) string {
	return fmt.Sprintf("%s:%d", f.rel, idx.pos(n).Line)
}

// ---- routes ----

var upperMethods = map[string]string{"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE", "HEAD": "HEAD", "OPTIONS": "OPTIONS"}
var titleMethods = map[string]string{"Get": "GET", "Post": "POST", "Put": "PUT", "Patch": "PATCH", "Delete": "DELETE", "Head": "HEAD", "Options": "OPTIONS"}

// findRoutes looks for route registrations:
//
//	mux.HandleFunc("PATCH /api/profile", h)        net/http (1.22+)
//	r.HandleFunc("/p", h).Methods("PATCH")          gorilla/mux
//	r.PATCH("/p", h) / g := r.Group("/api")         gin, echo
//	r.Patch("/p", h) / r.Route("/api", func(r…))    chi, fiber
func (idx *GoIndex) findRoutes(f *goFile) {
	for _, d := range f.ast.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		prefixes := map[string]string{} // variable -> path prefix
		done := map[*ast.CallExpr]bool{}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				// g := r.Group("/api")
				for i, rhs := range n.Rhs {
					if i >= len(n.Lhs) {
						break
					}
					if id, ok := n.Lhs[i].(*ast.Ident); ok {
						if p, ok := idx.groupPrefix(rhs, prefixes); ok {
							prefixes[id.Name] = p
						}
					}
				}
			case *ast.CallExpr:
				if done[n] {
					return true
				}
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				name := sel.Sel.Name
				switch {
				case name == "Route" && len(n.Args) == 2:
					// chi: r.Route("/api", func(r chi.Router) { ... })
					if lit, ok := n.Args[1].(*ast.FuncLit); ok {
						if p, ok := strLit(n.Args[0]); ok && len(lit.Type.Params.List) > 0 && len(lit.Type.Params.List[0].Names) > 0 {
							prefixes[lit.Type.Params.List[0].Names[0].Name] = idx.prefixOf(sel.X, prefixes) + p
						}
					}
				case name == "Methods":
					// gorilla: r.HandleFunc("/p", h).Methods("PATCH", "PUT")
					if inner, ok := sel.X.(*ast.CallExpr); ok {
						if isel, ok := inner.Fun.(*ast.SelectorExpr); ok && (isel.Sel.Name == "HandleFunc" || isel.Sel.Name == "Handle") && len(inner.Args) >= 2 {
							if p, ok := strLit(inner.Args[0]); ok {
								for _, a := range n.Args {
									if m, ok := strLit(a); ok {
										idx.addRoute(f, strings.ToUpper(m), idx.prefixOf(isel.X, prefixes)+p, inner.Args[1], inner)
									}
								}
								done[inner] = true
							}
						}
					}
				case name == "HandleFunc" || name == "Handle":
					if len(n.Args) >= 2 {
						if p, ok := strLit(n.Args[0]); ok {
							method := ""
							if m, rest, ok := strings.Cut(p, " "); ok && upperMethods[m] != "" {
								method, p = m, strings.TrimSpace(rest)
							}
							if strings.HasPrefix(p, "/") {
								idx.addRoute(f, method, idx.prefixOf(sel.X, prefixes)+p, n.Args[len(n.Args)-1], n)
							}
						}
					}
				case upperMethods[name] != "" || titleMethods[name] != "" || name == "Any" || name == "All":
					if len(n.Args) >= 2 {
						if p, ok := strLit(n.Args[0]); ok && strings.HasPrefix(p, "/") {
							m := upperMethods[name]
							if m == "" {
								m = titleMethods[name]
							}
							idx.addRoute(f, m, idx.prefixOf(sel.X, prefixes)+p, n.Args[len(n.Args)-1], n)
						}
					}
				}
			}
			return true
		})
	}
}

// groupPrefix recognises r.Group("/api") (gin, echo, fiber) and
// chi's r.With(...) / r.Group(func) (no prefix).
func (idx *GoIndex) groupPrefix(e ast.Expr, prefixes map[string]string) (string, bool) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	switch sel.Sel.Name {
	case "Group", "Subrouter", "PathPrefix":
		p := ""
		if len(call.Args) > 0 {
			p, _ = strLit(call.Args[0])
		}
		if sel.Sel.Name == "Subrouter" {
			// gorilla: r.PathPrefix("/api").Subrouter()
			return idx.prefixOf(sel.X, prefixes), true
		}
		return idx.prefixOf(sel.X, prefixes) + p, true
	}
	return "", false
}

func (idx *GoIndex) prefixOf(e ast.Expr, prefixes map[string]string) string {
	switch x := e.(type) {
	case *ast.Ident:
		return prefixes[x.Name]
	case *ast.CallExpr:
		if p, ok := idx.groupPrefix(x, prefixes); ok {
			return p
		}
	}
	return ""
}

func (idx *GoIndex) addRoute(f *goFile, method, path string, handler ast.Expr, at ast.Node) {
	path = strings.ReplaceAll(path, "//", "/")
	r := &Route{Method: method, Path: path, handler: handler, file: f, Line: idx.pos(at).Line}
	for _, s := range strings.Split(strings.Trim(path, "/"), "/") {
		switch {
		case s == "":
		case strings.HasPrefix(s, "*") || s == "{$}" || strings.HasSuffix(s, "...}"):
			r.wild = s != "{$}"
		case strings.HasPrefix(s, ":") || (strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")):
			r.segs = append(r.segs, "*")
		default:
			r.segs = append(r.segs, s)
		}
	}
	if strings.HasSuffix(path, "/") && method == "" && len(r.segs) > 0 {
		r.wild = true // net/http subtree pattern "/api/"
	}
	idx.Routes = append(idx.Routes, r)
}

// MatchRoute finds the most specific route for a request.
func (idx *GoIndex) MatchRoute(method, path string) *Route {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if len(segs) == 1 && segs[0] == "" {
		segs = nil
	}
	var best *Route
	bestScore := -1
	for _, r := range idx.Routes {
		if r.Method != "" && r.Method != method {
			continue
		}
		if len(r.segs) > len(segs) || (!r.wild && len(r.segs) != len(segs)) {
			continue
		}
		score, ok := 0, true
		for i, s := range r.segs {
			switch {
			case s == "*":
				score++
			case s == segs[i]:
				score += 10
			default:
				ok = false
			}
			if !ok {
				break
			}
		}
		if !ok {
			continue
		}
		if r.Method != "" {
			score += 5
		}
		if !r.wild {
			score += 3
		}
		if score > bestScore {
			best, bestScore = r, score
		}
	}
	return best
}

func strLit(e ast.Expr) (string, bool) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(bl.Value)
	return s, err == nil
}

// ---- handlers ----

// handlerBody is a resolved handler: its body and the file it is in.
type handlerBody struct {
	body *ast.BlockStmt
	typ  *ast.FuncType
	file *goFile
	name string
	loc  string
}

// resolveHandler follows a route's handler expression to a function body.
func (idx *GoIndex) resolveHandler(e ast.Expr, f *goFile, depth int) *handlerBody {
	if depth > 4 || e == nil {
		return nil
	}
	switch x := e.(type) {
	case *ast.FuncLit:
		return &handlerBody{body: x.Body, typ: x.Type, file: f, name: "func literal", loc: idx.loc(f, x)}
	case *ast.Ident:
		if fd := idx.funcs[f.dir][x.Name]; fd != nil {
			return idx.fromDecl(fd)
		}
		if fd := idx.uniqueFunc(x.Name, ""); fd != nil {
			return idx.fromDecl(fd)
		}
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if _, isImport := f.imports[pkg.Name]; isImport {
				if fd := idx.uniqueFunc(x.Sel.Name, pkg.Name); fd != nil {
					return idx.fromDecl(fd)
				}
				return nil
			}
		}
		// Method value: h.UpdateProfile. Prefer the same folder.
		var pick *ast.FuncDecl
		for _, m := range idx.methods[x.Sel.Name] {
			if idx.fileOf[m].dir == f.dir {
				pick = m
				break
			}
		}
		if pick == nil && len(idx.methods[x.Sel.Name]) == 1 {
			pick = idx.methods[x.Sel.Name][0]
		}
		if pick != nil {
			return idx.fromDecl(pick)
		}
	case *ast.CallExpr:
		// http.HandlerFunc(fn), middleware(fn), adapt(h.Method)
		for _, a := range x.Args {
			if h := idx.resolveHandler(a, f, depth+1); h != nil {
				return h
			}
		}
	case *ast.UnaryExpr:
		return idx.resolveHandler(x.X, f, depth+1)
	}
	return nil
}

func (idx *GoIndex) fromDecl(fd *ast.FuncDecl) *handlerBody {
	if fd.Body == nil {
		return nil
	}
	f := idx.fileOf[fd]
	name := fd.Name.Name
	if fd.Recv != nil && len(fd.Recv.List) > 0 {
		name = recvTypeName(fd.Recv.List[0].Type) + "." + name
	}
	return &handlerBody{body: fd.Body, typ: fd.Type, file: f, name: f.pkg + "." + name, loc: idx.loc(f, fd)}
}

// uniqueFunc finds a top-level function by name, preferring package pkg.
func (idx *GoIndex) uniqueFunc(name, pkg string) *ast.FuncDecl {
	var found []*ast.FuncDecl
	for _, fs := range idx.funcs {
		if fd := fs[name]; fd != nil {
			if pkg != "" && idx.fileOf[fd].pkg == pkg {
				return fd
			}
			found = append(found, fd)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return nil
}

// handlerAt finds the innermost function containing file:line, for a
// "served by" location reported by the Devpeek middleware.
func (idx *GoIndex) handlerAt(file string, line int) *handlerBody {
	file = filepath.ToSlash(file)
	var gf *goFile
	for _, f := range idx.files {
		if f.rel == file || strings.HasSuffix(f.rel, "/"+file) || strings.HasSuffix(file, "/"+f.rel) || filepath.ToSlash(f.path) == file {
			gf = f
			break
		}
	}
	if gf == nil {
		return nil
	}
	var best *handlerBody
	ast.Inspect(gf.ast, func(n ast.Node) bool {
		var body *ast.BlockStmt
		var typ *ast.FuncType
		name := "func literal"
		switch x := n.(type) {
		case *ast.FuncDecl:
			body, typ, name = x.Body, x.Type, gf.pkg+"."+x.Name.Name
		case *ast.FuncLit:
			body, typ = x.Body, x.Type
		default:
			return true
		}
		if body == nil {
			return true
		}
		start, end := idx.fset.Position(n.Pos()).Line, idx.fset.Position(n.End()).Line
		if line >= start && line <= end {
			best = &handlerBody{body: body, typ: typ, file: gf, name: name, loc: fmt.Sprintf("%s:%d", gf.rel, start)}
		}
		return true
	})
	return best
}
