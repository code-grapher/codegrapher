package across

import (
	"maps"
	"path"
	"slices"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/query"
	"github.com/specscore/codegrapher/store"
)

// Set is this repository and the clones around it.
type Set struct {
	here      *Repo
	neighbors []*Repo
	owners    map[string]*mod     // module path → the clone used for it
	others    map[string][]string // module path → clones of it that are not used

	links    map[link]bool
	results  map[*Repo]int
	unlinked map[unlinkedCall]bool
}

// link says that an answer used a declaration of used in user.
type link struct{ user, used *mod }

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
		return nil, &Error{*here.failure}
	}
	s := &Set{
		here: here, neighbors: findNeighbors(here.Root),
		owners: map[string]*mod{}, others: map[string][]string{},
		links: map[link]bool{}, results: map[*Repo]int{}, unlinked: map[unlinkedCall]bool{},
	}
	for _, m := range here.bounds {
		if m != nil {
			here.modules = append(here.modules, m)
			s.owners[m.path] = m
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
				switch used := s.owners[m.path]; {
				case used == nil:
					s.owners[m.path] = m
				case used.repo != here && used.repo != r && !inside(used.repo.Root, r.Root) && !inside(r.Root, used.repo.Root):
					s.others[m.path] = append(s.others[m.path], r.Root)
				}
			}
		}
	}
	for _, r := range s.neighbors {
		// Two clones can share a folder name; say more of the path then.
		if name := r.Name; taken[name] {
			r.Name = path.Join(path.Base(path.Dir(r.Root)), name)
			for taken[r.Name] {
				r.Name += "'"
			}
		}
		if slices.ContainsFunc(r.modules, func(m *mod) bool { return s.owners[m.path] == m }) {
			taken[r.Name] = true
		}
	}
	return s, nil
}

// Error reports that this repository's own index cannot be used.
type Error struct{ Skipped }

func (e *Error) Error() string { return e.Reason + ": " + e.Path + "; run " + e.Fix }

// Close closes the indexes of the neighbours; the caller owns those of here.
func (s *Set) Close() {
	for _, r := range s.neighbors {
		r.close()
	}
}

// Here returns the repository the question is asked in.
func (s *Set) Here() *Repo { return s.here }

// resolve returns the module an import path belongs to: the longest module path
// that is the import path or a parent of it.
func (s *Set) resolve(importPath string) *mod {
	for p := importPath; p != "." && p != "/"; p = path.Dir(p) {
		if m := s.owners[p]; m != nil {
			return m
		}
	}
	return nil
}

// Users returns what the other repositories hold that calls or references one
// of the targets, nearest repository first. Methods whose receiver type would
// have to be inferred are counted instead.
func (s *Set) Users(targets []Located) []Located {
	type wanted struct {
		target Located
		module *mod
	}
	bySymbol := map[symbol][]wanted{}
	var names []string
	usedIn := map[*mod]bool{}
	methods := map[string]map[*Repo]bool{} // method name → repositories of the targets
	for _, t := range targets {
		sym, m := t.Repo.symbolOf(t.Node)
		if m == nil {
			continue
		}
		if owner := s.resolve(sym.pkg); owner == nil || owner.repo != t.Repo {
			continue
		}
		bySymbol[sym] = append(bySymbol[sym], wanted{t, m})
		names = append(names, sym.name)
		usedIn[m] = true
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
		if !s.mayUse(r, usedIn) || !r.open() {
			continue
		}
		out = append(out, s.usersIn(r, names, func(ref model.ExternalReference) (Located, *mod, bool) {
			sym := symbol{ref.Package, ref.Receiver, ref.Name}
			for _, w := range bySymbol[sym] {
				if w.target.Repo != r && w.target.Repo.declares(w.target.Node, ref) {
					return w.target, w.module, true
				}
			}
			if s.mayMean(r, ref, methods) {
				s.unlinked[unlinkedCall{r, ref.FromNodeID, ref.Name}] = true
			}
			return Located{}, nil, false
		})...)
	}
	return out
}

// mayMean reports whether ref, a reference of r that denotes no target, can
// still call one of the methods: when its receiver type is not stated, or gets
// the method from an embedded type.
func (s *Set) mayMean(r *Repo, ref model.ExternalReference, methods map[string]map[*Repo]bool) bool {
	if ref.Receiver == "" {
		return false
	}
	m := s.resolve(ref.Package)
	if m == nil || m.repo == r || !methods[ref.Name][m.repo] {
		return false
	}
	if ref.Receiver == model.UnknownReceiver {
		return true
	}
	_, declared := m.repo.declaration(ref)
	return !declared
}

// mayUse reports whether a go.mod of r requires one of the modules.
func (s *Set) mayUse(r *Repo, modules map[*mod]bool) bool {
	for m := range modules {
		if m.repo == r {
			continue
		}
		for _, user := range r.modules {
			if _, ok := user.requires(m.path); ok && (r == s.here || s.owners[user.path] == user) {
				return true
			}
		}
	}
	return false
}

// usersIn returns the nodes of r whose references match accepts.
func (s *Set) usersIn(r *Repo, names []string, match func(model.ExternalReference) (Located, *mod, bool)) []Located {
	var out []Located
	for _, st := range r.stores {
		refs, err := st.ExternalRefsByName(names)
		if err != nil {
			r.failWith(err)
			return nil
		}
		type use struct {
			ref  model.ExternalReference
			used *mod
			kind model.EdgeKind
		}
		var uses []use
		var ids []string
		for _, ref := range refs {
			target, used, ok := match(ref)
			if !ok {
				continue
			}
			uses = append(uses, use{ref, used, edgeKind(ref.Kind, target.Node)})
			ids = append(ids, ref.FromNodeID)
		}
		nodes, err := st.GetNodesByIDs(ids)
		if err != nil {
			r.failWith(err)
			return nil
		}
		for _, u := range uses {
			n, ok := nodes[u.ref.FromNodeID]
			if !ok {
				continue
			}
			user := r.owner(dirOf(n.FilePath))
			if _, valid := r.ref(n); !valid || user == nil {
				continue
			}
			if owner := s.owners[user.path]; owner != nil && owner.repo != r {
				continue // another clone answers for this module
			}
			s.links[link{user, u.used}] = true
			out = append(out, Located{Repo: r, Store: st, Node: n, Line: u.ref.Line, Kind: u.kind})
		}
	}
	return out
}

// edgeKind is the kind the graph gives a reference to target: converting to a
// struct type looks like a call until the target is known.
func edgeKind(kind model.EdgeKind, target model.Node) model.EdgeKind {
	if kind == model.EdgeCalls && target.Kind == model.KindStruct {
		return model.EdgeInstantiates
	}
	return kind
}

// Used returns the declarations of other repositories that the given nodes of r
// call or reference.
func (s *Set) Used(r *Repo, st *store.Store, nodes []model.Node) []Located {
	ids := make([]string, len(nodes))
	files := map[string]string{}
	for i, n := range nodes {
		ids[i], files[n.ID] = n.ID, n.FilePath
	}
	refs, err := st.ExternalRefsFrom(ids)
	if err != nil {
		r.failWith(err)
		return nil
	}
	var out []Located
	for _, ref := range refs {
		used := s.resolve(ref.Package)
		if used == nil || used.repo == r || !used.repo.open() {
			continue
		}
		if ref.Receiver == model.UnknownReceiver {
			s.unlinked[unlinkedCall{r, ref.FromNodeID, ref.Name}] = true
			continue
		}
		target, ok := used.repo.declaration(ref)
		if !ok {
			if ref.Receiver != "" && used.repo.failure == nil {
				// Declared by an embedded type, perhaps of a third module.
				s.unlinked[unlinkedCall{r, ref.FromNodeID, ref.Name}] = true
			}
			continue
		}
		if user := r.owner(dirOf(files[ref.FromNodeID])); user != nil {
			s.links[link{user, used}] = true
		}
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

// settle drops the neighbours whose index a writer took over in the meantime:
// their part of the answer may mix two states.
func (s *Set) settle() {
	for _, r := range s.neighbors {
		if r.opened && r.failure == nil && r.beingWritten() {
			r.busy()
		}
	}
}

// Err reports a failure to read this repository's own index.
func (s *Set) Err() error {
	if s.here.failure != nil {
		return &Error{*s.here.failure}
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
