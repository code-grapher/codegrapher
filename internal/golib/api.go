package golib

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/internal/extract"
)

// Package is what the Go files in one folder declare, tests aside.
type Package struct {
	// Missing says why there is no such package in the version, or "".
	Missing string
	// Unread says why the declarations may be incomplete, or "".
	Unread string
	// Clauses are the package names that its files use: one, unless build
	// constraints exclude some of them.
	Clauses []string

	decls map[string][]*Decl // by name, methods and fields as Type.Name
	types map[string][]*typeDecl
}

// Decl is one declaration that other packages can use.
type Decl struct {
	Kind string // function, method, struct, interface, type, variable, constant, field
	// Text is the declaration on one line, without comments and bodies.
	Text string
	// Deprecated is the paragraph that says so, or "".
	Deprecated string

	norm    string // equal for declarations that mean the same
	visible string // norm without unexported fields
}

// typeDecl says what is known about the members of a type.
type typeDecl struct {
	// elsewhere says why the type can have members that its own declaration
	// does not show, or "".
	elsewhere string
}

// Package returns the package in dir, a slash path below the module's root.
func (v *Version) Package(dir string) *Package {
	if p := v.packages[dir]; p != nil {
		return p
	}
	p := v.readPackage(dir)
	v.packages[dir] = p
	return p
}

func (v *Version) readPackage(dir string) *Package {
	p := &Package{decls: map[string][]*Decl{}, types: map[string][]*typeDecl{}}
	for at := dir; at != "" && at != "."; at = path.Dir(at) {
		entries, _ := v.tree.list(at)
		if slices.ContainsFunc(entries, func(e entry) bool { return e.name == "go.mod" }) {
			p.Missing = "its folder belongs to another module"
			if data := v.tree.read([]string{path.Join(at, "go.mod")})[0]; data != nil {
				if f, err := gomod.Parse("go.mod", data); err == nil && Printable(f.Module) {
					p.Missing = "its folder belongs to the module " + f.Module
				}
			}
			return p
		}
	}
	entries, _ := v.tree.list(dir)
	var names []string
	for _, e := range entries {
		if !e.dir && strings.HasSuffix(e.name, ".go") && !strings.HasSuffix(e.name, "_test.go") && !strings.HasPrefix(e.name, "_") && !strings.HasPrefix(e.name, ".") {
			names = append(names, path.Join(dir, e.name))
		}
	}
	if len(names) == 0 {
		p.Missing = "the package is not in this version; a module of its own may provide it now"
		return p
	}
	for i, data := range v.tree.read(names) {
		if data == nil {
			p.unread(names[i], "could not be read")
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), "", data, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			p.unread(names[i], "does not parse")
		}
		if f != nil && f.Name != nil {
			if !slices.Contains(p.Clauses, f.Name.Name) {
				p.Clauses = append(p.Clauses, f.Name.Name)
			}
			if f.Name.Name != "main" { // nobody can import a program
				p.add(f, v.Module)
			}
		}
	}
	return p
}

func (p *Package) unread(file, why string) {
	if p.Unread == "" {
		p.Unread = Clean(file) + " " + why
	}
}

// Lookup returns the declarations of a name; several when files with build
// constraints declare it.
func (p *Package) Lookup(receiver, name string) []*Decl {
	if receiver != "" {
		name = receiver + "." + name
	}
	return p.decls[name]
}

func (p *Package) add(f *ast.File, modulePath string) {
	w := newWriter(f, modulePath)
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			p.addFunc(w, d)
		case *ast.GenDecl:
			switch d.Tok {
			case token.TYPE:
				for _, spec := range d.Specs {
					if s, ok := spec.(*ast.TypeSpec); ok {
						p.addType(w, s, deprecation(s.Doc, d.Doc))
					}
				}
			case token.CONST, token.VAR:
				p.addValues(w, d)
			}
		}
	}
}

func (p *Package) put(name string, d *Decl) {
	p.decls[name] = append(p.decls[name], d)
}

func (p *Package) addFunc(w *writer, d *ast.FuncDecl) {
	if !d.Name.IsExported() {
		return
	}
	out := &Decl{Kind: "function", Deprecated: deprecation(d.Doc), Text: "func " + d.Name.Name + w.text(d.Type, "func"), norm: "func" + w.norm(d.Type)}
	name := d.Name.Name
	if d.Recv != nil {
		if len(d.Recv.List) != 1 {
			return
		}
		receiver, pointer := receiverName(d.Recv.List[0].Type)
		if receiver == "" {
			return
		}
		out.Kind = "method"
		out.Text = "func (" + strings.Repeat("*", pointer) + receiver + ") " + name + w.text(d.Type, "func")
		out.norm = strings.Repeat("*", pointer) + out.norm
		name = receiver + "." + name
	}
	if d.Type.TypeParams != nil {
		out.norm += w.typeParams(d.Type.TypeParams)
	}
	out.visible = out.norm
	p.put(name, out)
}

func receiverName(e ast.Expr) (name string, pointer int) {
	for {
		switch t := e.(type) {
		case *ast.ParenExpr:
			e = t.X
		case *ast.StarExpr:
			e, pointer = t.X, 1
		case *ast.IndexExpr:
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.Ident:
			return t.Name, pointer
		default:
			return "", 0
		}
	}
}

func (p *Package) addType(w *writer, s *ast.TypeSpec, deprecated string) {
	params, assign, head := "", "", "type "+s.Name.Name
	if s.TypeParams != nil {
		params = w.typeParams(s.TypeParams)
		head += w.paramsText(s.TypeParams)
	}
	if s.Assign.IsValid() {
		assign = "="
		head += " ="
	}
	d := &Decl{Kind: "type", Deprecated: deprecated, Text: head + " " + w.text(s.Type, ""), norm: params + assign + w.norm(s.Type)}
	d.visible = d.norm
	info := &typeDecl{}
	member := func(name, kind, text, norm string) {
		if ast.IsExported(name) {
			p.put(s.Name.Name+"."+name, &Decl{Kind: kind, Text: text, norm: norm, visible: norm})
		}
	}
	switch t := s.Type.(type) {
	case *ast.StructType:
		d.Kind = "struct"
		shown := &ast.StructType{Fields: &ast.FieldList{}}
		for _, f := range t.Fields.List {
			visible := *f
			visible.Names = nil
			for _, n := range f.Names {
				if n.IsExported() {
					visible.Names = append(visible.Names, n)
				}
				member(n.Name, "field", s.Name.Name+"."+n.Name+" "+w.text(f.Type, ""), "field "+w.norm(f.Type))
			}
			if len(f.Names) == 0 {
				info.elsewhere = "embeds another type"
				if embedded := embeddedName(f.Type); embedded != "" {
					member(embedded, "field", s.Name.Name+"."+embedded+" "+w.text(f.Type, ""), "field "+w.norm(f.Type))
				}
			}
			if len(f.Names) == 0 || len(visible.Names) > 0 {
				shown.Fields.List = append(shown.Fields.List, &visible)
			}
		}
		d.visible = params + assign + w.norm(shown)
	case *ast.InterfaceType:
		d.Kind = "interface"
		for _, f := range t.Methods.List {
			ft, ok := f.Type.(*ast.FuncType)
			if !ok || len(f.Names) == 0 {
				info.elsewhere = "embeds another type"
				continue
			}
			for _, n := range f.Names {
				if n.IsExported() {
					p.put(s.Name.Name+"."+n.Name, &Decl{Kind: "method", Deprecated: deprecation(f.Doc),
						Text: "func (" + s.Name.Name + ") " + n.Name + w.text(ft, "func"), norm: "func" + w.norm(ft), visible: "func" + w.norm(ft)})
				}
			}
		}
	default:
		if named, ok := namedElsewhere(s.Type); ok {
			info.elsewhere = "is declared through " + named
		}
	}
	if assign != "" {
		info.elsewhere = "is another name for " + Clean(types.ExprString(s.Type))
	}
	p.types[s.Name.Name] = append(p.types[s.Name.Name], info)
	if s.Name.IsExported() {
		p.put(s.Name.Name, d)
	}
}

// embeddedName is the field name of an embedded type.
func embeddedName(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	if sel, ok := e.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	name, _ := receiverName(e)
	return name
}

// namedElsewhere reports whether a type declared as e can get fields or methods
// from the declaration of the type that e names.
func namedElsewhere(e ast.Expr) (string, bool) {
	switch t := e.(type) {
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.StarExpr:
		return "", false
	case *ast.ParenExpr:
		return namedElsewhere(t.X)
	case *ast.Ident:
		switch t.Name { // the predeclared types without methods
		case "bool", "string", "byte", "rune", "uintptr", "int", "int8", "int16", "int32", "int64",
			"uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64", "complex64", "complex128":
			return "", false
		}
	}
	return Clean(types.ExprString(e)), true
}

func (p *Package) addValues(w *writer, d *ast.GenDecl) {
	kind := "variable"
	if d.Tok == token.CONST {
		kind = "constant"
	}
	var typ ast.Expr
	var values []ast.Expr // repeated by the constants after them
	for i, spec := range d.Specs {
		s, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if kind == "variable" || s.Type != nil || len(s.Values) > 0 {
			typ, values = s.Type, s.Values
		}
		for j, name := range s.Names {
			if !name.IsExported() {
				continue
			}
			out := &Decl{Kind: kind, Deprecated: deprecation(s.Doc, d.Doc), Text: d.Tok.String() + " " + name.Name}
			if typ != nil {
				out.Text += " " + w.text(typ, "")
				out.norm = w.norm(typ)
			}
			// The value of a variable matters only as long as it gives the type.
			if value := valueOf(values, j, len(s.Names)); value != nil && (kind == "constant" || typ == nil) {
				out.Text += " = " + w.text(value, "")
				out.norm += "=" + w.norm(value)
				if usesIota(value) {
					out.norm += " iota " + strconv.Itoa(i)
				}
			}
			out.norm = kind + " " + out.norm
			out.visible = out.norm
			p.put(name.Name, out)
		}
	}
}

func valueOf(values []ast.Expr, i, names int) ast.Expr {
	switch {
	case len(values) == names && i < len(values):
		return values[i]
	case len(values) == 1: // a, b = f()
		return values[0]
	}
	return nil
}

func usesIota(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
			found = true
		}
		return !found
	})
	return found
}

// deprecation returns the first paragraph that starts with "Deprecated:" in
// the first of the comments that has one, on one line. A comment on a group
// counts for everything in it.
func deprecation(comments ...*ast.CommentGroup) string {
	for _, c := range comments {
		if c == nil {
			continue
		}
		for _, paragraph := range strings.Split(strings.ReplaceAll(c.Text(), "\r", ""), "\n\n") {
			if text := strings.TrimSpace(paragraph); strings.HasPrefix(text, "Deprecated:") {
				return Clean(text)
			}
		}
	}
	return ""
}

// Printable reports whether s can be shown without steering a terminal.
func Printable(s string) bool {
	return !strings.ContainsFunc(s, func(c rune) bool { return !unicode.IsPrint(c) })
}

// Clean puts s on one line that is safe to show.
func Clean(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.Map(func(c rune) rune {
		if !unicode.IsPrint(c) {
			return unicode.ReplacementChar
		}
		return c
	}, s)
}

// writer turns the syntax of one file into text.
type writer struct {
	imports map[string]string // package name in the file → import path
	module  string
}

func newWriter(f *ast.File, modulePath string) *writer {
	w := &writer{imports: map[string]string{}, module: modulePath}
	var unnamed []string
	for _, s := range f.Imports {
		p, err := strconv.Unquote(s.Path.Value)
		switch {
		case err != nil:
		case s.Name != nil:
			w.imports[s.Name.Name] = p
		default:
			w.imports[extract.GoImportBaseName(p)] = p
			unnamed = append(unnamed, p)
		}
	}
	// The name of a package need not follow from its path: go-foo is often foo.
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && w.imports[id.Name] == "" {
				for _, p := range unnamed {
					if strings.Contains(path.Base(p), id.Name) {
						w.imports[id.Name] = p
						break
					}
				}
			}
		}
		return true
	})
	return w
}

// text is e as written, on one line; prefix is cut off.
func (w *writer) text(e ast.Expr, prefix string) string {
	return Clean(strings.TrimPrefix(types.ExprString(e), prefix))
}

// norm is e in a form that is equal for types that are the same: package names
// become import paths, parameters lose their names, fields are listed one by
// one, the methods of interfaces in alphabetical order.
func (w *writer) norm(e ast.Expr) string { return types.ExprString(w.expr(e)) }

func (w *writer) typeParams(list *ast.FieldList) string {
	return types.ExprString(&ast.FuncType{Params: w.fields(list, true)})
}

func (w *writer) paramsText(list *ast.FieldList) string {
	s := w.text(&ast.FuncType{Params: list}, "func")
	return "[" + strings.TrimSuffix(strings.TrimPrefix(s, "("), ")") + "]"
}

func (w *writer) expr(e ast.Expr) ast.Expr {
	switch t := e.(type) {
	case *ast.ParenExpr:
		return &ast.ParenExpr{X: w.expr(t.X)}
	case *ast.StarExpr:
		return &ast.StarExpr{X: w.expr(t.X)}
	case *ast.UnaryExpr:
		return &ast.UnaryExpr{Op: t.Op, X: w.expr(t.X)}
	case *ast.BinaryExpr:
		return &ast.BinaryExpr{X: w.expr(t.X), Op: t.Op, Y: w.expr(t.Y)}
	case *ast.ArrayType:
		out := &ast.ArrayType{Elt: w.expr(t.Elt)}
		if t.Len != nil {
			out.Len = w.expr(t.Len)
		}
		return out
	case *ast.Ellipsis:
		if t.Elt == nil {
			return t
		}
		return &ast.Ellipsis{Elt: w.expr(t.Elt)}
	case *ast.MapType:
		return &ast.MapType{Key: w.expr(t.Key), Value: w.expr(t.Value)}
	case *ast.ChanType:
		return &ast.ChanType{Dir: t.Dir, Value: w.expr(t.Value)}
	case *ast.IndexExpr:
		return &ast.IndexExpr{X: w.expr(t.X), Index: w.expr(t.Index)}
	case *ast.IndexListExpr:
		out := &ast.IndexListExpr{X: w.expr(t.X)}
		for _, i := range t.Indices {
			out.Indices = append(out.Indices, w.expr(i))
		}
		return out
	case *ast.CallExpr:
		out := &ast.CallExpr{Fun: w.expr(t.Fun), Ellipsis: t.Ellipsis}
		for _, a := range t.Args {
			out.Args = append(out.Args, w.expr(a))
		}
		return out
	case *ast.CompositeLit:
		if t.Type == nil {
			return t
		}
		return &ast.CompositeLit{Type: w.expr(t.Type)} // its elements do not change its type
	case *ast.FuncLit:
		return &ast.FuncLit{Type: w.expr(t.Type).(*ast.FuncType), Body: &ast.BlockStmt{}}
	case *ast.FuncType:
		return &ast.FuncType{Params: w.fields(t.Params, false), Results: w.fields(t.Results, false)}
	case *ast.StructType:
		return &ast.StructType{Fields: w.fields(t.Fields, true)}
	case *ast.InterfaceType:
		if t.Methods == nil || len(t.Methods.List) == 0 {
			return ast.NewIdent("any")
		}
		list := w.fields(t.Methods, true)
		slices.SortStableFunc(list.List, func(a, b *ast.Field) int {
			return cmp.Or(cmp.Compare(fieldName(a), fieldName(b)), cmp.Compare(types.ExprString(a.Type), types.ExprString(b.Type)))
		})
		return &ast.InterfaceType{Methods: list}
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && w.imports[id.Name] != "" {
			p := w.imports[id.Name]
			// A new major version has other paths for the same packages.
			if p == w.module || strings.HasPrefix(p, w.module+"/") {
				p = "~" + strings.TrimPrefix(p, w.module)
			}
			return ast.NewIdent(strconv.Quote(p) + "." + t.Sel.Name)
		}
		return &ast.SelectorExpr{X: w.expr(t.X), Sel: t.Sel}
	}
	return e
}

func fieldName(f *ast.Field) string {
	if len(f.Names) == 0 {
		return ""
	}
	return f.Names[0].Name
}

// fields lists one field per name; without names set, the names are dropped.
func (w *writer) fields(list *ast.FieldList, names bool) *ast.FieldList {
	if list == nil {
		return nil
	}
	out := &ast.FieldList{}
	for _, f := range list.List {
		typ := w.expr(f.Type)
		if f.Tag != nil { // ExprString leaves tags out
			typ = &ast.BinaryExpr{X: typ, Op: token.OR, Y: f.Tag}
		}
		for i := range max(len(f.Names), 1) {
			field := &ast.Field{Type: typ}
			if names && len(f.Names) > 0 {
				field.Names = []*ast.Ident{f.Names[i]}
			}
			out.List = append(out.List, field)
		}
	}
	return out
}
