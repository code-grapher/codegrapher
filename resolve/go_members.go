package resolve

import (
	"go/ast"
	"go/token"
	"slices"

	"github.com/specscore/codegrapher/model"
)

// goMember is a field or method of a type.
type goMember struct {
	name   string
	typ    goType // the field's type, or the method's *ast.FuncType
	method bool
	decl   *goDecl   // a method declared on a named type
	pos    token.Pos // a method listed in an interface
}

// node returns the graph node ID of a method; fields have none.
func (m goMember) node() string {
	switch {
	case m.decl != nil:
		return m.decl.nodeID()
	case m.method:
		return model.GenerateNodeID(m.typ.file.path, model.KindMethod, m.name, m.typ.file.line(m.pos))
	}
	return ""
}

// worst combines the completeness of several member sets. An unknown part
// outweighs an outside one: it might still hold an indexed member.
func (s goStatus) worst(other goStatus) goStatus {
	if s == goUnknown || other == goUnknown {
		return goUnknown
	}
	return max(s, other)
}

// member finds the field or method name on t, promoted ones included.
func (ps *goPackages) member(t goType, name string) (goMember, goStatus) {
	members, status := ps.members(t, name)
	if m, ok := members[name]; ok {
		return m, goKnown
	}
	if status == goKnown {
		status = goOutside // t is fully known and has no such member
	}
	return goMember{}, status
}

// members returns the members of t selected by Go's promotion rules: the
// shallowest embedding depth wins, and a name found twice at that depth is
// selected by neither. only restricts the search to one name; "" collects all.
//
// A type that could not be followed may itself declare a name found further
// down, so nothing below its depth is reported.
func (ps *goPackages) members(t goType, only string) (map[string]goMember, goStatus) {
	out := map[string]goMember{}
	blocked := map[string]bool{}
	seen := map[*goDecl]bool{}
	level, status := []goType{t}, goKnown
	for len(level) > 0 && status == goKnown {
		var next []goType
		var visited []*goDecl
		found := map[string][]goMember{}
		for _, t := range level {
			l := ps.layer(t)
			if l.status != goKnown {
				status = status.worst(l.status)
				continue
			}
			if l.decl != nil {
				if seen[l.decl] {
					continue
				}
				visited = append(visited, l.decl)
			}
			members, embedded, st := ps.layerMembers(l, only)
			status = status.worst(st)
			for _, m := range members {
				found[m.name] = append(found[m.name], m)
			}
			next = append(next, embedded...)
		}
		for name, ms := range found {
			if _, shallower := out[name]; shallower || blocked[name] {
				continue
			}
			if len(ms) == 1 {
				out[name] = ms[0]
			} else {
				blocked[name] = true
			}
		}
		if only != "" && len(found) > 0 {
			break
		}
		for _, d := range visited {
			seen[d] = true
		}
		level = next
	}
	return out, status
}

// goLayer is one type in an embedding hierarchy: the declaration whose methods
// apply, if any, and the type literal underneath.
type goLayer struct {
	status    goStatus
	decl      *goDecl
	scope     *goScope // binds decl's type parameters
	lit       goType
	litStatus goStatus // of lit; a type defined from an unindexed one still has its own methods
}

func (ps *goPackages) layer(t goType) goLayer {
	for range maxGoInferDepth {
		d := ps.deref(t)
		if d.status != goKnown || d.decl == nil {
			return goLayer{status: d.status, lit: d.typ, litStatus: d.status}
		}
		if d.decl.typ.Assign.IsValid() { // alias
			t = d.typ
			continue
		}
		// A defined type keeps the members of the struct or interface literal
		// below it, but not the methods of a type it was defined from.
		lit, status := ps.underlying(d.typ)
		return goLayer{status: goKnown, decl: d.decl, scope: d.typ.scope, lit: lit, litStatus: status}
	}
	return goLayer{}
}

// layerMembers returns the members declared by one layer and the types it
// embeds. Embedded interfaces are flattened into the interface's own layer.
func (ps *goPackages) layerMembers(l goLayer, only string) (members []goMember, embedded []goType, status goStatus) {
	if l.decl != nil {
		p := l.decl.file.pkg
		if v := ps.testView; v != nil && v.base == p {
			p = v // test files may add methods
		}
		declared := map[string]bool{}
		for ; p != nil; p = p.base {
			for name, m := range p.methods[l.decl.name] {
				if only != "" && name != only || declared[name] {
					continue
				}
				declared[name] = true
				scope := l.scope
				if _, params := goReceiver(m.fn); len(params) > 0 {
					scope = receiverScope(l.decl.typ.TypeParams, params, l.scope)
				}
				members = append(members, goMember{name: name, typ: goType{m.fn.Type, m.file, scope}, method: true, decl: m})
			}
		}
	}
	switch lit := l.lit.expr.(type) {
	case *ast.InterfaceType:
		methods, status := ps.interfaceMembers(lit, l.lit, only, 0)
		return append(members, methods...), nil, status
	case *ast.StructType:
		for _, field := range lit.Fields.List {
			typ := goType{field.Type, l.lit.file, l.lit.scope}
			names := make([]string, 0, 1)
			for _, id := range field.Names {
				names = append(names, id.Name)
			}
			if len(field.Names) == 0 {
				names = append(names, goEmbeddedName(field.Type))
				embedded = append(embedded, typ)
			}
			for _, name := range names {
				if only == "" || name == only {
					members = append(members, goMember{name: name, typ: typ})
				}
			}
		}
	}
	return members, embedded, l.litStatus
}

func (ps *goPackages) interfaceMembers(lit *ast.InterfaceType, at goType, only string, depth int) ([]goMember, goStatus) {
	if depth > maxGoInferDepth {
		return nil, goUnknown
	}
	var out []goMember
	add := func(m goMember) {
		// Embedded interfaces may repeat a method; it is one method.
		if !slices.ContainsFunc(out, func(have goMember) bool { return have.name == m.name }) {
			out = append(out, m)
		}
	}
	status := goKnown
	for _, field := range lit.Methods.List {
		for _, id := range field.Names {
			if only == "" || id.Name == only {
				add(goMember{name: id.Name, typ: goType{field.Type, at.file, at.scope}, method: true, pos: field.Pos()})
			}
		}
	}
	for _, field := range lit.Methods.List {
		if len(field.Names) > 0 {
			continue
		}
		l := ps.layer(goType{field.Type, at.file, at.scope})
		inner, ok := l.lit.expr.(*ast.InterfaceType)
		if st := status.worst(l.status).worst(l.litStatus); st != goKnown {
			status = st
			continue
		}
		if !ok {
			status = goUnknown // a type set element, not a method set
			continue
		}
		methods, st := ps.interfaceMembers(inner, l.lit, only, depth+1)
		status = status.worst(st)
		for _, m := range methods {
			add(m)
		}
	}
	return out, status
}

// receiverScope binds the type parameter names of a method's receiver to what
// the type's own parameters are bound to in scope.
func receiverScope(declared *ast.FieldList, receiver []ast.Expr, scope *goScope) *goScope {
	var parent *goScope
	s := parent.child()
	var bound []goBinding
	if declared != nil {
		for _, field := range declared.List {
			for _, name := range field.Names {
				b, _ := scope.lookup(name.Name)
				bound = append(bound, b)
			}
		}
	}
	for i, param := range receiver {
		if id, ok := param.(*ast.Ident); ok {
			b := goBinding{isType: true}
			if i < len(bound) {
				b = bound[i]
			}
			s.bind(id.Name, b)
		}
	}
	return s
}

// goEmbeddedName returns the field name an embedded type declares.
func goEmbeddedName(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.SelectorExpr:
			return e.Sel.Name
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}
