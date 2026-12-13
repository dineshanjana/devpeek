package contract

import (
	"go/ast"
	"reflect"
	"strconv"
	"strings"
)

// Type is the expected shape of a JSON value, from a Go type or an
// OpenAPI schema.
type Type struct {
	Kind     string   // string, integer, number, boolean, object, array, map, any
	Fields   []*Field // object
	Elem     *Type    // array items, map values
	Nullable bool
	Format   string // date, date-time, email, uuid, uri
	Enum     []string
	Alts     []*Type // oneOf/anyOf: valid if any alternative is
	Closed   bool    // unknown fields are rejected
	Name     string  // type name, for messages
	Loc      string  // where it is declared
	// Go decoding rules apply: keys match case-insensitively, unknown
	// fields are ignored (unless Closed), null leaves the zero value.
	Go bool
	// StringEncoded: Go `json:",string"` — a number or bool sent as a string.
	StringEncoded bool
}

// Field is an object property.
type Field struct {
	Name     string // JSON name
	GoName   string
	Type     *Type
	Required bool
	Loc      string
}

// Field returns the field matching a JSON key: exact, then (Go only)
// case-insensitive.
func (t *Type) Field(key string) (f *Field, exact bool) {
	for _, f := range t.Fields {
		if f.Name == key {
			return f, true
		}
	}
	if t.Go {
		for _, f := range t.Fields {
			if strings.EqualFold(f.Name, key) {
				return f, false
			}
		}
	}
	return nil, false
}

// Describe is a short type description: "integer", "string (date)",
// "object UpdateProfileRequest".
func (t *Type) Describe() string {
	if t == nil {
		return "any"
	}
	d := t.Kind
	switch {
	case t.Kind == "object" && t.Name != "":
		d = "object " + t.Name
	case t.Kind == "array" && t.Elem != nil:
		d = "array of " + t.Elem.Describe()
	case t.Kind == "map" && t.Elem != nil:
		d = "object of " + t.Elem.Describe()
	case len(t.Alts) > 0:
		var parts []string
		for _, a := range t.Alts {
			parts = append(parts, a.Describe())
		}
		d = strings.Join(parts, " or ")
	}
	if t.Format != "" {
		d += " (" + t.Format + ")"
	}
	if t.StringEncoded {
		d += " encoded as a string"
	}
	if t.Nullable {
		d += " or null"
	}
	return d
}

// ---- decode targets ----

// bodyTarget is what a handler decodes the request body into.
type bodyTarget struct {
	typ    ast.Expr // the Go type expression
	file   *goFile
	closed bool   // DisallowUnknownFields
	via    string // "json.NewDecoder(...).Decode", "c.ShouldBindJSON", ...
	loc    string
}

var bindNames = map[string]bool{
	"ShouldBindJSON": true, "BindJSON": true, "ShouldBind": true, "Bind": true, "MustBindWith": true,
	"ShouldBindWith": true, "BodyParser": true, "DecodeJSON": true, "ReadJSON": true, "Unmarshal": true,
}

// findBodyTarget looks through a handler (and functions it passes the
// request to, two levels deep) for the value the JSON body is decoded into.
func (idx *GoIndex) findBodyTarget(h *handlerBody, depth int) *bodyTarget {
	if h == nil || h.body == nil || depth > 2 {
		return nil
	}
	closed := false
	ast.Inspect(h.body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "DisallowUnknownFields" {
				closed = true
			}
		}
		return true
	})
	var best *bodyTarget
	bestRank := 99
	var callees []ast.Expr
	reqNames := requestParams(h.typ)
	ast.Inspect(h.body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, recv := callName(c.Fun)
		rank, argIdx := 99, -1
		switch {
		case name == "Decode" && len(c.Args) == 1:
			// json.NewDecoder(r.Body).Decode(&v), or dec.Decode(&v) after
			// dec := json.NewDecoder(r.Body).
			rank, argIdx = 2, 0
			if chainHas(recv, "NewDecoder") || decoderVar(recv, h) {
				rank = 0
			}
		case name == "Unmarshal" && len(c.Args) == 2:
			rank, argIdx = 1, 1
		case bindNames[name]:
			rank, argIdx = 1, 0
		default:
			ln := strings.ToLower(name)
			if strings.Contains(ln, "decode") || strings.Contains(ln, "bind") || strings.Contains(ln, "parsebody") || strings.Contains(ln, "readjson") {
				rank = 3
				// generic helper: decode[T](r) or decodeJSON(r, &v)
				if ix, ok := c.Fun.(*ast.IndexExpr); ok && rank < bestRank {
					best = &bodyTarget{typ: ix.Index, file: h.file, via: name + "[T]", loc: idx.loc(h.file, c)}
					bestRank = rank
					return true
				}
				for i, a := range c.Args {
					if u, ok := a.(*ast.UnaryExpr); ok && u.Op.String() == "&" {
						argIdx = i
						break
					}
				}
			}
		}
		if argIdx >= 0 && argIdx < len(c.Args) && rank < bestRank {
			if t := idx.targetType(c.Args[argIdx], h); t != nil {
				best = &bodyTarget{typ: t, file: h.file, via: describeCall(c.Fun), loc: idx.loc(h.file, c)}
				bestRank = rank
			}
		}
		// Helpers that receive the request: s.updateProfile(w, r)
		for _, a := range c.Args {
			if id, ok := a.(*ast.Ident); ok && reqNames[id.Name] {
				callees = append(callees, c.Fun)
				break
			}
		}
		return true
	})
	if best != nil {
		best.closed = closed
		return best
	}
	for _, fn := range callees {
		if sub := idx.resolveHandler(fn, h.file, 0); sub != nil && sub.body != h.body {
			if t := idx.findBodyTarget(sub, depth+1); t != nil {
				return t
			}
		}
	}
	return nil
}

// requestParams returns the names of parameters that carry the request
// (*http.Request, gin/echo/fiber contexts).
func requestParams(ft *ast.FuncType) map[string]bool {
	out := map[string]bool{}
	if ft == nil || ft.Params == nil {
		return out
	}
	for _, p := range ft.Params.List {
		ts := exprString(p.Type)
		if strings.Contains(ts, "Request") || strings.Contains(ts, "Context") || strings.Contains(ts, "Ctx") {
			for _, n := range p.Names {
				out[n.Name] = true
			}
		}
	}
	return out
}

// decoderVar reports whether e is a variable assigned from NewDecoder.
func decoderVar(e ast.Expr, h *handlerBody) bool {
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	found := false
	ast.Inspect(h.body, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			for i, l := range as.Lhs {
				if lid, ok := l.(*ast.Ident); ok && lid.Name == id.Name && i < len(as.Rhs) && chainHas(as.Rhs[i], "NewDecoder") {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func callName(fun ast.Expr) (string, ast.Expr) {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name, f.X
	case *ast.Ident:
		return f.Name, nil
	case *ast.IndexExpr:
		return callName(f.X)
	}
	return "", nil
}

func chainHas(e ast.Expr, name string) bool {
	found := false
	if e == nil {
		return false
	}
	ast.Inspect(e, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if nm, _ := callName(c.Fun); nm == name {
				found = true
			}
		}
		return !found
	})
	return found
}

func describeCall(fun ast.Expr) string {
	s := exprString(fun)
	if strings.Contains(s, "NewDecoder") {
		return "json.NewDecoder(...).Decode"
	}
	return s
}

// targetType finds the Go type of a decode argument: &v, &T{}, new(T), p.
func (idx *GoIndex) targetType(arg ast.Expr, h *handlerBody) ast.Expr {
	switch a := arg.(type) {
	case *ast.UnaryExpr:
		if cl, ok := a.X.(*ast.CompositeLit); ok {
			return cl.Type
		}
		if id, ok := a.X.(*ast.Ident); ok {
			return idx.varType(id.Name, h)
		}
	case *ast.Ident:
		if t := idx.varType(a.Name, h); t != nil {
			if st, ok := t.(*ast.StarExpr); ok {
				return st.X
			}
			return t
		}
	case *ast.CallExpr:
		if id, ok := a.Fun.(*ast.Ident); ok && id.Name == "new" && len(a.Args) == 1 {
			return a.Args[0]
		}
	}
	return nil
}

// varType finds how a local variable or parameter was declared.
func (idx *GoIndex) varType(name string, h *handlerBody) ast.Expr {
	var found ast.Expr
	ast.Inspect(h.body, func(n ast.Node) bool {
		if found != nil {
			return false
		}
		switch x := n.(type) {
		case *ast.ValueSpec:
			for i, id := range x.Names {
				if id.Name != name {
					continue
				}
				if x.Type != nil {
					found = x.Type
				} else if i < len(x.Values) {
					found = exprType(x.Values[i])
				}
			}
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				if id, ok := l.(*ast.Ident); ok && id.Name == name && i < len(x.Rhs) && len(x.Lhs) == len(x.Rhs) {
					found = exprType(x.Rhs[i])
				}
			}
		}
		return true
	})
	if found == nil && h.typ != nil && h.typ.Params != nil {
		for _, p := range h.typ.Params.List {
			for _, n := range p.Names {
				if n.Name == name {
					found = p.Type
				}
			}
		}
	}
	return found
}

// exprType: T{} -> T, &T{} -> T, new(T) -> T.
func exprType(e ast.Expr) ast.Expr {
	switch x := e.(type) {
	case *ast.CompositeLit:
		return x.Type
	case *ast.UnaryExpr:
		return exprType(x.X)
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 {
			return x.Args[0]
		}
	}
	return nil
}

// ---- Go type -> Type ----

type goConv struct {
	idx     *GoIndex
	visited map[string]int
}

// goType converts a Go type expression in file f to the JSON shape
// encoding/json expects.
func (idx *GoIndex) goType(e ast.Expr, f *goFile) *Type {
	c := &goConv{idx: idx, visited: map[string]int{}}
	return c.conv(e, f, 0)
}

func (c *goConv) conv(e ast.Expr, f *goFile, depth int) *Type {
	if depth > 10 || e == nil {
		return &Type{Kind: "any", Go: true}
	}
	switch x := e.(type) {
	case *ast.Ident:
		if t := basicType(x.Name); t != nil {
			return t
		}
		return c.named(x.Name, f.dir, "", f, depth)
	case *ast.SelectorExpr:
		pkg, _ := x.X.(*ast.Ident)
		pkgName := ""
		if pkg != nil {
			pkgName = pkg.Name
		}
		switch pkgName + "." + x.Sel.Name {
		case "time.Time":
			return &Type{Kind: "string", Format: "date-time", Go: true, Name: "time.Time"}
		case "time.Duration":
			return &Type{Kind: "integer", Go: true, Name: "time.Duration"}
		case "json.RawMessage", "json.Number":
			return &Type{Kind: "any", Go: true}
		case "uuid.UUID":
			return &Type{Kind: "string", Format: "uuid", Go: true, Name: "uuid.UUID"}
		}
		return c.named(x.Sel.Name, "", pkgName, f, depth)
	case *ast.StarExpr:
		t := c.conv(x.X, f, depth+1)
		cp := *t
		cp.Nullable = true
		return &cp
	case *ast.ArrayType:
		if id, ok := x.Elt.(*ast.Ident); ok && (id.Name == "byte" || id.Name == "uint8") {
			return &Type{Kind: "string", Go: true, Name: "[]byte (base64)"}
		}
		return &Type{Kind: "array", Elem: c.conv(x.Elt, f, depth+1), Go: true, Nullable: x.Len == nil}
	case *ast.MapType:
		return &Type{Kind: "map", Elem: c.conv(x.Value, f, depth+1), Go: true, Nullable: true}
	case *ast.InterfaceType:
		return &Type{Kind: "any", Go: true}
	case *ast.StructType:
		return c.structType(x, f, "", depth)
	case *ast.IndexExpr: // generic instantiation: Page[User]
		return c.conv(x.X, f, depth+1)
	}
	return &Type{Kind: "any", Go: true}
}

func basicType(name string) *Type {
	switch name {
	case "string":
		return &Type{Kind: "string", Go: true}
	case "bool":
		return &Type{Kind: "boolean", Go: true}
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "byte", "rune":
		return &Type{Kind: "integer", Go: true, Name: name}
	case "float32", "float64":
		return &Type{Kind: "number", Go: true}
	case "any", "error":
		return &Type{Kind: "any", Go: true}
	}
	return nil
}

// named resolves a type by name: in dir, or by package name, or uniquely.
func (c *goConv) named(name, dir, pkg string, f *goFile, depth int) *Type {
	var td *typeDecl
	if dir != "" {
		td = c.idx.types[dir][name]
	}
	if td == nil {
		cands := c.idx.byName[name]
		for _, d := range cands {
			if pkg != "" && d.file.pkg == pkg {
				td = d
				break
			}
		}
		if td == nil && len(cands) == 1 {
			td = cands[0]
		}
	}
	if td == nil {
		return &Type{Kind: "any", Go: true, Name: name}
	}
	if c.idx.custom[td.file.dir+"."+td.name] {
		return &Type{Kind: "any", Go: true, Name: td.name + " (custom UnmarshalJSON)"}
	}
	key := td.file.dir + "." + td.name
	if c.visited[key] > 1 {
		return &Type{Kind: "object", Go: true, Name: td.name} // recursive type: stop
	}
	c.visited[key]++
	defer func() { c.visited[key]-- }()
	if st, ok := td.spec.Type.(*ast.StructType); ok {
		return c.structType(st, td.file, td.name, depth)
	}
	t := c.conv(td.spec.Type, td.file, depth+1)
	cp := *t
	if cp.Name == "" {
		cp.Name = td.name
	}
	cp.Loc = c.idx.loc(td.file, td.spec)
	return &cp
}

func (c *goConv) structType(st *ast.StructType, f *goFile, name string, depth int) *Type {
	t := &Type{Kind: "object", Go: true, Name: name, Loc: c.idx.loc(f, st)}
	if name == "" {
		t.Name = "anonymous struct"
	}
	for _, fl := range st.Fields.List {
		tag := ""
		if fl.Tag != nil {
			tag, _ = strconv.Unquote(fl.Tag.Value)
		}
		st := reflect.StructTag(tag)
		jsonTag := st.Get("json")
		jname, opts, _ := strings.Cut(jsonTag, ",")
		if jname == "-" && opts == "" {
			continue
		}
		required := hasOpt(st.Get("binding"), "required") || hasOpt(st.Get("validate"), "required")
		ft := c.conv(fl.Type, f, depth+1)
		if hasOpt(opts, "string") && (ft.Kind == "integer" || ft.Kind == "number" || ft.Kind == "boolean") {
			cp := *ft
			cp.StringEncoded = true
			ft = &cp
		}
		if len(fl.Names) == 0 {
			// Embedded struct without a JSON name: its fields are promoted.
			if jname == "" && ft.Kind == "object" {
				t.Fields = append(t.Fields, ft.Fields...)
				continue
			}
			en := exprString(fl.Type)
			en = strings.TrimPrefix(en[strings.LastIndex(en, ".")+1:], "*")
			if jname == "" {
				jname = en
			}
			t.Fields = append(t.Fields, &Field{Name: jname, GoName: en, Type: ft, Required: required, Loc: c.idx.loc(f, fl)})
			continue
		}
		for _, n := range fl.Names {
			if !n.IsExported() {
				continue
			}
			fn := jname
			if fn == "" {
				fn = n.Name
			}
			t.Fields = append(t.Fields, &Field{Name: fn, GoName: n.Name, Type: ft, Required: required, Loc: c.idx.loc(f, n)})
		}
	}
	return t
}

func hasOpt(tag, opt string) bool {
	for _, p := range strings.Split(tag, ",") {
		if strings.TrimSpace(p) == opt {
			return true
		}
	}
	return false
}

func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	case *ast.StarExpr:
		return "*" + exprString(x.X)
	case *ast.ArrayType:
		return "[]" + exprString(x.Elt)
	case *ast.MapType:
		return "map[" + exprString(x.Key) + "]" + exprString(x.Value)
	case *ast.CallExpr:
		return exprString(x.Fun) + "(...)"
	case *ast.IndexExpr:
		return exprString(x.X) + "[" + exprString(x.Index) + "]"
	case *ast.StructType:
		return "struct{...}"
	case *ast.InterfaceType:
		return "interface{}"
	}
	return "?"
}
