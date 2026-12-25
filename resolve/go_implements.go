package resolve

import (
	"go/ast"
	"maps"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/model"
)

// goMethodSet maps method names to canonical signatures.
type goMethodSet map[string]string

// crossModuleImplements returns heuristic implements edges between structs and
// interfaces declared in different modules. Method names alone are far too weak
// a signal between modules, so an edge needs the complete method set, embedded
// types included, with identical parameter and result types, and one of the two
// packages must import the other, directly or through indexed packages.
func (ps *goPackages) crossModuleImplements() []model.Edge {
	type typeInfo struct {
		decl    *goDecl
		methods goMethodSet
	}
	var ifaces []typeInfo
	structsByMethod := map[string][]*typeInfo{}
	for _, dir := range slices.Sorted(maps.Keys(ps.byDir)) {
		p := ps.importable(dir)
		if p == nil {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(p.decls)) {
			d := p.decls[name]
			if d.typ == nil || d.typ.TypeParams != nil || d.typ.Assign.IsValid() {
				continue
			}
			switch d.typ.Type.(type) {
			case *ast.InterfaceType:
				if set, ok := ps.methodSet(d); ok && len(set) > 0 {
					ifaces = append(ifaces, typeInfo{d, set})
				}
			case *ast.StructType:
				set, _ := ps.methodSet(d)
				info := &typeInfo{d, set}
				for method := range set {
					structsByMethod[method] = append(structsByMethod[method], info)
				}
			}
		}
	}

	reach := newGoReachability(ps)
	var edges []model.Edge
	for _, iface := range ifaces {
		// Only structs with the interface's rarest method can qualify.
		var candidates []*typeInfo
		first := true
		for method := range iface.methods {
			if c := structsByMethod[method]; first || len(c) < len(candidates) {
				candidates, first = c, false
			}
		}
		ifacePkg := iface.decl.file.pkg
		ifaceModule := ps.modules.owner(ifacePkg.dir)
		for _, s := range candidates {
			structPkg := s.decl.file.pkg
			if ps.modules.owner(structPkg.dir) == ifaceModule || !s.methods.covers(iface.methods) {
				continue
			}
			if !reach.imports(structPkg, ifacePkg) && !reach.imports(ifacePkg, structPkg) {
				continue
			}
			edges = append(edges, model.Edge{
				Source:     s.decl.nodeID(),
				Target:     iface.decl.nodeID(),
				Kind:       model.EdgeImplements,
				Line:       s.decl.file.line(s.decl.typ.Pos()),
				Provenance: "heuristic",
			})
		}
	}
	return edges
}

func (s goMethodSet) covers(want goMethodSet) bool {
	for name, sig := range want {
		if have, ok := s[name]; !ok || have != sig {
			return false
		}
	}
	return true
}

// methodSet returns the methods of a struct or interface type with their
// canonical signatures. ok is false when part of the set could not be
// determined; the methods found are still returned, because a struct may
// satisfy an interface with those alone.
func (ps *goPackages) methodSet(d *goDecl) (goMethodSet, bool) {
	members, status := ps.members(goType{&ast.Ident{Name: d.name}, d.file, nil}, "")
	set, ok := goMethodSet{}, status == goKnown
	for name, m := range members {
		if !m.method {
			continue
		}
		sig, known := ps.canonicalSignature(m.typ.expr.(*ast.FuncType), m.typ.file, m.typ.scope)
		if !known {
			ok = false
			continue
		}
		if !ast.IsExported(name) {
			name = m.typ.file.pkg.dir + "." + name // distinct per declaring package
		}
		set[name] = sig
	}
	return set, ok
}

// canonicalSignature renders a signature so that two are equal exactly when
// their parameter and result types are identical, wherever they are declared.
func (ps *goPackages) canonicalSignature(ft *ast.FuncType, f *goFile, scope *goScope) (string, bool) {
	params, ok := ps.canonicalFields(ft.Params, f, scope)
	if !ok {
		return "", false
	}
	results, ok := ps.canonicalFields(ft.Results, f, scope)
	return "(" + params + ")(" + results + ")", ok
}

func (ps *goPackages) canonicalFields(list *ast.FieldList, f *goFile, scope *goScope) (string, bool) {
	if list == nil {
		return "", true
	}
	var parts []string
	for _, field := range list.List {
		typ, ok := ps.canonicalType(goType{field.Type, f, scope}, 0)
		if !ok {
			return "", false
		}
		for range max(len(field.Names), 1) {
			parts = append(parts, typ)
		}
	}
	return strings.Join(parts, ","), true
}

var goPredeclaredTypes = map[string]string{
	"bool": "bool", "byte": "uint8", "complex64": "complex64", "complex128": "complex128",
	"error": "error", "float32": "float32", "float64": "float64",
	"int": "int", "int8": "int8", "int16": "int16", "int32": "int32", "int64": "int64",
	"rune": "int32", "string": "string",
	"uint": "uint", "uint8": "uint8", "uint16": "uint16", "uint32": "uint32", "uint64": "uint64",
	"uintptr": "uintptr", "any": "any",
}

// canonicalType renders a type expression, or reports false when it uses
// something syntax cannot identify, such as an unbound type parameter.
func (ps *goPackages) canonicalType(t goType, depth int) (string, bool) {
	if depth > maxGoInferDepth {
		return "", false
	}
	wrap := func(prefix string, expr ast.Expr) (string, bool) {
		inner, ok := ps.canonicalType(goType{expr, t.file, t.scope}, depth+1)
		return prefix + inner, ok
	}
	switch e := t.expr.(type) {
	case *ast.ParenExpr:
		return wrap("", e.X)
	case *ast.StarExpr:
		return wrap("*", e.X)
	case *ast.Ellipsis:
		return wrap("...", e.Elt)
	case *ast.ArrayType:
		switch length := e.Len.(type) {
		case nil:
			return wrap("[]", e.Elt)
		case *ast.BasicLit:
			return wrap("["+length.Value+"]", e.Elt)
		}
		return "", false
	case *ast.ChanType:
		switch e.Dir {
		case ast.SEND:
			return wrap("chan<- ", e.Value)
		case ast.RECV:
			return wrap("<-chan ", e.Value)
		}
		return wrap("chan ", e.Value)
	case *ast.MapType:
		key, ok := wrap("map[", e.Key)
		if !ok {
			return "", false
		}
		return wrap(key+"]", e.Value)
	case *ast.FuncType:
		sig, ok := ps.canonicalSignature(e, t.file, t.scope)
		return "func" + sig, ok
	case *ast.InterfaceType:
		return "any", e.Methods == nil || len(e.Methods.List) == 0
	case *ast.StructType:
		return "struct{}", e.Fields == nil || len(e.Fields.List) == 0
	case *ast.Ident, *ast.SelectorExpr:
		return ps.canonicalName(t, nil, depth)
	case *ast.IndexExpr:
		return ps.canonicalInstance(t, e.X, []ast.Expr{e.Index}, depth)
	case *ast.IndexListExpr:
		return ps.canonicalInstance(t, e.X, e.Indices, depth)
	}
	return "", false
}

func (ps *goPackages) canonicalInstance(t goType, generic ast.Expr, args []ast.Expr, depth int) (string, bool) {
	rendered := make([]string, len(args))
	for i, arg := range args {
		var ok bool
		if rendered[i], ok = ps.canonicalType(goType{arg, t.file, t.scope}, depth+1); !ok {
			return "", false
		}
	}
	name, ok := ps.canonicalName(goType{generic, t.file, t.scope}, goTypeArgs(args, t.file, t.scope), depth)
	return name + "[" + strings.Join(rendered, ",") + "]", ok
}

func (ps *goPackages) canonicalName(t goType, args []goType, depth int) (string, bool) {
	if id, ok := t.expr.(*ast.Ident); ok {
		if b, local := t.scope.lookup(id.Name); local {
			if b.status != goKnown {
				return "", false
			}
			return ps.canonicalType(b.typ, depth+1)
		}
	}
	d, status := ps.denotes(t.expr, t.file, t.scope)
	if status == goKnown {
		if d.typ == nil {
			return "", false
		}
		if d.typ.Assign.IsValid() {
			if d.typ.TypeParams != nil {
				return "", false
			}
			return ps.canonicalType(d.named(args).typ, depth+1)
		}
		return d.file.pkg.dir + "#" + d.name, true
	}
	switch e := t.expr.(type) {
	case *ast.Ident:
		name, ok := goPredeclaredTypes[e.Name]
		return name, ok
	case *ast.SelectorExpr:
		// Outside the index: the import path still identifies the type.
		for _, imp := range t.file.imports {
			if imp.name == goQualifier(e.X) || imp.name == "" && goDefaultImportName(imp.path) == goQualifier(e.X) {
				return imp.path + "." + e.Sel.Name, true
			}
		}
	}
	return "", false
}

// goReachability answers whether one package imports another, directly or
// through other indexed packages.
type goReachability struct {
	ps      *goPackages
	reached map[*goPackage]map[*goPackage]bool
}

func newGoReachability(ps *goPackages) *goReachability {
	return &goReachability{ps: ps, reached: map[*goPackage]map[*goPackage]bool{}}
}

func (r *goReachability) imports(from, to *goPackage) bool {
	reached, ok := r.reached[from]
	if !ok {
		reached = map[*goPackage]bool{}
		queue := []*goPackage{from}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			for _, f := range p.files {
				for _, imp := range f.imports {
					if q := r.ps.imported(f, imp.path); q != nil && !reached[q] {
						reached[q] = true
						queue = append(queue, q)
					}
				}
			}
		}
		r.reached[from] = reached
	}
	return reached[to]
}
