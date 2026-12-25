package upgrade

import (
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/mod/module"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/internal/golib"
	"github.com/specscore/codegrapher/model"
)

// The index records a method or field of a library with its type only when the
// calling file states that type. members fills the gap: it runs Go's type
// checker over the sources of this module and of what it imports, as far as
// they are on this machine. Files that changed since they were indexed keep
// what the index says.

// memberFinder resolves the methods and fields of one library in one module.
type memberFinder struct {
	*finder
	m     across.Module
	as    string // the module path by which m requires the library
	inUse *golib.Version
	own   *golib.Version

	// The results.
	uses    []across.Use
	missing map[module.Version]bool // imported, but not on this machine
	others  int                     // files without types, see Result
	// unread says why no sources could be read, or "". Then the uses are those
	// that the index knows, and nothing is compared.
	unread string

	mu    sync.Mutex
	found map[string]*golib.Version  // module path → what is selected for it
	vars  map[string]map[string]bool // see varStated
	fresh map[string]bool            // the files that are as they were indexed
	on    map[string]golib.Platforms // where those files are built

	checker *golib.Checker
}

// kindOpen is the kind of a use whose value has no known type, but whose name
// the library declares for a type of its own.
const kindOpen model.EdgeKind = "open"

// kindStated is the kind of a call of a method on a value whose type this module
// writes down. Other values can have another type after an upgrade, such as the
// result of a function of the library.
const kindStated model.EdgeKind = "stated"

// declaration is a top-level declaration of this module, with the members that
// it uses.
type declaration struct {
	node       model.Node
	start, end int
	uses       []across.Use
	// open holds the names selected from values whose type is not known, and
	// openFields whether one of them can be a field.
	open       map[string]int // with the first line
	openFields bool
}

// members finds the uses of the library in m, those of methods and fields
// resolved where possible.
func (f *finder) members(m across.Module, as string, inUse *golib.Version) *memberFinder {
	r := &memberFinder{finder: f, m: m, as: as, inUse: inUse,
		own:     golib.Folder(filepath.Join(f.root, filepath.FromSlash(m.Dir)), m.Path),
		missing: map[module.Version]bool{}, found: map[string]*golib.Version{}, vars: map[string]map[string]bool{}, fresh: map[string]bool{}, on: map[string]golib.Platforms{}}
	r.checker = golib.NewChecker(r.find)

	declarations := r.declarations()
	for file := range m.Files {
		if _, ok := declarations[file]; !ok && r.fresh[file] {
			r.others++
		}
	}
	if !r.checker.HasStandard() {
		r.missing[module.Version{Path: golib.Standard}] = true
	}
	dirs := map[string]bool{} // of the library's packages in use
	for _, u := range m.Uses {
		if u.Module != as {
			continue
		}
		dirs[strings.TrimPrefix(strings.TrimPrefix(u.Package, as), "/")] = true
		d := at(declarations[u.Node.FilePath], u.Line)
		if d == nil || d.keeps(u) {
			r.uses = append(r.uses, u)
		}
	}
	members := map[string]bool{}
	for dir := range dirs {
		inUse.Package(dir).Members(members)
	}
	for _, list := range declarations {
		for _, d := range list {
			r.uses = append(r.uses, d.uses...)
			for name, line := range d.open {
				if members[name] {
					r.uses = append(r.uses, across.Use{Module: as, Node: d.node, ExternalReference: model.ExternalReference{Package: as, Name: name, Kind: kindOpen, Line: line}})
				}
			}
		}
	}
	return r
}

// platforms returns where the code of some uses is built, 0 if it is unknown.
func (r *memberFinder) platforms(uses []across.Use) golib.Platforms {
	var out golib.Platforms
	for _, u := range uses {
		on := r.on[u.Node.FilePath]
		if on == 0 {
			return 0
		}
		out |= on
	}
	return out
}

func at(list []*declaration, line int) *declaration {
	for _, d := range list {
		if d.start <= line && line <= d.end {
			return d
		}
	}
	return nil
}

// keeps reports whether a use that the index recorded still counts next to
// what the type checker found in the same declaration.
func (d *declaration) keeps(u across.Use) bool {
	switch {
	case u.Kind == model.EdgeImports:
		return true
	case u.Kind == model.EdgeFields && u.Name == model.UnknownReceiver:
		return d.openFields
	case u.Kind == model.EdgeFields:
		return d.openFields && !slices.ContainsFunc(d.uses, func(v across.Use) bool {
			return v.Kind == model.EdgeFields && v.Package == u.Package && (v.Receiver == u.Name || v.Name == u.Name)
		})
	case u.Receiver == model.UnknownReceiver:
		return false // resolved, or an open name
	case u.Receiver != "":
		return d.open[u.Name] > 0
	}
	return true
}

// find returns the version that holds a package for this module.
func (r *memberFinder) find(importPath string) (*golib.Version, string) {
	under := func(modulePath string) (string, bool) {
		rest, ok := strings.CutPrefix(importPath, modulePath)
		return strings.TrimPrefix(rest, "/"), ok && (rest == "" || rest[0] == '/')
	}
	held := r.m.File.Holder(importPath)
	consider := func(modulePath string) {
		if _, ok := under(modulePath); ok && len(modulePath) > len(held) {
			held = modulePath
		}
	}
	for p := range r.graph(r.m) {
		consider(p)
	}
	dir, _ := under(held)
	if held == r.as && r.inUse.Package(dir).Missing != "" {
		held = "" // a module provides it that this go.mod does not require
	}
	switch held {
	case r.m.Path:
		return r.own, dir
	case r.as:
		return r.inUse, dir
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if held == "" {
		if !golib.IsStandard(importPath) {
			r.missing[module.Version{Path: importPath}] = true
		}
		return nil, ""
	}
	v, ok := r.found[held]
	if !ok {
		s := r.selected(r.m, held)
		if s.folder != "" {
			v = golib.Folder(s.folder, held)
		} else if v = r.version(s.Version); v == nil {
			r.missing[s.Version] = true
		}
		r.found[held] = v
	}
	return v, dir
}

// declarations checks every package of the module and returns what each
// declaration uses, by file.
func (r *memberFinder) declarations() map[string][]*declaration {
	dirs := map[string]bool{}
	for file := range r.m.Files {
		dirs[strings.Trim(path.Dir(strings.TrimPrefix("/"+file, "/"+r.m.Dir)), "/.")] = true
	}
	out := map[string][]*declaration{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	limit := make(chan struct{}, runtime.GOMAXPROCS(0))
	for dir := range dirs {
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()
			var inside, outside []golib.Source
			sources, others := r.own.Sources(r.checker.Fset, dir, true)
			mu.Lock()
			for _, f := range slices.Concat(sources, others) {
				if name := path.Join(r.m.Dir, f.Name); r.m.Files[name] == indexer.HashContent(f.Data) {
					r.fresh[name] = true
					r.on[name] = golib.PlatformsOf(f.Name, f.Data)
				}
			}
			mu.Unlock()
			for _, s := range sources {
				if strings.HasSuffix(s.File.Name.Name, "_test") {
					outside = append(outside, s)
				} else {
					inside = append(inside, s)
				}
			}
			for i, files := range [][]golib.Source{inside, outside} {
				if len(files) == 0 {
					continue
				}
				info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
				r.checker.Check(path.Join(r.m.Path, dir)+strings.Repeat("_test", i), files, info)
				for _, s := range files {
					name := path.Join(r.m.Dir, s.Name)
					mu.Lock()
					fresh := r.fresh[name]
					mu.Unlock()
					if fresh {
						list := r.inFile(name, s.File, info)
						mu.Lock()
						out[name] = list
						mu.Unlock()
					}
				}
			}
		})
	}
	wg.Wait()
	return out
}

func (r *memberFinder) inFile(name string, f *ast.File, info *types.Info) []*declaration {
	var out []*declaration
	line := func(p token.Pos) int { return r.checker.Fset.Position(p).Line }
	add := func(n ast.Node, kind model.NodeKind, id *ast.Ident) {
		d := &declaration{start: line(n.Pos()), end: line(n.End()), open: map[string]int{},
			node: model.Node{Kind: kind, Language: model.LangGo, Name: id.Name, FilePath: name, StartLine: line(n.Pos())}}
		if id.Name == "_" {
			d.node = model.Node{Kind: model.KindFile, Language: model.LangGo, Name: path.Base(name), FilePath: name, StartLine: 1}
		}
		r.collect(d, n, info)
		out = append(out, d)
	}
	for _, decl := range f.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			kind := model.KindFunction
			if decl.Recv != nil {
				kind = model.KindMethod
			}
			add(decl, kind, decl.Name)
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					kind := model.KindTypeAlias
					switch spec.Type.(type) {
					case *ast.StructType:
						kind = model.KindStruct
					case *ast.InterfaceType:
						kind = model.KindInterface
					}
					add(spec, kind, spec.Name)
				case *ast.ValueSpec:
					kind := model.KindVariable
					if decl.Tok == token.CONST {
						kind = model.KindConstant
					}
					add(spec, kind, spec.Names[0])
				}
			}
		}
	}
	return out
}

// collect finds the methods and fields that n uses.
func (r *memberFinder) collect(d *declaration, n ast.Node, info *types.Info) {
	called := map[ast.Expr]bool{}
	written := map[types.Object]bool{} // the variables of which the type is
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			for _, id := range n.Names {
				written[info.Defs[id]] = n.Type != nil
			}
		case *ast.AssignStmt:
			for i, e := range n.Lhs {
				if id, ok := e.(*ast.Ident); ok && info.Defs[id] != nil && len(n.Lhs) == len(n.Rhs) {
					written[info.Defs[id]] = r.states(n.Rhs[i], info, written)
				}
			}
		case *ast.CallExpr:
			called[ast.Unparen(n.Fun)] = true
		case *ast.CompositeLit:
			r.literal(d, n, info)
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok {
				if _, ok := info.Uses[id].(*types.PkgName); ok {
					return false
				}
			}
			s := info.Selections[n]
			if s == nil || !r.selection(d, n, s, r.states(n.X, info, written)) {
				if line := r.checker.Fset.Position(n.Sel.Pos()).Line; d.open[n.Sel.Name] == 0 {
					d.open[n.Sel.Name] = line
				}
				d.openFields = d.openFields || !called[n]
			}
		}
		return true
	})
}

func (r *memberFinder) use(d *declaration, pos token.Pos, kind model.EdgeKind, t *types.TypeName, name string) {
	ref := model.ExternalReference{Package: t.Pkg().Path(), Receiver: t.Name(), Name: name, Kind: kind, Line: r.checker.Fset.Position(pos).Line}
	if name == "" { // the fields as a whole
		ref.Receiver, ref.Name = "", t.Name()
	}
	d.uses = append(d.uses, across.Use{Module: r.as, ExternalReference: ref, Node: d.node})
}

func (r *memberFinder) literal(d *declaration, lit *ast.CompositeLit, info *types.Info) {
	if len(lit.Elts) == 0 {
		return
	}
	typ := info.Types[lit].Type
	if typ == nil || invalid(typ) {
		d.openFields = true
		return
	}
	if p, ok := typ.Underlying().(*types.Pointer); ok { // &T left out in a list
		typ = p.Elem()
	}
	t := r.holder(typ)
	if _, ok := typ.Underlying().(*types.Struct); !ok || t == nil || !r.inLibrary(t) {
		return
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			r.use(d, lit.Pos(), model.EdgeFields, t, "")
			return
		}
		if id, ok := kv.Key.(*ast.Ident); ok {
			r.use(d, id.Pos(), model.EdgeFields, t, id.Name)
		}
	}
}

func (r *memberFinder) inLibrary(t *types.TypeName) bool {
	return t.Pkg() != nil && !golib.IsStandard(t.Pkg().Path()) && r.m.File.Holder(t.Pkg().Path()) == r.as
}

// selection records what s denotes if the library declares it. It returns
// false when that is not certain. stated says whether this module writes down
// the type of the value.
func (r *memberFinder) selection(d *declaration, sel *ast.SelectorExpr, s *types.Selection, stated bool) bool {
	kind := model.EdgeCalls
	if s.Kind() == types.FieldVal {
		kind = model.EdgeFields
	}
	holders, ok := r.holdersOf(s.Recv(), s.Obj(), s.Index())
	if !ok {
		return false
	}
	// The library's type can get the member from another one; whether it still
	// does is for the comparison.
	if i := slices.IndexFunc(holders, func(t *types.TypeName) bool { return t != nil && r.inLibrary(t) }); i >= 0 {
		// An own type can get the method from another type that it embeds.
		if stated && i == 0 && kind == model.EdgeCalls {
			kind = kindStated
		}
		r.use(d, sel.Sel.Pos(), kind, holders[i], sel.Sel.Name)
		return true
	}
	// The fields of an unnamed struct are part of the declaration that holds it.
	// Those of a type made from another one are not.
	return s.Obj().Pkg() == nil || holders[len(holders)-1] == nil || r.m.File.Holder(s.Obj().Pkg().Path()) != r.as
}

// states reports whether this module writes down the type of e, in full: not as
// the result of another module's function, nor by another module's name for it.
func (r *memberFinder) states(e ast.Expr, info *types.Info, written map[types.Object]bool) bool {
	for t := info.TypeOf(e); t != nil; {
		switch u := t.(type) {
		case *types.Alias:
			if !r.isOwn(u.Obj()) {
				return false
			}
			t = u.Rhs()
			continue
		case *types.Pointer:
			t = u.Elem()
			continue
		}
		break
	}
	if info.Types[e].IsType() {
		return true
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return r.states(e.X, info, written)
	case *ast.StarExpr:
		return r.states(e.X, info, written)
	case *ast.UnaryExpr:
		return e.Op == token.AND && r.states(e.X, info, written)
	case *ast.CompositeLit, *ast.TypeAssertExpr:
		return true
	case *ast.Ident:
		v, ok := info.Uses[e].(*types.Var)
		return ok && (written[v] || r.varStated(v) || v.Kind() == types.RecvVar || v.Kind() == types.ParamVar || v.Kind() == types.ResultVar)
	case *ast.SelectorExpr:
		v, ok := info.Uses[e.Sel].(*types.Var)
		return ok && (v.IsField() && v.Origin() == v && r.isOwn(v) || r.varStated(v))
	case *ast.CallExpr:
		fun := ast.Unparen(e.Fun)
		if sel, ok := fun.(*ast.SelectorExpr); ok {
			fun = sel.Sel
		}
		id, ok := fun.(*ast.Ident)
		if !ok {
			return false
		}
		f, ok := info.Uses[id].(*types.Func)
		return ok && r.isOwn(f) && f.Origin() == f && f.Signature().TypeParams() == nil
	}
	return false
}

// varStated reports whether v is a variable of a package of this module that is
// declared with its type.
func (r *memberFinder) varStated(v *types.Var) bool {
	if v.Kind() != types.PackageVar || !r.isOwn(v) {
		return false
	}
	dir := strings.Trim(strings.TrimPrefix(v.Pkg().Path(), r.m.Path), "/")
	if strings.HasSuffix(v.Pkg().Name(), "_test") {
		dir = strings.TrimSuffix(dir, "_test")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.vars[dir] == nil {
		r.vars[dir] = map[string]bool{}
		files, _ := r.own.Sources(token.NewFileSet(), dir, true)
		for _, f := range files {
			for _, decl := range f.File.Decls {
				if d, ok := decl.(*ast.GenDecl); ok && d.Tok == token.VAR {
					for _, spec := range d.Specs {
						for _, id := range spec.(*ast.ValueSpec).Names {
							r.vars[dir][f.File.Name.Name+"."+id.Name] = spec.(*ast.ValueSpec).Type != nil
						}
					}
				}
			}
		}
	}
	return r.vars[dir][v.Pkg().Name()+"."+v.Name()]
}

func (r *memberFinder) isOwn(o types.Object) bool {
	return o.Pkg() != nil && r.m.File.Holder(o.Pkg().Path()) == r.m.Path
}

// holdersOf returns the types that lead from recv to a member, the one that
// declares it last; a type without a name is nil. It returns false when a type
// on the way embeds one that is not known, which may have the member too.
func (r *memberFinder) holdersOf(recv types.Type, member types.Object, index []int) ([]*types.TypeName, bool) {
	if len(index) > 1 && !embedsKnown(recv, len(index)-1) {
		return nil, false
	}
	at := recv
	holders := []*types.TypeName{r.holder(at)}
	for _, i := range index[:len(index)-1] {
		s, ok := deref(at).Underlying().(*types.Struct)
		if !ok || i >= s.NumFields() {
			return nil, false
		}
		at = s.Field(i).Type()
		holders = append(holders, r.holder(at))
	}
	if fn, ok := member.(*types.Func); ok {
		// An interface can have the method from one that it embeds.
		if recv := fn.Origin().Signature().Recv(); recv != nil {
			if t := r.holder(recv.Type()); t != nil && t != holders[len(holders)-1] {
				if !embedsKnown(at, 100) {
					return nil, false
				}
				holders = append(holders, t)
			}
		}
	}
	return holders, true
}

func deref(t types.Type) types.Type {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

// holder returns the declared type that t is or points to, or nil. Of several
// names for it, one that the library declares comes first.
func (r *memberFinder) holder(t types.Type) *types.TypeName {
	for {
		switch u := t.(type) {
		case *types.Alias:
			if r.inLibrary(u.Obj()) {
				return u.Obj()
			}
			t = u.Rhs()
		case *types.Pointer:
			t = u.Elem()
		case *types.Named:
			return u.Origin().Obj()
		default:
			return nil
		}
	}
}

func invalid(t types.Type) bool {
	b, ok := deref(t).Underlying().(*types.Basic)
	return ok && b.Kind() == types.Invalid
}

// embedsKnown reports whether all types are known that t embeds up to a depth.
func embedsKnown(t types.Type, depth int) bool {
	seen := map[types.Type]bool{}
	var known func(t types.Type, depth int) bool
	known = func(t types.Type, depth int) bool {
		if invalid(t) {
			return false
		}
		t = types.Unalias(deref(t))
		if depth == 0 || seen[t] {
			return true
		}
		seen[t] = true
		switch u := t.Underlying().(type) {
		case *types.Struct:
			for f := range u.Fields() {
				if f.Embedded() && !known(f.Type(), depth-1) {
					return false
				}
			}
		case *types.Interface:
			for e := range u.EmbeddedTypes() {
				if !known(e, depth-1) {
					return false
				}
			}
		}
		return true
	}
	return known(t, depth)
}
