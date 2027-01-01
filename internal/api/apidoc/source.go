// Package apidoc writes the API reference, openapi.json, from the API's own
// source: the routes and the role each asks for, what a handler reads and
// answers with, and the comments of the fields. What code cannot say, a line
// on what each route is for, is in routes.go; a route without one is an error,
// so the reference has every route. See docs/adr/0085-api-reference.md.
package apidoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const module = "github.com/Disdemon/DokForge/"

// source is the API's package, type-checked, and the comments of the module's.
type source struct {
	info  *types.Info
	files []*ast.File
	funcs map[types.Object]*ast.FuncDecl
	// docs are comments by "package.Type" and "package.Type.Field", and enums
	// the constants of a named type by "package.Type".
	docs  map[string]string
	enums map[string][]string
}

// load reads internal/api of the repository at root.
func load(root string) (*source, error) {
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export,Dir,GoFiles", "./internal/api")
	cmd.Dir = root
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w: %s", err, errOut.String())
	}
	type pkg struct {
		ImportPath, Export, Dir string
		GoFiles                 []string
	}
	pkgs := map[string]pkg{}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p pkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		pkgs[p.ImportPath] = p
	}

	fset := token.NewFileSet()
	s := &source{funcs: map[types.Object]*ast.FuncDecl{}, docs: map[string]string{}, enums: map[string][]string{},
		info: &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{}}}
	for path, p := range pkgs {
		if !strings.HasPrefix(path, module) {
			continue
		}
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			s.comments(path, f)
			if path == module+"internal/api" {
				s.files = append(s.files, f)
			}
		}
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		p, ok := pkgs[path]
		if !ok {
			return nil, fmt.Errorf("no package %s", path)
		}
		return os.Open(p.Export)
	})}
	if _, err := conf.Check(module+"internal/api", fset, s.files, s.info); err != nil {
		return nil, err
	}
	for _, f := range s.files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				s.funcs[s.info.Defs[fd.Name]] = fd
			}
		}
	}
	return s, nil
}

// comments keeps the comments of a file's types and fields, and the string
// constants of its types.
func (s *source) comments(path string, f *ast.File) {
	text := func(groups ...*ast.CommentGroup) string {
		for _, g := range groups {
			if t := strings.Join(strings.Fields(g.Text()), " "); t != "" {
				return t
			}
		}
		return ""
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range g.Specs {
			switch spec := spec.(type) {
			case *ast.TypeSpec:
				name := path + "." + spec.Name.Name
				s.docs[name] = text(spec.Doc, g.Doc)
				st, ok := spec.Type.(*ast.StructType)
				if !ok {
					continue
				}
				// "Both" fields of a comment are those next to each other in
				// one block, so a field without one gets none.
				for _, fd := range st.Fields.List {
					for _, n := range fd.Names {
						s.docs[name+"."+n.Name] = text(fd.Doc, fd.Comment)
					}
				}
			case *ast.ValueSpec:
				id, ok := spec.Type.(*ast.Ident)
				if g.Tok != token.CONST || !ok {
					continue
				}
				for _, v := range spec.Values {
					if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if val, err := strconv.Unquote(lit.Value); err == nil && val != "" {
							s.enums[path+"."+id.Name] = append(s.enums[path+"."+id.Name], val)
						}
					}
				}
			}
		}
	}
}

// route is what the code says about one route.
type route struct {
	Pattern string
	// Role is the least that may use it: "", "signed in", "view", "deploy" or
	// "admin".
	Role string
	// Query are the names of what it reads from the address.
	Query []string
	// Many are those of them that can be given more than once.
	Many []string
	Body types.Type
	// Optional is set when the body may be left out.
	Optional bool
	// Upload is set when it reads the body as it comes.
	Upload bool
	// Status and Answer are what it answers with when all is well. Shape is
	// set instead of Answer for an object made in place.
	Status int
	Answer types.Type
	Shape  map[string]types.Type
	// Media is another content type it answers with.
	Media string
}

var roles = map[string]string{"signedIn": "signed in", "view": "view", "deploy": "deploy", "admin": "admin", "ownerOnly": "owner"}

// routes finds every route of the API.
func (s *source) routes() ([]route, error) {
	var out []route
	var failed []error
	for _, f := range s.files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 || selected(call) != "HandleFunc" {
				return true
			}
			pattern, ok := s.text(call.Args[0])
			if !ok {
				failed = append(failed, errors.New("a route whose pattern is not constant"))
				return true
			}
			r := route{Pattern: pattern}
			h := call.Args[1]
			for {
				c, ok := h.(*ast.CallExpr)
				if !ok {
					break
				}
				name := selected(c)
				if role, ok := roles[name]; ok {
					r.Role = role
				} else if name == "holdable" {
					r.Query = append(r.Query, "review")
				} else if name != "audited" {
					h = c.Fun // a method that makes the handler
					break
				}
				h = c.Args[0]
			}
			if fd := s.declOf(h); fd != nil {
				s.walk(fd, &r, map[*ast.FuncDecl]bool{})
			} else if _, lit := h.(*ast.FuncLit); !lit {
				failed = append(failed, fmt.Errorf("%s: no handler found", pattern))
			}
			slices.Sort(r.Query)
			r.Query = slices.Compact(r.Query)
			out = append(out, r)
			return true
		})
	}
	// Two handlers have the health check.
	slices.SortStableFunc(out, func(a, b route) int { return strings.Compare(a.Pattern, b.Pattern) })
	out = slices.CompactFunc(out, func(a, b route) bool { return a.Pattern == b.Pattern })
	return out, errors.Join(failed...)
}

// selected is the name of the function or method a call calls.
func selected(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

func (s *source) declOf(e ast.Expr) *ast.FuncDecl {
	switch e := e.(type) {
	case *ast.Ident:
		return s.funcs[s.info.Uses[e]]
	case *ast.SelectorExpr:
		return s.funcs[s.info.Uses[e.Sel]]
	}
	return nil
}

func (s *source) text(e ast.Expr) (string, bool) {
	v := s.info.Types[e].Value
	if v == nil || v.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(v), true
}

func (s *source) typeIs(e ast.Expr, name string) bool {
	t := s.info.TypeOf(e)
	return t != nil && strings.TrimPrefix(t.String(), "*") == name
}

// walk reads a handler, and the functions of the package it calls.
func (s *source) walk(fd *ast.FuncDecl, r *route, seen map[*ast.FuncDecl]bool) {
	if seen[fd] {
		return
	}
	seen[fd] = true
	// loops are the words a loop's variable goes through, as in
	// for key, dst := range map[string]*int{"limit": &n}.
	loops := map[types.Object][]string{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.RangeStmt:
			lit, _ := n.X.(*ast.CompositeLit)
			key, _ := n.Key.(*ast.Ident)
			if lit == nil || key == nil {
				break
			}
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := s.text(kv.Key); ok {
						loops[s.info.Defs[key]] = append(loops[s.info.Defs[key]], k)
					}
				}
			}
		case *ast.BinaryExpr:
			ast.Inspect(n.X, func(x ast.Node) bool {
				if sel, ok := x.(*ast.SelectorExpr); ok && sel.Sel.Name == "ContentLength" && n.Op == token.LAND {
					r.Optional = true
				}
				return true
			})
		case *ast.IndexExpr:
			if name, ok := s.text(n.Index); ok && s.typeIs(n.X, "net/url.Values") {
				r.Query, r.Many = append(r.Query, name), append(r.Many, name)
			}
		case *ast.SelectorExpr:
			if n.Sel.Name == "Body" && s.typeIs(n.X, "net/http.Request") {
				r.Upload = true
			}
		case *ast.CallExpr:
			name := selected(n)
			sel, _ := n.Fun.(*ast.SelectorExpr)
			switch {
			case name == "decodeStrict":
				s.body(n.Args[2], r)
				return false
			case name == "Decode" && s.typeIs(sel.X, "encoding/json.Decoder"):
				s.body(n.Args[0], r)
			case (name == "Get" || name == "Has") && s.typeIs(sel.X, "net/url.Values"):
				if q, ok := s.text(n.Args[0]); ok {
					r.Query = append(r.Query, q)
				} else if id, ok := n.Args[0].(*ast.Ident); ok {
					r.Query = append(r.Query, loops[s.info.Uses[id]]...)
				}
			case name == "Set" && s.typeIs(sel.X, "net/http.Header"):
				if k, _ := s.text(n.Args[0]); k == "Content-Type" {
					r.Media, _ = s.text(n.Args[1])
				}
			case name == "WriteHeader" && len(n.Args) == 1:
				if code := s.status(n.Args[0]); (code == 202 || code == 204) && r.Status == 0 {
					r.Status = code
				}
			case name == "writeError" || name == "fail" || name == "authFail":
				return false
			case name == "writeJSON":
				s.answer(n, r)
				// What is in it may be worked out by a function that reads
				// the address, so go on.
			}
			if fd := s.declOf(n.Fun); fd != nil && name != "writeJSON" {
				s.walk(fd, r, seen)
			}
		}
		return true
	})
}

func (s *source) status(e ast.Expr) int {
	if v := s.info.Types[e].Value; v != nil {
		n, _ := constant.Int64Val(v)
		return int(n)
	}
	return 0
}

func (s *source) body(e ast.Expr, r *route) {
	if p, ok := s.info.TypeOf(e).(*types.Pointer); ok && r.Body == nil {
		r.Body = p.Elem()
	}
}

func (s *source) answer(n *ast.CallExpr, r *route) {
	code := s.status(n.Args[1])
	lit, _ := n.Args[2].(*ast.CompositeLit)
	if lit != nil {
		if _, ok := s.info.TypeOf(lit).Underlying().(*types.Map); !ok {
			lit = nil
		} else if code == 0 {
			return // an error, as an object made in place
		}
	}
	if code == 0 {
		code = 200
	}
	if code >= 300 || r.Answer != nil || r.Shape != nil {
		return
	}
	r.Status = code
	if lit != nil {
		shape := map[string]types.Type{}
		for _, e := range lit.Elts {
			kv := e.(*ast.KeyValueExpr)
			if k, ok := s.text(kv.Key); ok {
				shape[k] = types.Default(s.info.TypeOf(kv.Value))
			}
		}
		r.Shape = shape
		return
	}
	r.Answer = s.info.TypeOf(n.Args[2])
}

// schema is a JSON schema as OpenAPI 3.1 has it.
type schema = map[string]any

// schemas turns types into schemas, the named ones under components.
type schemas struct {
	*source
	named map[string]schema
	// names tells apart types of one name in two packages.
	names map[string]string
}

func (s *schemas) of(t types.Type) (schema, error) {
	switch t := t.(type) {
	case *types.Alias:
		return s.of(types.Unalias(t))
	case *types.Pointer:
		in, err := s.of(t.Elem())
		if err != nil {
			return nil, err
		}
		if typ, ok := in["type"].(string); ok {
			in["type"] = []string{typ, "null"}
			return in, nil
		}
		return schema{"anyOf": []any{in, schema{"type": "null"}}}, nil
	case *types.Named:
		return s.ofNamed(t)
	case *types.Basic:
		switch i := t.Info(); {
		case i&types.IsBoolean != 0:
			return schema{"type": "boolean"}, nil
		case i&types.IsInteger != 0:
			return schema{"type": "integer"}, nil
		case i&types.IsFloat != 0:
			return schema{"type": "number"}, nil
		case i&types.IsString != 0:
			return schema{"type": "string"}, nil
		}
	case *types.Slice:
		return s.list(t, t.Elem())
	case *types.Array:
		return s.list(t, t.Elem())
	case *types.Map:
		in, err := s.of(t.Elem())
		if err != nil {
			return nil, err
		}
		return schema{"type": "object", "additionalProperties": in}, nil
	case *types.Struct:
		return s.object("", t)
	case *types.Interface:
		return schema{}, nil
	}
	return nil, fmt.Errorf("no schema for %s", t)
}

func (s *schemas) list(t, elem types.Type) (schema, error) {
	if b, ok := elem.(*types.Basic); ok && b.Kind() == types.Byte {
		return schema{"type": "string", "contentEncoding": "base64"}, nil
	}
	in, err := s.of(elem)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", t, err)
	}
	return schema{"type": "array", "items": in}, nil
}

func (s *schemas) ofNamed(t *types.Named) (schema, error) {
	obj := t.Obj()
	full := obj.Name()
	if obj.Pkg() != nil {
		full = obj.Pkg().Path() + "." + obj.Name()
	}
	switch full {
	case "time.Time":
		return schema{"type": "string", "format": "date-time"}, nil
	case "time.Duration":
		return schema{"type": "integer", "description": "Nanoseconds."}, nil
	case "encoding/json.RawMessage", "encoding/json/jsontext.Value": // one type, by its name before and since Go 1.27
		return schema{}, nil
	}
	for i := range t.NumMethods() {
		if m := t.Method(i).Name(); m == "MarshalJSON" || m == "MarshalText" {
			return schema{"type": "string"}, nil
		}
	}
	if obj.Name() == "Optional" && t.TypeArgs().Len() == 1 {
		// Left out, null and a value each mean something.
		return s.of(types.NewPointer(t.TypeArgs().At(0)))
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		out, err := s.of(t.Underlying())
		if vals := s.enums[full]; err == nil && len(vals) > 0 && out["type"] == "string" {
			out["enum"] = slices.Compact(slices.Sorted(slices.Values(vals)))
		}
		return out, err
	}
	name, ok := s.names[t.String()]
	if !ok {
		name = strings.ToUpper(obj.Name()[:1]) + obj.Name()[1:]
		for i := range t.TypeArgs().Len() {
			arg := t.TypeArgs().At(i).String()
			arg = arg[strings.LastIndex(arg, ".")+1:]
			name += strings.ToUpper(arg[:1]) + arg[1:]
		}
		if slices.Contains(slices.Collect(maps.Values(s.names)), name) {
			name = strings.ToUpper(obj.Pkg().Name()[:1]) + obj.Pkg().Name()[1:] + name
		}
		s.names[t.String()] = name
		out, err := s.object(full, st)
		if err != nil {
			return nil, err
		}
		if d := s.docs[full]; d != "" {
			out["description"] = describe(obj.Name(), d, fieldNames(st))
		}
		s.named[name] = out
	}
	return schema{"$ref": "#/components/schemas/" + name}, nil
}

// object is the schema of a struct, with the fields of those embedded in it.
func (s *schemas) object(full string, st *types.Struct) (schema, error) {
	props, required := map[string]any{}, []string{}
	var add func(full string, st *types.Struct) error
	add = func(full string, st *types.Struct) error {
		names := fieldNames(st)
		for i := range st.NumFields() {
			f := st.Field(i)
			tag := reflect.StructTag(st.Tag(i)).Get("json")
			name, opts, _ := strings.Cut(tag, ",")
			if name == "-" && opts == "" {
				continue
			}
			if f.Embedded() && name == "" {
				t := types.Unalias(f.Type())
				if p, ok := t.(*types.Pointer); ok {
					t = types.Unalias(p.Elem())
				}
				if in, ok := t.Underlying().(*types.Struct); ok {
					of := ""
					if n, ok := t.(*types.Named); ok {
						of = n.Obj().Pkg().Path() + "." + n.Obj().Name()
					}
					if err := add(of, in); err != nil {
						return err
					}
					continue
				}
			}
			if !f.Exported() {
				continue
			}
			if name == "" {
				name = f.Name()
			}
			in, err := s.of(f.Type())
			if err != nil {
				return fmt.Errorf("%s: %w", f.Name(), err)
			}
			if strings.Contains(opts, "string") {
				in = schema{"type": "string"}
			}
			if d := s.docs[full+"."+f.Name()]; d != "" {
				in["description"] = describe(f.Name(), d, names)
			}
			props[name] = in
			if !strings.Contains(opts, "omitempty") && !strings.Contains(opts, "omitzero") {
				required = append(required, name)
			}
		}
		return nil
	}
	if err := add(full, st); err != nil {
		return nil, err
	}
	slices.Sort(required)
	out := schema{"type": "object", "properties": props}
	if required = slices.Compact(required); len(required) > 0 {
		out["required"] = required
	}
	return out, nil
}

var (
	adrRe = regexp.MustCompile(` ?\((?:[Ss]ee )?(?:ADR-\d+|docs/adr/[^)]*)\)|[;,.]? [Ss]ee (?:ADR-\d+|docs/adr/[\w-]+\.md)(?: and (?:ADR-\d+|docs/adr/[\w-]+\.md))*`)
	// bodyRe is "The body of PUT .../env.", which the route itself says.
	bodyRe = regexp.MustCompile(`^The (?:optional )?body of (?:[A-Z]+ \S+?|a \w+)(?:, which may be left out)?(?:[.:] |\.$)`)
	verbRe = regexp.MustCompile(`^[a-z]+s `)
	nilRe  = regexp.MustCompile(`\bnil\b`)
	wordRe = regexp.MustCompile(`\b[A-Z][A-Za-z0-9]*\b`)
)

// describe turns a comment into a description: "Name is the project's." is
// "The project's." to those who read no Go. fields are the names in JSON of the
// fields next to it, which a comment has by their names in Go.
func describe(name, doc string, fields map[string]string) string {
	doc = adrRe.ReplaceAllString(doc, "")
	upper := func(s string) string {
		if s == "" {
			return s
		}
		return strings.ToUpper(s[:1]) + s[1:]
	}
	for _, verb := range []string{" is ", " are "} {
		if rest, ok := strings.CutPrefix(doc, name+verb); ok && rest != "" {
			doc = upper(rest)
			break
		}
	}
	// "Name makes a job." is "Makes a job."
	if rest, ok := strings.CutPrefix(doc, name+" "); ok && verbRe.MatchString(rest) {
		doc = rest
	}
	doc = nilRe.ReplaceAllString(upper(bodyRe.ReplaceAllString(doc, "")), "null")
	return wordRe.ReplaceAllStringFunc(doc, func(w string) string {
		if to := fields[w]; to != "" {
			return "`" + to + "`"
		}
		return w
	})
}

// fieldNames are the names in JSON of a struct's fields, by those in Go.
func fieldNames(st *types.Struct) map[string]string {
	out := map[string]string{}
	for i := range st.NumFields() {
		if name, _, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ","); name != "" && name != "-" {
			out[st.Field(i).Name()] = name
		}
	}
	return out
}
