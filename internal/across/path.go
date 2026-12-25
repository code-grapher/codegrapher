package across

import (
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// PathLimits bounds a path search.
type PathLimits struct{ Hops, Nodes, Edges int }

// PathSearch is the outcome of a path search.
type PathSearch struct {
	// Steps lead from the start to the target; each but the first has the call
	// that led to it. Empty when there is no path.
	Steps        []PathStep
	VisitedNodes int
	VisitedEdges int
	Truncated    bool
}

// PathStep is a symbol on a path, and the call from the step before.
type PathStep struct {
	Located
	Call model.Edge
}

// Reachable returns the repositories whose code this one can call, directly or
// not, or with users set those that can call this one. Their indexes are open.
func (s *Set) Reachable(users bool) []*Repo {
	var out []*Repo
	seen := map[*Repo]bool{s.here: true}
	for queue := []*Repo{s.here}; len(queue) > 0; queue = queue[1:] {
		var next []*Repo
		if users {
			for _, r := range s.neighbors {
				if s.mayUse(r, map[*Repo]bool{queue[0]: true}) {
					next = append(next, r)
				}
			}
		} else {
			for _, m := range queue[0].modules {
				for _, req := range m.file.Requires {
					if l, _, ok := s.importOf(req.Path, m); ok {
						next = append(next, l.used.repo)
					}
				}
			}
		}
		for _, r := range next {
			if !seen[r] {
				seen[r] = true
				queue = append(queue, r)
				if r.open() {
					out = append(out, r)
				}
			}
		}
	}
	return out
}

// Stores returns the open stores of r.
func (r *Repo) Stores() []*store.Store { return r.stores }

// Holds reports whether n is a node that r can answer with.
func (r *Repo) Holds(n model.Node) bool {
	_, ok := r.ref(n)
	return ok && r.failure == nil
}

// Path finds a shortest chain of calls from start to target.
func (s *Set) Path(start, target Located, limits PathLimits) (PathSearch, error) {
	type place struct {
		store *store.Store
		id    string
	}
	type visit struct {
		step     PathStep
		previous *visit
		hops     int
	}
	at := func(l Located) place { return place{l.Store, l.Node.ID} }
	found := PathSearch{VisitedNodes: 1}
	seen := map[place]bool{at(start): true}
	queue := []*visit{{step: PathStep{Located: start}}}
	for ; len(queue) > 0; queue = queue[1:] {
		current := queue[0]
		here := current.step.Located
		if at(here) == at(target) {
			for v := current; v != nil; v = v.previous {
				found.Steps = append([]PathStep{v.step}, found.Steps...)
			}
			s.settle()
			return found, nil
		}
		if here.Repo.failure != nil {
			continue
		}
		edges, err := here.Store.GetOutgoingEdges(here.Node.ID, []model.EdgeKind{model.EdgeCalls}, "")
		if err != nil {
			if here.Repo == s.here {
				return found, err
			}
			here.Repo.failWith(err)
			continue
		}
		ids := make([]string, len(edges))
		for i, e := range edges {
			ids[i] = e.Target
		}
		nodes, err := here.Store.GetNodesByIDs(ids)
		if err != nil {
			if here.Repo == s.here {
				return found, err
			}
			here.Repo.failWith(err)
			continue
		}
		var next []PathStep
		for _, e := range edges {
			if n, ok := nodes[e.Target]; ok && here.Repo.Holds(n) {
				next = append(next, PathStep{Located{Repo: here.Repo, Store: here.Store, Node: n}, e})
			}
		}
		for _, used := range s.Used(here.Repo, here.Store, []model.Node{here.Node}) {
			if used.Kind == model.EdgeCalls {
				next = append(next, PathStep{used, model.Edge{Kind: used.Kind, Line: used.Line, Provenance: "import"}})
			}
		}
		for _, step := range next {
			if seen[at(step.Located)] {
				continue
			}
			if current.hops >= limits.Hops || found.VisitedNodes >= limits.Nodes || found.VisitedEdges >= limits.Edges {
				found.Truncated = true
				break
			}
			found.VisitedEdges++
			found.VisitedNodes++
			seen[at(step.Located)] = true
			queue = append(queue, &visit{step, current, current.hops + 1})
		}
	}
	s.settle()
	return found, s.Err()
}

// Shareable reports whether other modules can use one of the nodes of the
// repository of root. It reads no other repository.
func Shareable(root string, stores []*store.Store, nodes []model.Node) bool {
	here := &Repo{Root: root, stores: stores}
	if len(nodes) == 0 || !here.loadState() {
		return false
	}
	for _, n := range nodes {
		if sym, m := here.symbolOf(n); m != nil && importable(sym.pkg) && here.packageClause(n.FilePath) != "main" {
			return true
		}
	}
	return false
}

// DeclaredElsewhere returns the repository that declares a name which this one
// uses from another module.
func (s *Set) DeclaredElsewhere(name string) (root string, ok bool) {
	for _, st := range s.here.stores {
		refs, err := st.ExternalRefsByName([]string{name})
		if err != nil {
			return "", false
		}
		var ids []string
		for _, ref := range refs {
			ids = append(ids, ref.FromNodeID)
		}
		nodes, err := st.GetNodesByIDs(ids)
		if err != nil {
			return "", false
		}
		for _, ref := range refs {
			n, ok := nodes[ref.FromNodeID]
			if !ok || ref.Receiver == model.UnknownReceiver {
				continue
			}
			user := s.here.owner(dirOf(n.FilePath))
			if user == nil {
				continue
			}
			l, pkg, ok := s.importOf(ref.Package, user)
			if !ok || l.used.repo == s.here || !l.used.repo.open() {
				continue
			}
			ref.Package = pkg
			if _, ok := l.used.repo.declaration(ref); ok {
				return l.used.repo.Root, true
			}
		}
	}
	return "", false
}
