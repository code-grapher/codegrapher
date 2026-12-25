package golib

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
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
	// Clauses are the package names that its files use: one, unless the files
	// of different platforms disagree.
	Clauses []string

	decls map[string][]*Decl // by name, methods and fields as Type.Name
	types map[string][]*typeDecl
	// receivers maps the types that are other names for one of this package to
	// that type: a method declared on such a name belongs to the type.
	receivers map[string]string

	version *Version
	dir     string
}

// Decl is one declaration that other packages can use.
type Decl struct {
	Kind string // function, method, struct, interface, type, variable, constant, field

	on     Platforms
	render func() rendering
	known  *rendering
}

// rendering is the text of a declaration. It is made only for the declarations
// that are compared: a library can hold far more, and the text of all members
// of nested types is much longer than the file.
type rendering struct {
	// text is the declaration on one line, without comments and bodies.
	text string
	// deprecated is the paragraph that says so, or "".
	deprecated string

	norm    string // equal for declarations that mean the same
	visible string // norm without unexported fields; norm if ""
}

func (d *Decl) rendered() *rendering {
	if d.known == nil {
		r := d.render()
		if r.visible == "" {
			r.visible = r.norm
		}
		d.known = &r
	}
	return d.known
}

// typeDecl says where the members of a type come from, besides its declaration.
type typeDecl struct {
	alias  *typeRef // what it is another name for
	embeds []typeRef
	// through is the type that it is declared through, as in type T other.T.
	through string
}

// typeRef names a type: by the import path of its package, "" for the same one.
// clause is the name that the package must have, if the import gives it none.
type typeRef struct{ path, name, clause string }

// Package returns the package in dir, a slash path below the module's root.
func (v *Version) Package(dir string) *Package {
	v.mu.Lock()
	defer v.mu.Unlock()
	if p := v.packages[dir]; p != nil {
		return p
	}
	p := v.readPackage(dir)
	v.packages[dir] = p
	return p
}

func (v *Version) readPackage(dir string) *Package {
	p := &Package{decls: map[string][]*Decl{}, types: map[string][]*typeDecl{}, receivers: map[string]string{}, version: v, dir: dir}
	names, foreign := v.goFiles(dir, false)
	if p.Missing = foreign; foreign != "" {
		return p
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
		if f != nil && f.Name != nil && f.Name.Name != "" {
			on := PlatformsOf(names[i], data)
			if on != 0 && !slices.Contains(p.Clauses, f.Name.Name) {
				p.Clauses = append(p.Clauses, f.Name.Name)
			}
			if f.Name.Name != "main" { // nobody can import a program
				p.add(f, v.path(), on)
			}
		}
	}
	p.settleReceivers()
	return p
}

// goFiles returns the Go files in a folder, or says that the folder belongs to
// another module.
func (v *Version) goFiles(dir string, tests bool) (names []string, foreign string) {
	for at := dir; at != "" && at != "."; at = path.Dir(at) {
		entries, _ := v.tree.list(at)
		if slices.ContainsFunc(entries, func(e entry) bool { return e.name == "go.mod" }) {
			if data := v.tree.read([]string{path.Join(at, "go.mod")})[0]; data != nil {
				if f, err := gomod.Parse("go.mod", data); err == nil && Printable(f.Module) {
					return nil, "its folder belongs to the module " + f.Module
				}
			}
			return nil, "its folder belongs to another module"
		}
	}
	entries, _ := v.tree.list(dir)
	for _, e := range entries {
		if !e.dir && strings.HasSuffix(e.name, ".go") && (tests || !strings.HasSuffix(e.name, "_test.go")) && !strings.HasPrefix(e.name, "_") && !strings.HasPrefix(e.name, ".") {
			names = append(names, path.Join(dir, e.name))
		}
	}
	return names, ""
}

// Members adds the names of all methods and fields of exported types to out.
func (p *Package) Members(out map[string]bool) {
	for name := range p.decls {
		if _, member, ok := strings.Cut(name, "."); ok {
			out[member] = true
		}
	}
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

// settleReceivers files the methods that are declared on another name for a
// type, as in type hidden = T, under the type.
func (p *Package) settleReceivers() {
	for name, decls := range p.decls {
		receiver, method, ok := strings.Cut(name, ".")
		if !ok || p.receivers[receiver] == "" || decls[0].Kind != "method" {
			continue
		}
		target := receiver
		for range len(p.receivers) { // a cycle does not compile
			next := p.receivers[target]
			if next == "" {
				break
			}
			target = next
		}
		if ast.IsExported(target) || len(p.types[target]) > 0 {
			p.decls[target+"."+method] = append(p.decls[target+"."+method], decls...)
		}
	}
}

func (p *Package) add(f *ast.File, modulePath string, on Platforms) {
	w := newWriter(f, modulePath)
	w.on = on
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			p.addFunc(w, d)
		case *ast.GenDecl:
			switch d.Tok {
			case token.TYPE:
				for _, spec := range d.Specs {
					if s, ok := spec.(*ast.TypeSpec); ok {
						p.addType(w, s, d.Doc)
					}
				}
			case token.CONST, token.VAR:
				p.addValues(w, d)
			}
		}
	}
}

func (p *Package) put(w *writer, name, kind string, render func() rendering) {
	p.decls[name] = append(p.decls[name], &Decl{Kind: kind, on: w.on, render: render})
}

func (p *Package) addFunc(w *writer, d *ast.FuncDecl) {
	if !d.Name.IsExported() {
		return
	}
	name, kind, receiver, pointer := d.Name.Name, "function", "", 0
	params := d.Type.TypeParams
	if d.Recv != nil {
		if len(d.Recv.List) != 1 {
			return
		}
		receiver, pointer = receiverName(d.Recv.List[0].Type)
		if receiver == "" {
			return
		}
		name, kind = receiver+"."+name, "method"
	}
	p.put(w, name, kind, func() rendering {
		out := rendering{deprecated: deprecation(d.Doc), text: "func "}
		w := *w
		if kind == "method" {
			out.text += "(" + strings.Repeat("*", pointer) + receiver + ") "
			w.rename = receiverParams(d.Recv.List[0].Type)
		} else {
			w.rename = declaredParams(params)
		}
		out.text += d.Name.Name
		if params != nil {
			out.text += w.paramsText(params)
		}
		out.text += w.text(d.Type, "func")
		out.norm = strings.Repeat("*", pointer) + "func" + w.norm(d.Type) + w.typeParams(params)
		return out
	})
}

// declaredParams numbers type parameters, whose names do not matter.
func declaredParams(list *ast.FieldList) map[string]string {
	out := map[string]string{}
	if list != nil {
		for _, f := range list.List {
			for _, n := range f.Names {
				out[n.Name] = "$" + strconv.Itoa(len(out))
			}
		}
	}
	return out
}

func receiverParams(e ast.Expr) map[string]string {
	var params []ast.Expr
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.IndexExpr:
			params = []ast.Expr{n.Index}
		case *ast.IndexListExpr:
			params = n.Indices
		}
		return params == nil
	})
	out := map[string]string{}
	for i, p := range params {
		if id, ok := p.(*ast.Ident); ok {
			out[id.Name] = "$" + strconv.Itoa(i)
		}
	}
	return out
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

func (p *Package) addType(w *writer, s *ast.TypeSpec, doc *ast.CommentGroup) {
	renamed := *w
	renamed.rename = declaredParams(s.TypeParams)
	w = &renamed
	name, kind := s.Name.Name, "type"
	info := &typeDecl{}
	field := func(member string, f *ast.Field) {
		if ast.IsExported(member) {
			p.put(w, name+"."+member, "field", func() rendering {
				norm := w.norm(f.Type)
				if f.Tag != nil {
					norm += f.Tag.Value
				}
				return rendering{text: name + "." + member + " " + w.text(f.Type, ""), norm: norm}
			})
		}
	}
	switch t := s.Type.(type) {
	case *ast.StructType:
		kind = "struct"
		for _, f := range t.Fields.List {
			for _, n := range f.Names {
				field(n.Name, f)
			}
			if len(f.Names) == 0 {
				info.embeds = append(info.embeds, w.ref(f.Type))
				field(embeddedName(f.Type), f)
			}
		}
	case *ast.InterfaceType:
		kind = "interface"
		for _, f := range t.Methods.List {
			ft, ok := f.Type.(*ast.FuncType)
			if !ok || len(f.Names) == 0 {
				switch f.Type.(type) {
				case *ast.UnaryExpr, *ast.BinaryExpr: // a constraint, which has no members
				default:
					info.embeds = append(info.embeds, w.ref(f.Type))
				}
				continue
			}
			for _, n := range f.Names {
				if n.IsExported() {
					p.put(w, name+"."+n.Name, "method", func() rendering {
						return rendering{deprecated: deprecation(f.Doc), text: "func (" + name + ") " + n.Name + w.text(ft, "func"), norm: "func" + w.norm(ft)}
					})
				}
			}
		}
	default:
		if named, ok := namedElsewhere(s.Type); ok {
			info.through = named
		}
	}
	if s.Assign.IsValid() {
		if info.through != "" {
			ref := w.ref(s.Type)
			info.alias, info.through = &ref, ""
		}
		if target, _ := receiverName(s.Type); target != "" && target != name {
			p.receivers[name] = target
		}
	}
	p.types[name] = append(p.types[name], info)
	if !s.Name.IsExported() {
		return
	}
	p.put(w, name, kind, func() rendering {
		params, assign, head := w.typeParams(s.TypeParams), "", "type "+name
		if s.TypeParams != nil {
			head += w.paramsText(s.TypeParams)
		}
		if s.Assign.IsValid() {
			assign = "="
			head += " ="
		}
		out := rendering{deprecated: deprecation(s.Doc, doc), text: head + " " + w.text(s.Type, ""), norm: params + assign + w.norm(s.Type)}
		if t, ok := s.Type.(*ast.StructType); ok {
			out.visible = params + assign + w.norm(exportedFields(t))
		}
		return out
	})
}

// exportedFields returns a struct type without its unexported fields; what it
// embeds stays, because that can have exported members.
func exportedFields(t *ast.StructType) *ast.StructType {
	out := &ast.StructType{Fields: &ast.FieldList{}}
	for _, f := range t.Fields.List {
		visible := *f
		visible.Names = nil
		for _, n := range f.Names {
			if n.IsExported() {
				visible.Names = append(visible.Names, n)
			}
		}
		if len(f.Names) == 0 || len(visible.Names) > 0 {
			out.Fields.List = append(out.Fields.List, &visible)
		}
	}
	return out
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
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType:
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
	return brief(types.ExprString(e)), true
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
			value := valueOf(values, j, len(s.Names))
			p.put(w, name.Name, kind, func() rendering {
				out := rendering{deprecated: deprecation(s.Doc, d.Doc), text: d.Tok.String() + " " + name.Name}
				if typ != nil {
					out.text += " " + w.text(typ, "")
					out.norm = w.norm(typ)
				}
				// The value of a variable matters only as long as it gives the type.
				if value != nil && (kind == "constant" || typ == nil) {
					out.text += " = " + w.text(value, "")
					out.norm += "=" + w.norm(value)
					if usesIota(value) {
						out.norm += " iota " + strconv.Itoa(i)
					}
				}
				return out
			})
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

// brief is Clean for a text that goes into a reason.
func brief(s string) string {
	if len(s) > maxText {
		s = strings.ToValidUTF8(s[:maxText], "") + "…"
	}
	return Clean(s)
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
	rename  map[string]string // type parameters → their number
	on      Platforms
	unnamed []string // the paths of imports without a name
}

func newWriter(f *ast.File, modulePath string) *writer {
	w := &writer{imports: map[string]string{}, module: modulePath}
	for _, s := range f.Imports {
		p, err := strconv.Unquote(s.Path.Value)
		switch {
		case err != nil:
		case s.Name != nil:
			w.imports[s.Name.Name] = p
		default:
			w.imports[extract.GoImportBaseName(p)] = p
			w.unnamed = append(w.unnamed, p)
		}
	}
	// The name of a package need not follow from its path: go-foo is often foo.
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && w.imports[id.Name] == "" {
				w.imports[id.Name] = "?" // looked for once
				for _, p := range w.unnamed {
					if strings.Contains(path.Base(p), id.Name) {
						w.imports[id.Name] = p
						break
					}
				}
			}
		}
		return true
	})
	maps.DeleteFunc(w.imports, func(_, p string) bool { return p == "?" })
	return w
}

// ref is the type that e names; one that cannot be told has a path that no
// package has.
func (w *writer) ref(e ast.Expr) typeRef {
	switch t := e.(type) {
	case *ast.ParenExpr:
		return w.ref(t.X)
	case *ast.StarExpr:
		return w.ref(t.X)
	case *ast.IndexExpr:
		return w.ref(t.X)
	case *ast.IndexListExpr:
		return w.ref(t.X)
	case *ast.Ident:
		return typeRef{name: t.Name}
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && w.imports[id.Name] != "" {
			ref := typeRef{path: w.imports[id.Name], name: t.Sel.Name}
			if slices.Contains(w.unnamed, ref.path) {
				ref.clause = id.Name
			}
			return ref
		}
	}
	return typeRef{path: "?.", name: brief(types.ExprString(e))}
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
	if list == nil {
		return ""
	}
	return types.ExprString(&ast.FuncType{Params: w.fields(list, false)})
}

func (w *writer) paramsText(list *ast.FieldList) string {
	s := w.text(&ast.FuncType{Params: list}, "func")
	return "[" + strings.TrimSuffix(strings.TrimPrefix(s, "("), ")") + "]"
}

func (w *writer) expr(e ast.Expr) ast.Expr {
	switch t := e.(type) {
	case *ast.Ident:
		if number := w.rename[t.Name]; number != "" {
			return ast.NewIdent(number)
		}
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
		if len(f.Names) > 1 { // a, b, c T: do not repeat a long T
			if s := types.ExprString(typ); len(s) > 64 {
				typ = ast.NewIdent(fmt.Sprintf("%x", sha256.Sum256([]byte(s))))
			}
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
