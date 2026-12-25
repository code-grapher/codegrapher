package across

import (
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/query"
	"github.com/specscore/codegrapher/store"
)

// Set is this repository and the clones around it.
type Set struct {
	here      *Repo
	neighbors []*Repo
	owners    map[string]*mod   // module path → the clone used for it
	others    map[string][]*mod // module path → those of clones that are not used for it
	relevant  map[*mod]bool     // the others that could hold a part of the answer
	byFolder  map[string]*mod   // folder → the module whose go.mod it holds
	missing   map[Skipped]bool  // folders that a go.mod names, but no clone holds

	packages map[folder]bool // see holds
	links    map[link]bool
	results  map[*Repo]int
	unlinked map[unlinkedCall]bool
	methods  bool // method calls were looked for, and some may be missing
	users    bool // the answer is about users: Report names all that were asked
}

// link says that an answer used a declaration of used in user, which imports it
// by the module path as.
type link struct {
	user, used *mod
	as         string
}

// folder is one below a module's own.
type folder struct {
	mod *mod
	dir string
}

// unlinkedCall is a method call that may be a result, but whose receiver type
// would have to be inferred.
type unlinkedCall struct {
	repo *Repo
	from string
	name string
}

// Located is a node of one repository of a Set.
type Located struct {
	Repo  *Repo
	Store *store.Store
	Node  model.Node
	// Line and Kind describe the reference that led to the node.
	Line int
	Kind model.EdgeKind
}

// Open finds the clones around the repository of idx. Their indexes are opened
// when a question needs them. stores are the ones of idx to answer from.
func Open(idx *indexer.Indexer, stores []*store.Store) (*Set, error) {
	here := &Repo{Root: idx.Root(), indexed: true, stores: stores}
	if !here.loadState() {
		return nil, &Error{*here.failure, here.cause}
	}
	s := &Set{
		here: here, neighbors: findNeighbors(here.Root),
		owners: map[string]*mod{}, others: map[string][]*mod{}, relevant: map[*mod]bool{},
		byFolder: map[string]*mod{}, missing: map[Skipped]bool{},
		packages: map[folder]bool{}, links: map[link]bool{}, results: map[*Repo]int{}, unlinked: map[unlinkedCall]bool{},
	}
	for _, m := range here.bounds {
		if m != nil {
			here.modules = append(here.modules, m)
			s.owners[m.path] = m
			s.addFolder(m)
		}
	}
	taken := map[string]bool{"": true}
	// A clone without an index only counts when no other clone has one.
	for _, indexed := range []bool{true, false} {
		for _, r := range s.neighbors {
			if r.indexed != indexed {
				continue
			}
			for _, m := range r.modules {
				s.addFolder(m)
				switch used := s.owners[m.path]; {
				case used == nil:
					s.owners[m.path] = m
				case used.repo != here && used.repo != r && !inside(used.repo.Root, r.Root) && !inside(r.Root, used.repo.Root):
					s.others[m.path] = append(s.others[m.path], m)
				}
			}
		}
	}
	owns := func(r *Repo) bool {
		return slices.ContainsFunc(r.modules, func(m *mod) bool { return s.owners[m.path] == m })
	}
	byUse := slices.Clone(s.neighbors)
	slices.SortStableFunc(byUse, func(a, b *Repo) int {
		switch {
		case owns(a) == owns(b):
			return 0
		case owns(a):
			return -1
		}
		return 1
	})
	for _, r := range byUse {
		// Two clones can share a folder name; say more of the path then.
		if name := r.Name; taken[name] {
			r.Name = path.Join(path.Base(path.Dir(r.Root)), name)
			for taken[r.Name] {
				r.Name += "'"
			}
		}
		taken[r.Name] = true
	}
	return s, nil
}

func (s *Set) addFolder(m *mod) {
	if dir := realPath(filepath.Join(m.repo.Root, filepath.FromSlash(m.dir))); s.byFolder[dir] == nil {
		s.byFolder[dir] = m
	}
}

// Error reports that this repository's own index cannot be used.
type Error struct {
	Skipped
	Err error
}

func (e *Error) Error() string { return e.Reason + ": " + e.Path + "; run " + e.Fix }

// Unwrap returns what failed; it decides the exit code of a command.
func (e *Error) Unwrap() error { return store.AsCorrupt(e.Err) }

// Close closes the indexes of the neighbours; the caller owns those of here.
func (s *Set) Close() {
	for _, r := range s.neighbors {
		r.close()
	}
}

// Here returns the repository the question is asked in.
func (s *Set) Here() *Repo { return s.here }

// importOf returns the link that an import in module from makes, and the path by
// which the module it leads to knows the package.
func (s *Set) importOf(importPath string, from *mod) (l link, pkg string, ok bool) {
	importer := gomod.Importer[*mod]{Module: from, Path: from.path, Replaces: from.replaces}
	find := func(p string) ([]*mod, string) {
		return importer.Owners(p, s.owner, func(r gomod.Replace) []*mod { return s.replacement(from, r) })
	}
	// The module that go.mod requires goes first if it has the package. If not,
	// go.mod may lack a requirement, for example because of a go.work.
	var owners []*mod
	held := from.file.Holder(importPath)
	as := held
	if held != "" {
		owners, as = find(held)
	}
	if len(owners) == 0 || as != held || !s.holds(owners[0], strings.TrimPrefix(importPath[len(held):], "/")) {
		owners, as = find(importPath)
	}
	if len(owners) == 0 {
		return link{}, "", false
	}
	return link{from, owners[0], as}, path.Join(owners[0].path, strings.TrimPrefix(importPath, as)), true
}

// holds reports whether the clone of m has a package in dir, a slash path below
// the module's folder.
func (s *Set) holds(m *mod, dir string) bool {
	at := folder{m, dir}
	has, ok := s.packages[at]
	if !ok {
		has = hasPackage(filepath.Join(m.repo.Root, filepath.FromSlash(m.dir)), dir)
		s.packages[at] = has
	}
	return has
}

// owner returns the module used for a module path, if a clone holds it.
func (s *Set) owner(modulePath string) []*mod {
	if m := s.owners[modulePath]; m != nil {
		return []*mod{m}
	}
	return nil
}

// replacement returns the module that directive r of from puts in place.
func (s *Set) replacement(from *mod, r gomod.Replace) []*mod {
	dir := r.Folder(filepath.Join(from.repo.Root, filepath.FromSlash(from.dir)))
	if dir == "" {
		return s.owner(r.NewPath)
	}
	if m := s.byFolder[realPath(dir)]; m != nil {
		return []*mod{m}
	}
	if from.repo == s.here && printable(dir) {
		s.missing[Skipped{Path: dir, Reason: "go.mod replaces " + r.OldPath + " with it, but no clone was found there",
			Fix: "clone it, or add its folder to " + EnvRepos}] = true
	}
	return nil
}

// Users returns what the other repositories hold that calls or references one
// of the targets, nearest repository first. Methods whose receiver type would
// have to be inferred are counted instead.
func (s *Set) Users(targets []Located) []Located {
	bySymbol := map[symbol][]Located{}
	var names []string
	declaring := map[*Repo]bool{}
	methods := map[string]map[*Repo]bool{} // method name → repositories of the targets
	for _, t := range targets {
		sym, m := t.Repo.symbolOf(t.Node)
		if m == nil {
			continue
		}
		bySymbol[sym] = append(bySymbol[sym], t)
		names = append(names, sym.name)
		declaring[t.Repo] = true
		if sym.receiver != "" {
			if methods[sym.name] == nil {
				methods[sym.name] = map[*Repo]bool{}
			}
			methods[sym.name][t.Repo] = true
		}
	}
	if len(bySymbol) == 0 {
		return nil
	}
	var out []Located
	for _, r := range append([]*Repo{s.here}, s.neighbors...) {
		if !s.mayUse(r, declaring) || !r.open() {
			continue
		}
		s.methods = s.methods || len(methods) > 0
		out = append(out, s.usersIn(r, names, false, func(ref model.ExternalReference, l link) (Located, bool) {
			for _, t := range bySymbol[symbol{ref.Package, ref.Receiver, ref.Name}] {
				if t.Repo == l.used.repo && t.Repo.declares(t.Node, ref) {
					return t, true
				}
			}
			if methods[ref.Name][l.used.repo] && mayMean(ref, l.used) {
				s.unlinked[unlinkedCall{r, ref.FromNodeID, ref.Name}] = true
			}
			return Located{}, false
		})...)
	}
	return out
}

// mayMean reports whether ref, which denotes no known declaration of used, can
// still call a method of it: when the receiver type is not stated, or gets the
// method from an embedded type.
func mayMean(ref model.ExternalReference, used *mod) bool {
	if ref.Receiver == "" || ref.Receiver == model.UnknownReceiver {
		return ref.Receiver != ""
	}
	_, declared := used.repo.declaration(ref)
	return !declared
}

// asks reports whether the answer takes module m of r from r. Another clone may
// be used for it instead.
func (s *Set) asks(r *Repo, m *mod) bool {
	owner := s.owners[m.path]
	return owner == nil || owner.repo == r
}

// mayUse reports whether a go.mod of r requires a module of the repositories.
// It notes the modules of r that do, but for which another clone is used.
func (s *Set) mayUse(r *Repo, repos map[*Repo]bool) bool {
	may := false
	for _, user := range r.modules {
		if !slices.ContainsFunc(user.file.Requires, func(req gomod.Require) bool {
			l, _, ok := s.importOf(req.Path, user)
			return ok && l.used.repo != r && repos[l.used.repo]
		}) {
			continue
		}
		if s.asks(r, user) {
			may = true
		} else {
			s.relevant[user] = true
		}
	}
	return may
}

// usersIn returns the nodes of r whose references by one of the names match
// accepts. It gets the reference with the package path that its target goes by.
// Uses that the graph of one index does not record count only with mentions.
func (s *Set) usersIn(r *Repo, names []string, mentions bool, match func(model.ExternalReference, link) (Located, bool)) []Located {
	var out []Located
	for _, st := range r.stores {
		refs, err := st.ExternalRefsByName(names)
		if err != nil {
			r.failWith(err)
			return nil
		}
		ids := make([]string, len(refs))
		for i, ref := range refs {
			ids[i] = ref.FromNodeID
		}
		nodes, err := st.GetNodesByIDs(ids)
		if err != nil {
			r.failWith(err)
			return nil
		}
		for _, ref := range refs {
			n, ok := nodes[ref.FromNodeID]
			if !ok || !mentions && !inGraph(ref) {
				continue
			}
			user := r.owner(dirOf(n.FilePath))
			if _, valid := r.ref(n); !valid || user == nil || !s.asks(r, user) {
				continue
			}
			l, pkg, ok := s.importOf(ref.Package, user)
			if !ok || l.used.repo == r {
				continue
			}
			ref.Package = pkg
			target, ok := match(ref, l)
			if !ok {
				continue
			}
			s.links[l] = true
			out = append(out, Located{Repo: r, Store: st, Node: n, Line: ref.Line, Kind: edgeKind(ref.Kind, target.Node)})
		}
	}
	return out
}

// inGraph reports whether an index records such a use of its own declarations.
func inGraph(ref model.ExternalReference) bool {
	return ref.Kind != model.EdgeUses && ref.Kind != model.EdgeFields
}

// edgeKind is the kind the graph gives a reference to target: converting to a
// struct type looks like a call until the target is known.
func edgeKind(kind model.EdgeKind, target model.Node) model.EdgeKind {
	if kind == model.EdgeCalls && target.Kind == model.KindStruct {
		return model.EdgeInstantiates
	}
	return kind
}

// mayCallMethods reports whether n could call methods of other repositories. Any
// kind of symbol can: a variable may hold function literals. It does when its
// source cannot be read.
func (r *Repo) mayCallMethods(n model.Node) bool {
	if n.Language != model.LangGo || n.Kind == model.KindFile { // a file's calls belong to its symbols
		return false
	}
	src := readRegularFile(r.Root, n.FilePath)
	return src == nil || extract.GoMayCallMethods(src, n.StartLine, n.EndLine)
}

// Used returns the declarations of other repositories that the given nodes of r
// call or reference.
func (s *Set) Used(r *Repo, st *store.Store, nodes []model.Node) []Located {
	ids := make([]string, len(nodes))
	files := map[string]string{}
	for i, n := range nodes {
		ids[i], files[n.ID] = n.ID, n.FilePath
		s.methods = s.methods || r.mayCallMethods(n)
	}
	refs, err := st.ExternalRefsFrom(ids)
	if err != nil {
		r.failWith(err)
		return nil
	}
	var out []Located
	for _, ref := range refs {
		user := r.owner(dirOf(files[ref.FromNodeID]))
		if user == nil || !inGraph(ref) {
			continue
		}
		l, pkg, ok := s.importOf(ref.Package, user)
		if !ok || l.used.repo == r {
			continue
		}
		if s.owners[l.used.path] == l.used {
			for _, m := range s.others[l.used.path] {
				s.relevant[m] = true
			}
		}
		if !l.used.repo.open() {
			continue
		}
		ref.Package = pkg
		target, ok := Located{}, false
		if ref.Receiver != model.UnknownReceiver {
			target, ok = l.used.repo.declaration(ref)
		}
		if !ok {
			if ref.Receiver != "" && l.used.repo.failure == nil {
				// Not stated, or declared by an embedded type, perhaps of a third module.
				s.unlinked[unlinkedCall{r, ref.FromNodeID, ref.Name}] = true
				s.methods = true
			}
			continue
		}
		s.links[l] = true
		target.Line, target.Kind = ref.Line, edgeKind(ref.Kind, target.Node)
		out = append(out, target)
	}
	return out
}

// declaration finds what ref denotes in r. Files with build constraints can
// declare it more than once; the first path wins, as inside one index.
func (r *Repo) declaration(ref model.ExternalReference) (best Located, ok bool) {
	want := symbol{ref.Package, ref.Receiver, ref.Name}
	for _, st := range r.stores {
		nodes, err := st.GetNodesByName(ref.Name)
		if err != nil {
			r.failWith(err)
			return Located{}, false
		}
		for _, n := range nodes {
			if _, valid := r.ref(n); !valid {
				continue
			}
			if sym, m := r.symbolOf(n); m == nil || sym != want || !r.declares(n, ref) {
				continue
			}
			if !ok || n.FilePath < best.Node.FilePath {
				best, ok = Located{Repo: r, Store: st, Node: n}, true
			}
		}
	}
	return best, ok
}

// callerKinds are the kinds of use that callers and callees report.
func callerKind(kind model.EdgeKind) bool {
	return kind == model.EdgeCalls || kind == model.EdgeReferences || kind == model.EdgeImports
}

// Callers returns the results of callers in the other repositories.
func (s *Set) Callers(targets []Located) []query.SymbolRef {
	return s.refs(s.Users(targets))
}

// Callees returns the results of callees in the other repositories.
func (s *Set) Callees(from []Located) []query.SymbolRef {
	var out []Located
	for _, t := range from {
		out = append(out, s.Used(t.Repo, t.Store, []model.Node{t.Node})...)
	}
	return s.refs(out)
}

// settle drops the neighbours whose index a writer changed in the meantime:
// their part of the answer may mix two states.
func (s *Set) settle() {
	for _, r := range s.neighbors {
		if r.opened && r.failure == nil {
			if r.beingWritten() {
				r.busy()
			} else {
				r.complete()
			}
		}
	}
}

// Err reports a failure to read this repository's own index.
func (s *Set) Err() error {
	if s.here.failure != nil {
		return &Error{*s.here.failure, s.here.cause}
	}
	return nil
}

func (s *Set) refs(located []Located) []query.SymbolRef {
	s.settle()
	seen := map[query.SymbolRef]bool{}
	var out []query.SymbolRef
	for _, l := range located {
		ref, ok := l.Repo.ref(l.Node)
		if !ok || seen[ref] || !callerKind(l.Kind) || l.Repo.failure != nil {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	return out
}

// Impact returns everything that depends on the targets, in this repository and
// the others, up to depth steps away.
func (s *Set) Impact(targets []Located, depth int) (*query.ImpactResult, error) {
	type place struct {
		repo  *Repo
		store *store.Store
	}
	radius := map[place]*query.ImpactRadius{}
	frontier := map[place][]string{}
	var places []place // in the order they were reached, for a stable walk
	reach := func(l Located) bool {
		p := place{l.Repo, l.Store}
		if radius[p] == nil {
			radius[p] = query.NewImpactRadius(l.Store)
			places = append(places, p)
		}
		if _, known := radius[p].Nodes[l.Node.ID]; known {
			return false
		}
		radius[p].Nodes[l.Node.ID] = l.Node
		frontier[p] = append(frontier[p], l.Node.ID)
		return true
	}
	for _, t := range targets {
		reach(t)
	}
	depth = query.ImpactDepth(depth)
	out := &query.ImpactResult{Depth: depth}
	var direct []Located
	for step := range depth {
		current := frontier
		frontier = map[place][]string{}
		var reached []Located
		for _, p := range slices.Clone(places) {
			if len(current[p]) == 0 || p.repo.failure != nil {
				continue
			}
			expanded, next, err := radius[p].Step(current[p])
			if err != nil {
				if p.repo == s.here {
					return nil, err
				}
				p.repo.failWith(err)
				continue
			}
			frontier[p] = append(frontier[p], next...)
			for _, id := range next {
				if step == 0 {
					direct = append(direct, Located{Repo: p.repo, Node: radius[p].Nodes[id]})
				}
			}
			for _, id := range expanded {
				reached = append(reached, Located{Repo: p.repo, Store: p.store, Node: radius[p].Nodes[id]})
			}
		}
		for _, user := range s.Users(reached) {
			if reach(user) {
				out.EdgeCount++
				if step == 0 {
					direct = append(direct, user)
				}
			}
		}
	}
	s.settle()
	collect := func(located []Located) []query.SymbolRef {
		seen := map[query.SymbolRef]bool{}
		refs := []query.SymbolRef{}
		for _, l := range located {
			if ref, ok := l.Repo.ref(l.Node); ok && !seen[ref] && l.Repo.failure == nil {
				seen[ref] = true
				refs = append(refs, ref)
			}
		}
		refs, _ = query.Bound(refs, 0)
		return refs
	}
	var all []Located
	for _, p := range places {
		if p.repo.failure != nil {
			continue
		}
		out.NodeCount += len(radius[p].Nodes)
		out.EdgeCount += len(radius[p].Edges)
		for n := range maps.Values(radius[p].Nodes) {
			all = append(all, Located{Repo: p.repo, Node: n})
		}
	}
	out.Affected, out.DirectRefs = collect(all), collect(direct)
	out.Direct = len(out.DirectRefs)
	_, out.Totals = query.Bound(out.Affected, 0)
	return out, nil
}
