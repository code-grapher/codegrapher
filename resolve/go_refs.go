package resolve

import (
	"go/ast"
	"go/token"
	"strings"

	"github.com/specscore/codegrapher/model"
)

// goRefKey identifies a reference the way the extractor records it: by
// position, edge kind, and the last segment of the referenced name.
type goRefKey struct {
	line, col int
	kind      model.EdgeKind
	name      string
}

func goKeyOf(ref model.UnresolvedReference) goRefKey {
	name := ref.ReferenceName
	return goRefKey{ref.Line, ref.Column, ref.ReferenceKind, name[strings.LastIndexByte(name, '.')+1:]}
}

// goTarget is what the walk found a reference to denote. node is empty when
// the reference certainly has no indexed target (status goOutside) or could
// not be followed (goUnknown).
type goTarget struct {
	status goStatus
	node   string
	// instantiates marks a call that converts to a struct type; the graph
	// records those as instantiations.
	instantiates bool
}

// goFileRefs resolves every reference of one file in a single scoped walk.
type goFileRefs struct {
	ps      *goPackages
	file    *goFile
	targets map[goRefKey]goTarget
}

// fileTargets returns the resolved references of file, or nil when the file
// cannot be read or parsed.
func (ps *goPackages) fileTargets(file string) map[goRefKey]goTarget {
	f := ps.open(file)
	if f == nil {
		return nil
	}
	ps.testView = ps.testViewOf(f)
	defer func() { ps.testView = nil }()
	w := &goFileRefs{ps: ps, file: f, targets: map[goRefKey]goTarget{}}
	for _, decl := range f.syntax.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			w.funcDecl(d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					w.exprs(v.Values, nil)
				}
			}
		}
	}
	return w.targets
}

func (w *goFileRefs) record(pos token.Pos, kind model.EdgeKind, name string, t goTarget) {
	p := w.file.fset.Position(pos)
	key := goRefKey{p.Line, p.Column - 1, kind, name}
	// Chained calls start at the same position. Two same-named calls in one
	// chain that disagree cannot be told apart by the extracted reference.
	if prev, ok := w.targets[key]; ok && prev != t {
		t = goTarget{status: goOutside}
	}
	w.targets[key] = t
}

func (w *goFileRefs) recordDecl(pos token.Pos, kind model.EdgeKind, name string, expr ast.Expr, scope *goScope) {
	t := goTarget{status: goOutside}
	if _, local := scope.lookup(goQualifier(expr)); !local {
		var d *goDecl
		if d, t.status = w.ps.denotes(expr, w.file, scope); d != nil {
			t.node = d.nodeID()
		}
	}
	w.record(pos, kind, name, t)
}

// goQualifier returns the leading identifier of a possibly qualified name.
func goQualifier(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return goQualifier(e.X)
	}
	return ""
}

func (w *goFileRefs) funcDecl(d *ast.FuncDecl) {
	scope := typeParamScope(d.Type.TypeParams, nil).child()
	if d.Recv != nil && len(d.Recv.List) > 0 {
		_, params := goReceiver(d)
		for _, param := range params {
			if id, ok := param.(*ast.Ident); ok {
				scope.bind(id.Name, goBinding{isType: true})
			}
		}
	}
	w.typeRefs(d.Type, scope)
	inner := scope.child()
	w.bindFields(d.Recv, inner, scope)
	w.funcBody(d.Type, d.Body, inner, scope)
}

// typeRefs records the types named in a signature.
func (w *goFileRefs) typeRefs(ft *ast.FuncType, scope *goScope) {
	visit := func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.SelectorExpr:
			w.recordDecl(e.Sel.Pos(), model.EdgeReferences, e.Sel.Name, e, scope)
			return false
		case *ast.Ident:
			w.recordDecl(e.Pos(), model.EdgeReferences, e.Name, e, scope)
		}
		return true
	}
	for _, list := range []*ast.FieldList{ft.Params, ft.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			ast.Inspect(field.Type, visit)
		}
	}
}

// bindFields binds the names of a parameter list in scope. Their types are read
// in typeScope: a parameter named like a package does not hide that package
// from the signature.
func (w *goFileRefs) bindFields(list *ast.FieldList, scope, typeScope *goScope) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		b := goBinding{status: goKnown, typ: goType{field.Type, w.file, typeScope}}
		for _, name := range field.Names {
			scope.bind(name.Name, b)
		}
	}
}

func (w *goFileRefs) funcBody(ft *ast.FuncType, body *ast.BlockStmt, scope, typeScope *goScope) {
	if body == nil {
		return
	}
	inner := scope.child()
	w.bindFields(ft.Params, inner, typeScope)
	w.bindFields(ft.Results, inner, typeScope)
	w.stmts(body.List, inner.child())
}

func (w *goFileRefs) exprs(list []ast.Expr, scope *goScope) {
	for _, e := range list {
		w.expr(e, scope)
	}
}

// expr records the calls and composite literals in e.
func (w *goFileRefs) expr(e ast.Expr, scope *goScope) {
	if e == nil {
		return
	}
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			w.funcBody(n.Type, n.Body, scope, scope)
			return false
		case *ast.CallExpr:
			w.call(n, scope)
		case *ast.CompositeLit:
			switch typ := n.Type.(type) {
			case *ast.Ident:
				w.recordDecl(n.Pos(), model.EdgeInstantiates, typ.Name, typ, scope)
			case *ast.SelectorExpr:
				w.recordDecl(n.Pos(), model.EdgeInstantiates, typ.Sel.Name, typ, scope)
			}
		}
		return true
	})
}

func (w *goFileRefs) call(call *ast.CallExpr, scope *goScope) {
	var name string
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		name = fun.Sel.Name
	default:
		return // the extractor names no other callee
	}
	c := w.ps.callee(call.Fun, w.file, scope, 0)
	t := goTarget{status: c.status, node: c.node}
	if t.status == goKnown && t.node == "" {
		t.status = goOutside
	}
	if c.decl != nil && c.decl.typ != nil {
		_, t.instantiates = c.decl.typ.Type.(*ast.StructType)
	}
	w.record(call.Pos(), model.EdgeCalls, name, t)
}

func (w *goFileRefs) stmts(list []ast.Stmt, scope *goScope) {
	for _, s := range list {
		w.stmt(s, scope)
	}
}

// stmt walks one statement, binding what it declares in scope.
func (w *goFileRefs) stmt(s ast.Stmt, scope *goScope) {
	switch s := s.(type) {
	case nil:
	case *ast.BlockStmt:
		if s != nil {
			w.stmts(s.List, scope.child())
		}
	case *ast.ExprStmt:
		w.expr(s.X, scope)
	case *ast.SendStmt:
		w.expr(s.Chan, scope)
		w.expr(s.Value, scope)
	case *ast.IncDecStmt:
		w.expr(s.X, scope)
	case *ast.GoStmt:
		w.expr(s.Call, scope)
	case *ast.DeferStmt:
		w.expr(s.Call, scope)
	case *ast.ReturnStmt:
		w.exprs(s.Results, scope)
	case *ast.LabeledStmt:
		w.stmt(s.Stmt, scope)
	case *ast.AssignStmt:
		w.assign(s, scope)
	case *ast.DeclStmt:
		w.declStmt(s, scope)
	case *ast.IfStmt:
		inner := scope.child()
		w.stmt(s.Init, inner)
		w.expr(s.Cond, inner)
		w.stmt(s.Body, inner)
		w.stmt(s.Else, inner)
	case *ast.ForStmt:
		inner := scope.child()
		w.stmt(s.Init, inner)
		w.expr(s.Cond, inner)
		w.stmt(s.Post, inner)
		w.stmt(s.Body, inner)
	case *ast.RangeStmt:
		w.rangeStmt(s, scope)
	case *ast.SwitchStmt:
		inner := scope.child()
		w.stmt(s.Init, inner)
		w.expr(s.Tag, inner)
		w.clauses(s.Body, inner)
	case *ast.TypeSwitchStmt:
		w.typeSwitch(s, scope)
	case *ast.SelectStmt:
		w.clauses(s.Body, scope)
	}
}

func (w *goFileRefs) clauses(body *ast.BlockStmt, scope *goScope) {
	for _, clause := range body.List {
		inner := scope.child()
		switch c := clause.(type) {
		case *ast.CaseClause:
			w.exprs(c.List, inner)
			w.stmts(c.Body, inner)
		case *ast.CommClause:
			w.stmt(c.Comm, inner)
			w.stmts(c.Body, inner)
		}
	}
}

func (w *goFileRefs) assign(s *ast.AssignStmt, scope *goScope) {
	w.exprs(s.Rhs, scope)
	if s.Tok != token.DEFINE {
		w.exprs(s.Lhs, scope)
		return
	}
	bound := make([]goBinding, len(s.Lhs))
	for i := range s.Lhs {
		bound[i].typ, bound[i].status = w.ps.assigned(s.Rhs, len(s.Lhs), i, w.file, scope, 0)
	}
	for i, lhs := range s.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		if _, redeclared := scope.names[id.Name]; redeclared {
			continue // := reuses a variable of the same scope, type included
		}
		scope.bind(id.Name, bound[i])
	}
}

func (w *goFileRefs) declStmt(s *ast.DeclStmt, scope *goScope) {
	gen, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		switch spec := spec.(type) {
		case *ast.ValueSpec:
			w.exprs(spec.Values, scope)
			bound := make([]goBinding, len(spec.Names))
			for i := range spec.Names {
				bound[i].typ, bound[i].status = w.ps.specType(spec, i, w.file, scope, 0)
			}
			for i, name := range spec.Names {
				scope.bind(name.Name, bound[i])
			}
		case *ast.TypeSpec:
			b := goBinding{isType: true, status: goOutside}
			// Only literals and aliases are followed: a local type defined
			// from a named one does not inherit its methods.
			switch spec.Type.(type) {
			case *ast.StructType, *ast.InterfaceType, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType:
				b.status = goKnown
			default:
				if spec.Assign.IsValid() {
					b.status = goKnown
				}
			}
			b.typ = goType{spec.Type, w.file, scope}
			scope.bind(spec.Name.Name, b)
		}
	}
}

func (w *goFileRefs) rangeStmt(s *ast.RangeStmt, scope *goScope) {
	w.expr(s.X, scope)
	inner := scope.child()
	if s.Tok == token.DEFINE {
		var key, value goBinding
		if t, status := w.ps.infer(s.X, w.file, scope, 0); status == goKnown {
			key, value = w.ps.rangeTypes(t)
		} else {
			key.status, value.status = status, status
		}
		for i, e := range []ast.Expr{s.Key, s.Value} {
			if id, ok := e.(*ast.Ident); ok {
				inner.bind(id.Name, [...]goBinding{key, value}[i])
			}
		}
	} else {
		w.expr(s.Key, scope)
		w.expr(s.Value, scope)
	}
	w.stmt(s.Body, inner)
}

// rangeTypes returns the types of the iteration variables of a range over t.
func (ps *goPackages) rangeTypes(t goType) (key, value goBinding) {
	u, status := ps.underlying(t)
	if status != goKnown {
		return goBinding{status: status}, goBinding{status: status}
	}
	key.status, value.status = goOutside, goOutside
	switch lit := u.expr.(type) {
	case *ast.FuncType: // range over an iterator: the yield function's parameters
		if lit.Params == nil || len(lit.Params.List) == 0 {
			return key, value
		}
		yield, ok := lit.Params.List[0].Type.(*ast.FuncType)
		if !ok {
			return key, value
		}
		var params []goBinding
		for _, field := range yield.Params.List {
			for range max(len(field.Names), 1) {
				params = append(params, goBinding{status: goKnown, typ: goType{field.Type, u.file, u.scope}})
			}
		}
		if len(params) > 0 {
			key = params[0]
		}
		if len(params) > 1 {
			value = params[1]
		}
	case *ast.ChanType:
		key.typ, key.status = ps.element(u, false)
	default:
		key.typ, key.status = ps.element(u, true)
		value.typ, value.status = ps.element(u, false)
	}
	return key, value
}

func (w *goFileRefs) typeSwitch(s *ast.TypeSwitchStmt, scope *goScope) {
	inner := scope.child()
	w.stmt(s.Init, inner)
	var name string
	var subject goBinding
	switch a := s.Assign.(type) {
	case *ast.ExprStmt:
		w.expr(a.X, inner)
	case *ast.AssignStmt:
		w.exprs(a.Rhs, inner)
		if id, ok := a.Lhs[0].(*ast.Ident); ok && len(a.Rhs) == 1 {
			name = id.Name
			subject.typ, subject.status = w.ps.infer(a.Rhs[0], w.file, inner, 0)
		}
	}
	for _, stmt := range s.Body.List {
		clause, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		body := inner.child()
		b := subject
		if len(clause.List) == 1 {
			if id, ok := clause.List[0].(*ast.Ident); !ok || id.Name != "nil" {
				b = goBinding{status: goKnown, typ: goType{clause.List[0], w.file, inner}}
			}
		}
		body.bind(name, b)
		w.stmts(clause.Body, body)
	}
}
