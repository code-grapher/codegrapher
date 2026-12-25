package resolve

import (
	"go/ast"
	"go/token"
)

// This file derives, from syntax alone, what a Go expression denotes and which
// declared type it has. It is deliberately not a type checker (see
// docs/adr/003-parser-strategy.md): anything it cannot follow is reported as
// unknown instead of being guessed at.

// goStatus says how much is known about an expression or type.
type goStatus uint8

const (
	// goUnknown: syntax did not lead to a declaration.
	goUnknown goStatus = iota
	// goKnown: it is the accompanying declaration or type.
	goKnown
	// goOutside: it is certainly not declared in an indexed package — a
	// builtin, a function-local symbol, or a package that is not indexed or
	// whose module path is ambiguous.
	goOutside
)

// maxGoInferDepth bounds recursion through aliases, embedding and initializers.
const maxGoInferDepth = 40

// goType is a type expression with the file and scope it must be read in.
type goType struct {
	expr  ast.Expr
	file  *goFile
	scope *goScope
}

// goBinding is what a function-local name stands for.
type goBinding struct {
	isType bool
	status goStatus
	typ    goType // a variable's type, or the type a type name stands for
}

// goScope is a chain of function-local scopes.
type goScope struct {
	parent *goScope
	names  map[string]goBinding
}

func (s *goScope) child() *goScope { return &goScope{parent: s, names: map[string]goBinding{}} }

func (s *goScope) lookup(name string) (goBinding, bool) {
	for ; s != nil; s = s.parent {
		if b, ok := s.names[name]; ok {
			return b, true
		}
	}
	return goBinding{}, false
}

func (s *goScope) bind(name string, b goBinding) {
	if name != "_" && name != "" {
		s.names[name] = b
	}
}

// goDeref is the result of following a type expression to its definition:
// either a declared type, or a type literal when decl is nil.
type goDeref struct {
	status goStatus
	decl   *goDecl
	typ    goType // decl's definition, or the literal itself
}

// typeParamScope binds a declaration's type parameters to args. Parameters
// without an argument are bound as unknown types so that they never fall
// through to a package-level type with the same name.
func typeParamScope(params *ast.FieldList, args []goType) *goScope {
	if params == nil || len(params.List) == 0 {
		return nil
	}
	var parent *goScope
	s := parent.child()
	i := 0
	for _, field := range params.List {
		for _, name := range field.Names {
			b := goBinding{isType: true}
			if i < len(args) {
				b.status, b.typ = goKnown, args[i]
			}
			s.bind(name.Name, b)
			i++
		}
	}
	return s
}

// named returns the dereferenced form of a declared type.
func (d *goDecl) named(args []goType) goDeref {
	return goDeref{status: goKnown, decl: d, typ: goType{d.typ.Type, d.file, typeParamScope(d.typ.TypeParams, args)}}
}

// denotes resolves an identifier or package-qualified identifier to a
// package-level declaration. status is goUnknown when expr is something else,
// including a function-local name.
func (ps *goPackages) denotes(expr ast.Expr, f *goFile, scope *goScope) (*goDecl, goStatus) {
	switch e := expr.(type) {
	case *ast.Ident:
		if _, local := scope.lookup(e.Name); local {
			return nil, goUnknown
		}
		if d := f.pkg.lookup(e.Name); d != nil {
			return d, goKnown
		}
		if ast.IsExported(e.Name) {
			for _, p := range ps.dotImports(f) {
				if d := p.lookup(e.Name); d != nil {
					return d, goKnown
				}
			}
		}
		return nil, goOutside
	case *ast.SelectorExpr:
		qualifier, ok := e.X.(*ast.Ident)
		if !ok {
			return nil, goUnknown
		}
		if _, local := scope.lookup(qualifier.Name); local || f.pkg.lookup(qualifier.Name) != nil {
			return nil, goUnknown
		}
		p, state := ps.importNamed(f, qualifier.Name)
		if state == goImportIndexed && ast.IsExported(e.Sel.Name) {
			if d := p.lookup(e.Sel.Name); d != nil {
				return d, goKnown
			}
		}
		// An undeclared qualifier can only be an import whose package name
		// its path does not reveal. That package is not indexed, or its name
		// would be known.
		return nil, goOutside
	}
	return nil, goUnknown
}

// deref follows t, through pointers, parentheses and local names, to a
// declared type or a type literal. Aliases are not followed.
func (ps *goPackages) deref(t goType) goDeref {
	for range maxGoInferDepth {
		switch e := t.expr.(type) {
		case nil:
			return goDeref{}
		case *ast.ParenExpr:
			t.expr = e.X
		case *ast.StarExpr:
			t.expr = e.X
		case *ast.IndexExpr:
			return ps.instantiate(e.X, []ast.Expr{e.Index}, t)
		case *ast.IndexListExpr:
			return ps.instantiate(e.X, e.Indices, t)
		case *ast.Ident:
			if b, local := t.scope.lookup(e.Name); local {
				if !b.isType || b.status != goKnown {
					return goDeref{status: b.status}
				}
				t = b.typ
				continue
			}
			return ps.declaredType(t)
		case *ast.SelectorExpr:
			return ps.declaredType(t)
		default:
			return goDeref{status: goKnown, typ: t}
		}
	}
	return goDeref{}
}

func (ps *goPackages) declaredType(t goType) goDeref {
	d, status := ps.denotes(t.expr, t.file, t.scope)
	if status != goKnown {
		return goDeref{status: status}
	}
	if d.typ == nil {
		return goDeref{}
	}
	return d.named(nil)
}

// instantiate dereferences a generic type with explicit type arguments.
func (ps *goPackages) instantiate(generic ast.Expr, args []ast.Expr, at goType) goDeref {
	d, status := ps.denotes(generic, at.file, at.scope)
	if status != goKnown {
		return goDeref{status: status}
	}
	if d.typ == nil {
		return goDeref{}
	}
	return d.named(goTypeArgs(args, at.file, at.scope))
}

func goTypeArgs(args []ast.Expr, f *goFile, scope *goScope) []goType {
	out := make([]goType, len(args))
	for i, a := range args {
		out[i] = goType{a, f, scope}
	}
	return out
}

// underlying follows declared types down to a type literal.
func (ps *goPackages) underlying(t goType) (goType, goStatus) {
	for range maxGoInferDepth {
		d := ps.deref(t)
		if d.status != goKnown || d.decl == nil {
			return d.typ, d.status
		}
		t = d.typ
	}
	return goType{}, goUnknown
}

// goCallee is what the function operand of a call denotes.
type goCallee struct {
	status goStatus
	node   string // graph node of the callee; "" for locals and literals
	typ    goType // the function's type, or the target type of a conversion
	conv   bool   // the call converts to typ
	decl   *goDecl
	args   []goType // explicit type arguments
}

// callee resolves the function operand fun of a call.
func (ps *goPackages) callee(fun ast.Expr, f *goFile, scope *goScope, depth int) goCallee {
	if depth > maxGoInferDepth {
		return goCallee{}
	}
	switch e := fun.(type) {
	case *ast.ParenExpr:
		return ps.callee(e.X, f, scope, depth+1)
	case *ast.IndexExpr:
		return ps.instantiatedCallee(e, e.X, []ast.Expr{e.Index}, f, scope, depth)
	case *ast.IndexListExpr:
		return ps.instantiatedCallee(e, e.X, e.Indices, f, scope, depth)
	case *ast.Ident:
		if b, local := scope.lookup(e.Name); local {
			if b.status != goKnown {
				// Calling a local never reaches a package-level symbol, even
				// when the local's own type is not known.
				return goCallee{status: goOutside}
			}
			return goCallee{status: goKnown, typ: b.typ, conv: b.isType}
		}
		return ps.declaredCallee(e, f, scope, depth)
	case *ast.SelectorExpr:
		if d, status := ps.denotes(e, f, scope); d != nil || status == goOutside {
			return ps.declaredCallee(e, f, scope, depth)
		}
		t, status := ps.infer(e.X, f, scope, depth+1)
		if status != goKnown {
			return goCallee{status: status}
		}
		m, status := ps.member(t, e.Sel.Name)
		return goCallee{status: status, node: m.node(), typ: m.typ}
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.InterfaceType, *ast.StarExpr:
		return goCallee{status: goKnown, typ: goType{fun, f, scope}, conv: true}
	default:
		t, status := ps.infer(fun, f, scope, depth+1)
		return goCallee{status: status, typ: t}
	}
}

// declaredCallee resolves a call to a package-level name.
func (ps *goPackages) declaredCallee(fun ast.Expr, f *goFile, scope *goScope, depth int) goCallee {
	d, status := ps.denotes(fun, f, scope)
	if status != goKnown {
		return goCallee{status: status}
	}
	c := goCallee{status: goKnown, node: d.nodeID(), decl: d}
	switch {
	case d.fn != nil:
		c.typ = goType{d.fn.Type, d.file, nil}
	case d.typ != nil:
		c.typ, c.conv = goType{fun, f, scope}, true
	default:
		c.typ, _ = ps.valueType(d, depth+1)
	}
	return c
}

// instantiatedCallee resolves base[args], which is a generic function or type
// with explicit type arguments, or an element of a slice or map of functions.
func (ps *goPackages) instantiatedCallee(index, base ast.Expr, args []ast.Expr, f *goFile, scope *goScope, depth int) goCallee {
	if d, status := ps.denotes(base, f, scope); status == goKnown && d.val == nil {
		c := ps.declaredCallee(base, f, scope, depth)
		c.args = goTypeArgs(args, f, scope)
		if c.conv {
			c.typ = goType{index, f, scope}
		}
		return c
	} else if status == goOutside {
		return goCallee{status: goOutside}
	}
	t, status := ps.infer(index, f, scope, depth+1)
	return goCallee{status: status, typ: t}
}

// valueType returns the declared or inferred type of a package-level variable
// or constant.
func (ps *goPackages) valueType(d *goDecl, depth int) (goType, goStatus) {
	return ps.specType(d.val, d.idx, d.file, nil, depth)
}

// specType returns the type of the idx-th name a var or const spec declares.
func (ps *goPackages) specType(spec *ast.ValueSpec, idx int, f *goFile, scope *goScope, depth int) (goType, goStatus) {
	if spec.Type != nil {
		return goType{spec.Type, f, scope}, goKnown
	}
	return ps.assigned(spec.Values, len(spec.Names), idx, f, scope, depth)
}

// assigned returns the type of the idx-th of n targets assigned from values.
func (ps *goPackages) assigned(values []ast.Expr, n, idx int, f *goFile, scope *goScope, depth int) (goType, goStatus) {
	if len(values) == n {
		return ps.infer(values[idx], f, scope, depth+1)
	}
	if len(values) != 1 {
		return goType{}, goUnknown
	}
	if call, ok := ast.Unparen(values[0]).(*ast.CallExpr); ok {
		return ps.result(call, idx, f, scope, depth+1)
	}
	if idx == 0 { // v, ok := x.(T), m[k] or <-ch
		return ps.infer(values[0], f, scope, depth+1)
	}
	return goType{}, goOutside
}

// result returns the type of the idx-th result of a call.
func (ps *goPackages) result(call *ast.CallExpr, idx int, f *goFile, scope *goScope, depth int) (goType, goStatus) {
	if depth > maxGoInferDepth {
		return goType{}, goUnknown
	}
	c := ps.callee(call.Fun, f, scope, depth+1)
	if c.status == goOutside {
		if t, ok := ps.builtinResult(call, f, scope, depth); ok {
			return t, goKnown
		}
		// An outside function may still return an indexed type (through a type
		// parameter or a callback), so its results are merely unknown.
		return goType{}, goUnknown
	}
	if c.status != goKnown {
		return goType{}, c.status
	}
	if c.conv {
		return c.typ, goKnown
	}
	fn, status := ps.underlying(c.typ)
	if status != goKnown {
		return goType{}, status
	}
	ft, ok := fn.expr.(*ast.FuncType)
	if !ok || ft.Results == nil {
		return goType{}, goUnknown
	}
	if c.decl != nil && c.decl.fn != nil && ft.TypeParams != nil {
		fn.scope = typeParamScope(ft.TypeParams, ps.inferTypeArgs(ft, c.args, call.Args, f, scope, depth))
	}
	for _, field := range ft.Results.List {
		if width := max(len(field.Names), 1); idx >= width {
			idx -= width
			continue
		}
		return goType{field.Type, fn.file, fn.scope}, goKnown
	}
	return goType{}, goUnknown
}

// inferTypeArgs completes the explicit type arguments of a generic call with
// those a parameter of exactly type T or *T reveals. It stops at the first
// type parameter it cannot determine.
func (ps *goPackages) inferTypeArgs(ft *ast.FuncType, explicit []goType, args []ast.Expr, f *goFile, scope *goScope, depth int) []goType {
	out := explicit
	i := 0
	for _, tp := range ft.TypeParams.List {
		for _, name := range tp.Names {
			i++
			if i <= len(explicit) {
				continue
			}
			t, ok := ps.typeArgFor(name.Name, ft, args, f, scope, depth)
			if !ok {
				return out
			}
			out = append(out[:len(out):len(out)], t)
		}
	}
	return out
}

func (ps *goPackages) typeArgFor(name string, ft *ast.FuncType, args []ast.Expr, f *goFile, scope *goScope, depth int) (goType, bool) {
	at := 0
	for _, field := range ft.Params.List {
		typ := field.Type
		if star, ok := typ.(*ast.StarExpr); ok {
			typ = star.X
		}
		for range max(len(field.Names), 1) {
			if id, ok := typ.(*ast.Ident); ok && id.Name == name && at < len(args) {
				t, status := ps.infer(args[at], f, scope, depth+1)
				return t, status == goKnown
			}
			at++
		}
	}
	return goType{}, false
}

// builtinResult types the builtins whose result follows an argument.
func (ps *goPackages) builtinResult(call *ast.CallExpr, f *goFile, scope *goScope, depth int) (goType, bool) {
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok || len(call.Args) == 0 {
		return goType{}, false
	}
	switch id.Name {
	case "new", "make":
		return goType{call.Args[0], f, scope}, true
	case "append", "min", "max":
		t, status := ps.infer(call.Args[0], f, scope, depth+1)
		return t, status == goKnown
	}
	return goType{}, false
}

// infer returns the type of expr. A type name yields that type itself, which
// lets method expressions and method values share one path.
func (ps *goPackages) infer(expr ast.Expr, f *goFile, scope *goScope, depth int) (goType, goStatus) {
	if depth > maxGoInferDepth {
		return goType{}, goUnknown
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return ps.infer(e.X, f, scope, depth+1)
	case *ast.StarExpr:
		return ps.infer(e.X, f, scope, depth+1)
	case *ast.UnaryExpr:
		t, status := ps.infer(e.X, f, scope, depth+1)
		if e.Op != token.ARROW || status != goKnown {
			return t, status
		}
		return ps.element(t, false)
	case *ast.Ident:
		if b, local := scope.lookup(e.Name); local {
			return b.typ, b.status
		}
		return ps.declaredValue(e, f, scope, depth)
	case *ast.SelectorExpr:
		if d, status := ps.denotes(e, f, scope); d != nil || status == goOutside {
			return ps.declaredValue(e, f, scope, depth)
		}
		t, status := ps.infer(e.X, f, scope, depth+1)
		if status != goKnown {
			return goType{}, status
		}
		m, status := ps.member(t, e.Sel.Name)
		return m.typ, status
	case *ast.CompositeLit:
		if e.Type != nil {
			return goType{e.Type, f, scope}, goKnown
		}
	case *ast.FuncLit:
		return goType{e.Type, f, scope}, goKnown
	case *ast.TypeAssertExpr:
		if e.Type != nil {
			return goType{e.Type, f, scope}, goKnown
		}
		return ps.infer(e.X, f, scope, depth+1)
	case *ast.CallExpr:
		return ps.result(e, 0, f, scope, depth+1)
	case *ast.SliceExpr:
		return ps.infer(e.X, f, scope, depth+1)
	case *ast.IndexExpr:
		t, status := ps.infer(e.X, f, scope, depth+1)
		if status != goKnown {
			return goType{}, status
		}
		return ps.element(t, false)
	case *ast.BasicLit:
		return goType{}, goOutside
	}
	return goType{}, goUnknown
}

// declaredValue types a package-level name used as an expression.
func (ps *goPackages) declaredValue(expr ast.Expr, f *goFile, scope *goScope, depth int) (goType, goStatus) {
	d, status := ps.denotes(expr, f, scope)
	switch {
	case status != goKnown:
		return goType{}, status
	case d.fn != nil:
		return goType{d.fn.Type, d.file, nil}, goKnown
	case d.typ != nil:
		return goType{expr, f, scope}, goKnown
	default:
		return ps.valueType(d, depth+1)
	}
}

// element returns the element type of an array, slice, map or channel type,
// or the key type of a map when key is set.
func (ps *goPackages) element(t goType, key bool) (goType, goStatus) {
	u, status := ps.underlying(t)
	if status != goKnown {
		return goType{}, status
	}
	switch lit := u.expr.(type) {
	case *ast.Ellipsis:
		if !key {
			return goType{lit.Elt, u.file, u.scope}, goKnown
		}
	case *ast.ArrayType:
		if !key {
			return goType{lit.Elt, u.file, u.scope}, goKnown
		}
	case *ast.ChanType:
		return goType{lit.Value, u.file, u.scope}, goKnown
	case *ast.MapType:
		if key {
			return goType{lit.Key, u.file, u.scope}, goKnown
		}
		return goType{lit.Value, u.file, u.scope}, goKnown
	}
	return goType{}, goOutside
}
