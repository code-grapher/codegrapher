package extract

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/specscore/codegrapher/model"
)

// External references are what lets one index answer for another: they name the
// declarations of other modules that this file uses, by import path. They come
// from this file's syntax alone. A method counts only when the file writes down
// the receiver's type (a parameter, a typed variable, a composite literal);
// what a function of another module returns is not known here.

type goExternalScope struct {
	imports []goExternalImport
	// cases holds the types listed in a type switch, by the assignment in it.
	cases map[ast.Node][]ast.Expr
}

type goExternalImport struct {
	alias string // "" when the import has none
	path  string
	local bool // in the standard library
}

// goExternalTarget is a declaration of another package; receiver is "" for a
// package-level one.
type goExternalTarget struct {
	pkg, pkgName, receiver, name string
}

// goExternalRefs returns those of refs that denote declarations of other
// packages, and the uses in f that refs does not hold. refs must have been
// extracted from f; node returns the ID of the node that a declaration belongs to.
func goExternalRefs(f *ast.File, fset *token.FileSet, refs []model.UnresolvedReference, node func(ast.Decl, ast.Spec) string) []model.ExternalReference {
	x := &goExternalScope{cases: map[ast.Node][]ast.Expr{}}
	external := false
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		first, _, _ := strings.Cut(p, "/")
		imp := goExternalImport{path: p, local: !strings.Contains(first, ".")}
		if spec.Name != nil {
			imp.alias = spec.Name.Name
		}
		external = external || !imp.local
		x.imports = append(x.imports, imp)
	}
	if !external {
		return nil
	}

	ast.Inspect(f, func(n ast.Node) bool {
		if sw, ok := n.(*ast.TypeSwitchStmt); ok {
			for _, clause := range sw.Body.List {
				if c, ok := clause.(*ast.CaseClause); ok {
					x.cases[sw.Assign] = append(x.cases[sw.Assign], c.List...)
				}
			}
		}
		return true
	})

	// A reference is identified the way the extractor records it. Two calls of
	// one name can start at the same position (a.F().F()); when they denote
	// different things the reference is ambiguous and stays out.
	type refKey struct {
		line, col int
		kind      model.EdgeKind
		name      string
	}
	targets := map[refKey][]goExternalTarget{}
	record := func(pos token.Pos, kind model.EdgeKind, name string, t []goExternalTarget) {
		p := fset.Position(pos)
		key := refKey{p.Line, p.Column - 1, kind, name}
		if prev, seen := targets[key]; seen && !slices.Equal(prev, t) {
			t = nil
		}
		targets[key] = t
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			switch fun := n.Fun.(type) {
			case *ast.Ident:
				record(n.Pos(), model.EdgeCalls, fun.Name, nil)
			case *ast.SelectorExpr:
				record(n.Pos(), model.EdgeCalls, fun.Sel.Name, x.selected(fun))
			}
		case *ast.CompositeLit:
			if typ, ok := n.Type.(*ast.SelectorExpr); ok {
				record(n.Pos(), model.EdgeInstantiates, typ.Sel.Name, x.packageMember(typ))
			}
		case *ast.FuncType:
			for _, list := range []*ast.FieldList{n.Params, n.Results} {
				if list == nil {
					continue
				}
				for _, field := range list.List {
					ast.Inspect(field.Type, func(n ast.Node) bool {
						if typ, ok := n.(*ast.SelectorExpr); ok {
							record(typ.Sel.Pos(), model.EdgeReferences, typ.Sel.Name, x.packageMember(typ))
						}
						return true
					})
				}
			}
		}
		return true
	})

	var out []model.ExternalReference
	for _, ref := range refs {
		name := ref.ReferenceName[strings.LastIndexByte(ref.ReferenceName, '.')+1:]
		for _, t := range targets[refKey{ref.Line, ref.Column, ref.ReferenceKind, name}] {
			out = append(out, model.ExternalReference{
				FromNodeID: ref.FromNodeID, Package: t.pkg, PackageName: t.pkgName,
				Receiver: t.receiver, Name: t.name, Kind: ref.ReferenceKind, Line: ref.Line,
			})
		}
	}
	return x.addUses(out, f, fset, node)
}

// addUses adds the uses of declarations of other packages that refs lacks, once
// per node: names of a package anywhere, calls of methods in declarations that
// have no node of their own, and the types whose fields are used.
func (x *goExternalScope) addUses(refs []model.ExternalReference, f *ast.File, fset *token.FileSet, node func(ast.Decl, ast.Spec) string) []model.ExternalReference {
	type use struct {
		from   string
		fields bool
		goExternalTarget
	}
	seen := map[use]bool{}
	for _, r := range refs {
		seen[use{r.FromNodeID, false, goExternalTarget{r.Package, r.PackageName, r.Receiver, r.Name}}] = true
	}
	visit := func(from string, root ast.Node) {
		add := func(pos token.Pos, kind model.EdgeKind, targets []goExternalTarget) {
			for _, t := range targets {
				u := use{from, kind == model.EdgeFields, t}
				if seen[u] {
					continue
				}
				seen[u] = true
				refs = append(refs, model.ExternalReference{FromNodeID: from, Package: t.pkg, PackageName: t.pkgName,
					Receiver: t.receiver, Name: t.name, Kind: kind, Line: fset.Position(pos).Line})
			}
		}
		called := map[*ast.SelectorExpr]bool{}
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr); ok {
					called[sel] = true
				}
			case *ast.CompositeLit:
				if n.Type != nil && len(n.Elts) > 0 {
					add(n.Pos(), model.EdgeFields, x.namedType(n.Type, 0))
				}
			case *ast.SelectorExpr:
				if t := x.packageMember(n); t != nil {
					add(n.Pos(), model.EdgeUses, t)
					return false
				}
				targets := x.selected(n)
				if called[n] {
					add(n.Pos(), model.EdgeUses, targets)
					break
				}
				for i, t := range targets {
					targets[i] = goExternalTarget{t.pkg, t.pkgName, "", t.receiver}
				}
				add(n.Pos(), model.EdgeFields, targets)
			}
			return true
		})
	}
	for _, decl := range f.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok {
			visit(node(decl, nil), decl)
			continue
		}
		for _, spec := range group.Specs {
			if _, ok := spec.(*ast.ImportSpec); !ok {
				visit(node(decl, spec), spec)
			}
		}
	}
	return refs
}

// goDecl returns the syntax that declares id in this file, or nil. The parser
// resolves identifiers within a file; that is all that is needed here, because
// an import and a package-level declaration cannot share a name.
func goDecl(id *ast.Ident) any {
	if id.Obj == nil { //nolint:staticcheck // see above: file-local resolution suffices
		return nil
	}
	return id.Obj.Decl
}

// selected returns what the callee x.name denotes, if another module declares
// it. The receiver is model.UnknownReceiver when x is a value of some type of
// that module, but the file does not say which.
func (x *goExternalScope) selected(sel *ast.SelectorExpr) []goExternalTarget {
	if t := x.packageMember(sel); t != nil {
		return t
	}
	if !sel.Sel.IsExported() {
		return nil
	}
	receiver := x.typeOf(sel.X, 0)
	if receiver == nil {
		receiver = x.origin(sel.X, 0)
		for i := range receiver {
			receiver[i].name = model.UnknownReceiver
		}
	}
	out := make([]goExternalTarget, 0, len(receiver))
	for _, t := range receiver {
		out = append(out, goExternalTarget{t.pkg, t.pkgName, t.name, sel.Sel.Name})
	}
	return out
}

// packageMember returns the declaration a package-qualified name denotes, or
// nil when sel is no such name. An import without a local name goes by its
// package clause, which only its own repository knows: the clause it must have
// is recorded with the reference, and several imports may be candidates.
func (x *goExternalScope) packageMember(sel *ast.SelectorExpr) []goExternalTarget {
	id, ok := sel.X.(*ast.Ident)
	if !ok || goDecl(id) != nil {
		return nil
	}
	member := func(imp goExternalImport, pkgName string) []goExternalTarget {
		if imp.local {
			return nil
		}
		return []goExternalTarget{{pkg: imp.path, pkgName: pkgName, name: sel.Sel.Name}}
	}
	for _, imp := range x.imports {
		if imp.alias == id.Name {
			return member(imp, "")
		}
	}
	var candidates []goExternalTarget
	for _, imp := range x.imports {
		if imp.alias != "" {
			continue
		}
		if GoImportBaseName(imp.path) == id.Name {
			return member(imp, id.Name)
		}
		candidates = append(candidates, member(imp, id.Name)...)
	}
	return candidates
}

// goMaxInference bounds how many declarations are followed for one expression.
const goMaxInference = 8

// typeOf returns the type of e when the file states it and another package
// declares it; name is the type.
func (x *goExternalScope) typeOf(e ast.Expr, depth int) []goExternalTarget {
	if depth > goMaxInference {
		return nil
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return x.typeOf(e.X, depth+1)
	case *ast.StarExpr:
		return x.typeOf(e.X, depth+1)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return x.typeOf(e.X, depth+1)
		}
	case *ast.CompositeLit:
		return x.namedType(e.Type, depth+1)
	case *ast.TypeAssertExpr:
		return x.namedType(e.Type, depth+1)
	case *ast.CallExpr:
		if fun, ok := e.Fun.(*ast.Ident); ok && fun.Name == "new" && goDecl(fun) == nil && len(e.Args) == 1 {
			return x.namedType(e.Args[0], depth+1)
		}
	case *ast.Ident:
		typ, value := goDeclared(e)
		if typ != nil {
			return x.namedType(typ, depth+1)
		}
		if value != nil {
			return x.typeOf(value, depth+1)
		}
	case *ast.SelectorExpr:
		if typ := goFieldType(e, depth); typ != nil {
			return x.namedType(typ, depth+1)
		}
	}
	return nil
}

// goDeclared returns the type written in the declaration of a variable, or
// else the expression that initializes it alone.
func goDeclared(id *ast.Ident) (typ, value ast.Expr) {
	switch d := goDecl(id).(type) {
	case *ast.Field:
		return d.Type, nil
	case *ast.ValueSpec:
		if d.Type != nil {
			return d.Type, nil
		}
		for i, name := range d.Names {
			if name.Name == id.Name && len(d.Values) == len(d.Names) {
				return nil, d.Values[i]
			}
		}
	case *ast.AssignStmt:
		for i, lhs := range d.Lhs {
			if name, ok := lhs.(*ast.Ident); ok && name.Name == id.Name && len(d.Rhs) == len(d.Lhs) {
				return nil, d.Rhs[i]
			}
		}
	}
	return nil, nil
}

// goFieldType returns the type of the field that sel selects from a variable
// whose struct type this file declares.
func goFieldType(sel *ast.SelectorExpr, depth int) ast.Expr {
	var owner ast.Expr
	switch base := sel.X.(type) {
	case *ast.Ident:
		typ, value := goDeclared(base)
		if typ == nil {
			if ref, ok := value.(*ast.UnaryExpr); ok && ref.Op == token.AND {
				value = ref.X
			}
			if lit, ok := value.(*ast.CompositeLit); ok {
				typ = lit.Type
			}
		}
		owner = typ
	case *ast.SelectorExpr:
		if depth < goMaxInference {
			owner = goFieldType(base, depth+1)
		}
	}
	if ptr, ok := owner.(*ast.StarExpr); ok {
		owner = ptr.X
	}
	id, ok := owner.(*ast.Ident)
	if !ok {
		return nil
	}
	spec, ok := goDecl(id).(*ast.TypeSpec)
	if !ok {
		return nil
	}
	st, ok := spec.Type.(*ast.StructType)
	if !ok {
		return nil
	}
	for _, field := range st.Fields.List {
		for _, name := range field.Names {
			if name.Name == sel.Sel.Name {
				return field.Type
			}
		}
	}
	return nil
}

// namedType returns the type of another package that typ, or a pointer to it,
// names.
func (x *goExternalScope) namedType(typ ast.Expr, depth int) []goExternalTarget {
	if depth > goMaxInference {
		return nil
	}
	switch t := typ.(type) {
	case *ast.ParenExpr:
		return x.namedType(t.X, depth+1)
	case *ast.StarExpr:
		return x.namedType(t.X, depth+1)
	case *ast.IndexExpr:
		return x.namedType(t.X, depth+1)
	case *ast.IndexListExpr:
		return x.namedType(t.X, depth+1)
	case *ast.SelectorExpr:
		return x.packageMember(t)
	case *ast.Ident:
		if spec, ok := goDecl(t).(*ast.TypeSpec); ok && spec.Assign.IsValid() {
			return x.namedType(spec.Type, depth+1)
		}
	}
	return nil
}

// origin returns something of each package that the type of e can come from, for
// an e whose type the file does not state. It is what tells that a method call
// may lead to another module; more than one package means that it is not known
// which.
func (x *goExternalScope) origin(e ast.Expr, depth int) []goExternalTarget {
	if depth > goMaxInference {
		return nil
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return x.origin(e.X, depth+1)
	case *ast.StarExpr:
		return x.origin(e.X, depth+1)
	case *ast.UnaryExpr: // &x, <-x and, in a range clause, range x
		return x.origin(e.X, depth+1)
	case *ast.IndexExpr:
		return x.origin(e.X, depth+1)
	case *ast.SliceExpr:
		return x.origin(e.X, depth+1)
	case *ast.CompositeLit:
		return x.packagesIn(e.Type, depth+1)
	case *ast.TypeAssertExpr:
		return x.packagesIn(e.Type, depth+1)
	case *ast.CallExpr:
		if fun, ok := e.Fun.(*ast.Ident); ok && (fun.Name == "new" || fun.Name == "make") && goDecl(fun) == nil && len(e.Args) > 0 {
			return x.packagesIn(e.Args[0], depth+1)
		}
		return x.origin(e.Fun, depth+1)
	case *ast.SelectorExpr:
		if t := x.packageMember(e); t != nil {
			return t
		}
		if t := x.typeOf(e.X, depth+1); t != nil {
			return t
		}
		if typ := goFieldType(e, depth); typ != nil {
			return x.packagesIn(typ, depth+1)
		}
		return x.origin(e.X, depth+1)
	case *ast.Ident:
		switch d := goDecl(e).(type) {
		case *ast.FuncDecl:
			return x.packagesIn(d.Type, depth+1)
		case *ast.TypeSpec:
			return x.packagesIn(e, depth+1)
		case *ast.AssignStmt:
			if types := x.cases[d]; types != nil {
				var out []goExternalTarget
				for _, typ := range types {
					out = append(out, x.packagesIn(typ, depth+1)...)
				}
				return out
			}
			if len(d.Rhs) == 1 {
				return x.origin(d.Rhs[0], depth+1)
			}
		}
		typ, value := goDeclared(e)
		if typ != nil {
			return x.packagesIn(typ, depth+1)
		}
		if value != nil {
			return x.origin(value, depth+1)
		}
	}
	return nil
}

// packagesIn returns the names of other packages in typ that a method called on
// a value of the type, or on what is taken out of it, can come from.
func (x *goExternalScope) packagesIn(typ ast.Expr, depth int) []goExternalTarget {
	if depth > goMaxInference {
		return nil
	}
	fields := func(list *ast.FieldList, embedded bool) (out []goExternalTarget) {
		if list == nil {
			return nil
		}
		for _, field := range list.List {
			if !embedded || len(field.Names) == 0 {
				out = append(out, x.packagesIn(field.Type, depth+1)...)
			}
		}
		return out
	}
	switch t := typ.(type) {
	case *ast.ParenExpr:
		return x.packagesIn(t.X, depth+1)
	case *ast.StarExpr:
		return x.packagesIn(t.X, depth+1)
	case *ast.ArrayType:
		return x.packagesIn(t.Elt, depth+1)
	case *ast.Ellipsis:
		return x.packagesIn(t.Elt, depth+1)
	case *ast.ChanType:
		return x.packagesIn(t.Value, depth+1)
	case *ast.MapType:
		return append(x.packagesIn(t.Key, depth+1), x.packagesIn(t.Value, depth+1)...)
	case *ast.IndexExpr:
		return append(x.packagesIn(t.X, depth+1), x.packagesIn(t.Index, depth+1)...)
	case *ast.FuncType:
		return fields(t.Results, false)
	case *ast.StructType:
		return fields(t.Fields, true)
	case *ast.InterfaceType:
		return fields(t.Methods, true)
	case *ast.SelectorExpr:
		return x.packageMember(t)
	case *ast.Ident:
		if spec, ok := goDecl(t).(*ast.TypeSpec); ok {
			return x.packagesIn(spec.Type, depth+1)
		}
	}
	return nil
}

var goMajorVersionSegment = regexp.MustCompile(`^v[0-9]+$`)

// GoImportBaseName is the package name an import path suggests.
func GoImportBaseName(importPath string) string {
	name := path.Base(importPath)
	if goMajorVersionSegment.MatchString(name) {
		name = path.Base(path.Dir(importPath))
	}
	if i := strings.LastIndex(name, ".v"); i > 0 {
		name = name[:i]
	}
	return name
}

// GoMayCallMethods reports whether the given lines of a Go file could call an
// exported method: they call an exported name of something that is not known to
// be an imported package. It does for a file that cannot be parsed.
func GoMayCallMethods(src []byte, startLine, endLine int) bool {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return true
	}
	packages := map[string]bool{}
	for _, spec := range f.Imports {
		if spec.Name != nil {
			packages[spec.Name.Name] = true
		} else if p, err := strconv.Unquote(spec.Path.Value); err == nil {
			packages[GoImportBaseName(p)] = true
		}
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil || found || fset.Position(n.End()).Line < startLine || fset.Position(n.Pos()).Line > endLine {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sel.Sel.IsExported() {
				id, isIdent := sel.X.(*ast.Ident)
				found = !isIdent || goDecl(id) != nil || !packages[id.Name]
			}
		}
		return !found
	})
	return found
}
