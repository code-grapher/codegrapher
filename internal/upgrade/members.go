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
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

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
	m      across.Module
	as     string // the module path by which m requires the library
	inUse  *golib.Version
	target *golib.Version
	own    *golib.Version

	// The results.
	uses          []across.Use
	missing       map[module.Version]bool // imported, but not on this machine
	stale, others int                     // files without types, see Result
	timedOut      bool

	deadline <-chan time.Time

	mu    sync.Mutex
	found map[string]*golib.Version  // module path → what is selected for it now, and after the upgrade
	fresh map[string]bool            // the files that are as they were indexed
	on    map[string]golib.Platforms // where those files are built

	before, after *golib.Checker
	afterMu       sync.Mutex
}

// kindOpen is the kind of a use whose value has no known type, but whose name
// the library declares for a type of its own.
const kindOpen model.EdgeKind = "open"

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

// maxTime bounds the work of the type checker: input can be made to keep it
// busy forever. It is far more than large repositories need.
var maxTime = time.Minute

// members finds the uses of the library in m, those of methods and fields
// resolved where possible.
func (f *finder) members(m across.Module, as string, inUse, target *golib.Version) *memberFinder {
	deadline := time.After(maxTime)
	// The checker cannot be stopped, only left behind.
	done := make(chan *memberFinder, 1)
	go func() { done <- f.resolve(m, as, inUse, target) }()
	select {
	case r := <-done:
		r.deadline = deadline
		return r
	case <-deadline:
	}
	r := &memberFinder{timedOut: true}
	for _, u := range m.Uses {
		if u.Module == as {
			r.uses = append(r.uses, u)
		}
	}
	return r
}

func (f *finder) resolve(m across.Module, as string, inUse, target *golib.Version) *memberFinder {
	r := &memberFinder{finder: f, m: m, as: as, inUse: inUse, target: target,
		own:     golib.Folder(filepath.Join(f.root, filepath.FromSlash(m.Dir)), m.Path),
		missing: map[module.Version]bool{}, found: map[string]*golib.Version{}, fresh: map[string]bool{}, on: map[string]golib.Platforms{}}
	r.before = golib.NewChecker(func(p string) (*golib.Version, string) { return r.find(p, false) })
	r.after = golib.NewChecker(func(p string) (*golib.Version, string) { return r.find(p, true) })

	declarations := r.declarations()
	for file := range m.Files {
		if !r.fresh[file] {
			r.stale++
		} else if _, ok := declarations[file]; !ok {
			r.others++
		}
	}
	if !r.before.HasStandard() {
		r.missing[module.Version{Path: golib.Standard}] = true
	}
	type member struct {
		*declaration
		name string
	}
	indexed := map[member]bool{}
	dirs := map[string]bool{} // of the library's packages in use
	for _, u := range m.Uses {
		if u.Module != as {
			continue
		}
		dirs[strings.TrimPrefix(strings.TrimPrefix(u.Package, as), "/")] = true
		d := at(declarations[u.Node.FilePath], u.Line)
		indexed[member{d, u.Name}] = true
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
				if members[name] && !indexed[member{d, name}] {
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
	case u.Receiver != "":
		return d.open[u.Name] > 0
	}
	return true
}

// find returns the version that holds a package for this module. After the
// upgrade, the library is the other version.
func (r *memberFinder) find(importPath string, upgraded bool) (*golib.Version, string) {
	under := func(modulePath string) (string, bool) {
		rest, ok := strings.CutPrefix(importPath, modulePath)
		return strings.TrimPrefix(rest, "/"), ok && (rest == "" || rest[0] == '/')
	}
	if upgraded {
		if dir, ok := under(r.target.Module); ok {
			return r.target, dir
		}
	}
	held := r.m.Holder(importPath)
	consider := func(modulePath string) {
		if _, ok := under(modulePath); ok && len(modulePath) > len(held) {
			held = modulePath
		}
	}
	for p := range r.graph(r.m) {
		consider(p)
	}
	if upgraded && r.target.GoMod != nil {
		for _, req := range r.target.GoMod.Requires {
			consider(req.Path)
		}
	}
	dir, _ := under(held)
	switch held {
	case r.m.Path:
		return r.own, dir
	case r.as:
		return r.inUse, dir
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if held == "" {
		if !upgraded && !golib.IsStandard(importPath) {
			r.missing[module.Version{Path: importPath}] = true
		}
		return nil, ""
	}
	key := held
	if upgraded {
		key += "@upgraded"
	}
	v, ok := r.found[key]
	if !ok {
		s := r.selected(r.m, held)
		if upgraded && s.by == "" && r.target.GoMod != nil {
			// The other version of the library can need a newer one.
			for _, req := range r.target.GoMod.Requires {
				if req.Path == held && semver.Compare(req.Version, s.Version.Version) > 0 {
					s.Version.Version = req.Version
				}
			}
		}
		if s.folder != "" {
			v = golib.Folder(s.folder, held)
		} else if v = r.version(s.Version); v == nil && !upgraded {
			r.missing[s.Version] = true
		}
		r.found[key] = v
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
			sources, others := r.own.Sources(r.before.Fset, dir, true)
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
				info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
				r.before.Check(path.Join(r.m.Path, dir)+strings.Repeat("_test", i), files, info)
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
	line := func(p token.Pos) int { return r.before.Fset.Position(p).Line }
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
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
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
			if s == nil || !r.selection(d, n, s) {
				if line := r.before.Fset.Position(n.Sel.Pos()).Line; d.open[n.Sel.Name] == 0 {
					d.open[n.Sel.Name] = line
				}
				d.openFields = d.openFields || !called[n]
			}
		}
		return true
	})
}

func (r *memberFinder) use(d *declaration, pos token.Pos, kind model.EdgeKind, t *types.TypeName, name string) {
	ref := model.ExternalReference{Package: t.Pkg().Path(), Receiver: t.Name(), Name: name, Kind: kind, Line: r.before.Fset.Position(pos).Line}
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
	t := named(typ)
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
	return t.Pkg() != nil && !golib.IsStandard(t.Pkg().Path()) && r.m.Holder(t.Pkg().Path()) == r.as
}

// selection records what s denotes if the library declares it. It returns
// false when that is not certain.
func (r *memberFinder) selection(d *declaration, sel *ast.SelectorExpr, s *types.Selection) bool {
	kind := model.EdgeCalls
	if s.Kind() == types.FieldVal {
		kind = model.EdgeFields
	}
	holders, ok := holdersOf(s.Recv(), s.Obj(), s.Index())
	if !ok {
		return false
	}
	i := slices.IndexFunc(holders, func(t *types.TypeName) bool { return t != nil && r.inLibrary(t) })
	owner := holders[len(holders)-1]
	switch {
	case i < 0:
		// The fields of an unnamed struct are part of the declaration that
		// holds it. Those of a type made from another one are not.
		return s.Obj().Pkg() == nil || owner == nil || r.m.Holder(s.Obj().Pkg().Path()) != r.as
	case i == len(holders)-1:
		r.use(d, sel.Sel.Pos(), kind, owner, sel.Sel.Name)
		return true
	}
	// The library promotes the member from another type: it must still do so.
	first := holders[i]
	if !r.staysPromoted(first, s.Obj(), owner) {
		r.use(d, sel.Sel.Pos(), kind, first, sel.Sel.Name)
		return true
	}
	if owner != nil && r.inLibrary(owner) {
		r.use(d, sel.Sel.Pos(), kind, owner, sel.Sel.Name)
	}
	return true
}

// holdersOf returns the types that lead from recv to a member, the one that
// declares it last; a type without a name is nil. It returns false when a type
// on the way embeds one that is not known, which may have the member too.
func holdersOf(recv types.Type, member types.Object, index []int) ([]*types.TypeName, bool) {
	if len(index) > 1 && !embedsKnown(recv, len(index)-1) {
		return nil, false
	}
	at := recv
	holders := []*types.TypeName{named(at)}
	for _, i := range index[:len(index)-1] {
		s, ok := deref(at).Underlying().(*types.Struct)
		if !ok || i >= s.NumFields() {
			return nil, false
		}
		at = s.Field(i).Type()
		holders = append(holders, named(at))
	}
	if fn, ok := member.(*types.Func); ok {
		// An interface can have the method from one that it embeds.
		if r := fn.Origin().Signature().Recv(); r != nil {
			if t := named(r.Type()); t != nil && t != holders[len(holders)-1] {
				if !embedsKnown(at, 100) {
					return nil, false
				}
				holders = append(holders, t)
			}
		}
	}
	return holders, true
}

// stillThere reports whether Go's type checker finds a name after the upgrade.
// It has the last word on what is gone: without an answer, no method is.
func (r *memberFinder) stillThere(dir, receiver, name string) bool {
	return r.inTime(receiver != "", func() bool { found, _ := r.lookup(dir, receiver, name); return found })
}

// lacks reports whether the type checker knows all that receiver embeds after
// the upgrade, and nothing there provides name. The checker sees this platform
// only, so the code that uses the name must be built here.
func (r *memberFinder) lacks(dir, receiver, name string, where golib.Platforms) bool {
	if where != 0 && where&golib.Here() == 0 {
		return false
	}
	return r.inTime(false, func() bool { found, sure := r.lookup(dir, receiver, name); return !found && sure })
}

// sameField reports whether receiver has the same field after the upgrade, though
// it is another name for a type now. Like lacks, it holds for this platform.
func (r *memberFinder) sameField(dir, receiver, name string, where golib.Platforms) bool {
	if where != 0 && where&golib.Here() == 0 {
		return false
	}
	field := func(c *golib.Checker, modulePath string) string {
		p, err := c.Import(path.Join(modulePath, dir))
		if err != nil {
			return ""
		}
		t, ok := p.Scope().Lookup(receiver).(*types.TypeName)
		if !ok {
			return ""
		}
		s, ok := t.Type().Underlying().(*types.Struct)
		if !ok {
			return ""
		}
		for i := range s.NumFields() {
			if f := s.Field(i); f.Name() == name && !unknownIn(f.Type()) {
				return types.TypeString(f.Type(), func(p *types.Package) string {
					if rest, ok := strings.CutPrefix(p.Path(), modulePath); ok {
						return "library " + rest
					}
					return p.Path()
				}) + " " + s.Tag(i)
			}
		}
		return ""
	}
	return r.inTime(false, func() bool {
		was := field(r.before, r.as)
		return was != "" && was == field(r.after, r.target.Module)
	})
}

// unknownIn reports whether a part of t has no known type.
func unknownIn(t types.Type) bool {
	return strings.Contains(types.TypeString(t, nil), "invalid type")
}

// inTime returns the answer, or otherwise if there is no time left for one.
func (r *memberFinder) inTime(otherwise bool, answer func() bool) bool {
	if r.timedOut {
		return otherwise
	}
	done := make(chan bool, 1)
	go func() { done <- answer() }()
	select {
	case out := <-done:
		return out
	case <-r.deadline:
		r.timedOut = true
		return otherwise
	}
}

func (r *memberFinder) lookup(dir, receiver, name string) (found, sure bool) {
	p, err := r.after.Import(path.Join(r.target.Module, dir))
	if err != nil {
		return false, false
	}
	if receiver == "" {
		return p.Scope().Lookup(name) != nil, true
	}
	t, ok := p.Scope().Lookup(receiver).(*types.TypeName)
	if !ok || invalid(t.Type()) {
		return false, false
	}
	member, index, _ := types.LookupFieldOrMethod(t.Type(), true, p, name)
	return member != nil, index == nil && embedsKnown(t.Type(), 100)
}

// staysPromoted reports whether, after the upgrade, the member of first is the
// one that owner declares.
func (r *memberFinder) staysPromoted(first *types.TypeName, member types.Object, owner *types.TypeName) bool {
	if owner == nil {
		return false
	}
	renamed := func(t *types.TypeName) string {
		p := t.Pkg().Path()
		if r.inLibrary(t) {
			p = r.target.Module + strings.TrimPrefix(p, r.as)
		}
		return p + "." + t.Name()
	}
	p, err := r.after.Import(r.target.Module + strings.TrimPrefix(first.Pkg().Path(), r.as))
	if err != nil {
		return false
	}
	t, ok := p.Scope().Lookup(first.Name()).(*types.TypeName)
	if !ok || invalid(t.Type()) {
		return false
	}
	r.afterMu.Lock() // the checker completes types on demand
	defer r.afterMu.Unlock()
	was, wasIndex, wasIndirect := types.LookupFieldOrMethod(first.Type(), true, first.Pkg(), member.Name())
	now, index, indirect := types.LookupFieldOrMethod(t.Type(), true, p, member.Name())
	if was == nil || now == nil || len(index) != len(wasIndex) || indirect != wasIndirect {
		return false
	}
	holders, ok := holdersOf(t.Type(), now, index)
	return ok && holders[len(holders)-1] != nil && renamedIs(holders[len(holders)-1], renamed(owner))
}

func renamedIs(t *types.TypeName, name string) bool {
	return t.Pkg() != nil && t.Pkg().Path()+"."+t.Name() == name
}

func deref(t types.Type) types.Type {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

// named returns the declared type that t is or points to, or nil.
func named(t types.Type) *types.TypeName {
	if n, ok := types.Unalias(deref(t)).(*types.Named); ok {
		return n.Origin().Obj()
	}
	return nil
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
