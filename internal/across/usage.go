package across

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/query"
)

// Usage says who uses the exported declarations of this repository, in the
// clones around it.
type Usage struct {
	// Asked is how many repositories require a module of this one and could be
	// read. "No use found" rests on them.
	Asked int
	Names []NameUsage // every declaration asked about, the most used first
	// UnstatedFields counts the declarations that use fields of a type that
	// their file does not state: they can belong to any name.
	UnstatedFields int
}

// NameUsage is an exported declaration and its users in other repositories.
type NameUsage struct {
	Declaration query.SymbolRef
	Package     string // import path
	Receiver    string
	Users       []query.SymbolRef // each at its own declaration
}

// Usage finds the users of the exported declarations that want accepts.
func (s *Set) Usage(want func(pkg, receiver, name string) bool) (*Usage, error) {
	declared := map[symbol]Located{}
	kinds := []model.NodeKind{model.KindFunction, model.KindMethod, model.KindStruct, model.KindInterface,
		model.KindTypeAlias, model.KindVariable, model.KindConstant}
	for _, st := range s.here.stores {
		for _, kind := range kinds {
			err := st.IterateNodesByKind(kind, func(n model.Node) error {
				sym, m := s.here.symbolOf(n)
				if m == nil || !importable(sym.pkg) || !want(sym.pkg, sym.receiver, sym.name) || s.here.packageClause(n.FilePath) == "main" {
					return nil
				}
				if best, ok := declared[sym]; !ok || n.FilePath < best.Node.FilePath {
					declared[sym] = Located{Repo: s.here, Store: st, Node: n}
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	names := []string{model.UnknownReceiver}
	methods := map[string]bool{}
	types := false
	for sym, decl := range declared {
		names = append(names, sym.name)
		if sym.receiver != "" {
			methods[sym.name], s.methods = true, true
		}
		types = types || decl.Node.Kind == model.KindStruct || decl.Node.Kind == model.KindTypeAlias
	}
	slices.Sort(names)
	names = slices.Compact(names)

	s.users = true
	users := map[symbol][]query.SymbolRef{}
	asked := map[*Repo]bool{}
	unstated := map[unlinkedCall]bool{}
	for _, r := range s.neighbors {
		if !s.mayUse(r, map[*Repo]bool{s.here: true}) || !r.open() {
			continue
		}
		asked[r] = true
		for _, user := range r.modules {
			for _, req := range user.file.Requires {
				if l, _, ok := s.importOf(req.Path, user); ok && l.used.repo == s.here && s.asks(r, user) {
					s.links[l] = true
				}
			}
		}
		var found []Located
		var targets []symbol
		found = s.usersIn(r, names, true, func(ref model.ExternalReference, l link) (Located, bool) {
			if l.used.repo != s.here {
				return Located{}, false
			}
			sym := symbol{ref.Package, ref.Receiver, ref.Name}
			if t, ok := declared[sym]; ok && s.here.declares(t.Node, ref) {
				targets = append(targets, sym)
				return t, true
			}
			switch {
			case ref.Kind == model.EdgeFields && ref.Name == model.UnknownReceiver:
				if types {
					unstated[unlinkedCall{r, ref.FromNodeID, ""}] = true
				}
			case methods[ref.Name] && mayMean(ref, l.used):
				s.unlinked[unlinkedCall{r, ref.FromNodeID, ref.Name}] = true
			}
			return Located{}, false
		})
		if r.failure != nil {
			continue
		}
		for i, user := range found {
			if ref, ok := r.ref(user.Node); ok {
				if ref.Kind == model.KindFile {
					ref.StartLine = user.Line
				}
				users[targets[i]] = append(users[targets[i]], ref)
			}
		}
	}
	s.settle()
	failed := map[string]bool{}
	for r := range asked {
		if r.failure != nil {
			failed[r.Name] = true
			delete(asked, r)
		}
	}
	out := &Usage{Asked: len(asked)}
	for call := range unstated {
		if call.repo.failure == nil {
			out.UnstatedFields++
		}
	}
	for _, sym := range slices.SortedFunc(maps.Keys(declared), func(a, b symbol) int {
		return cmp.Or(strings.Compare(a.pkg, b.pkg), strings.Compare(a.receiver, b.receiver), strings.Compare(a.name, b.name))
	}) {
		decl, _ := s.here.ref(declared[sym].Node)
		n := NameUsage{Declaration: decl, Package: sym.pkg, Receiver: sym.receiver}
		seen := map[query.SymbolRef]bool{}
		for _, u := range users[sym] {
			if !failed[u.Repo] && !seen[u] {
				seen[u] = true
				n.Users = append(n.Users, u)
			}
		}
		n.Users, _ = query.Bound(n.Users, 0)
		out.Names = append(out.Names, n)
	}
	slices.SortStableFunc(out.Names, func(a, b NameUsage) int { return cmp.Compare(len(b.Users), len(a.Users)) })
	return out, s.Err()
}

// Repositories is how many repositories have a user.
func (n NameUsage) Repositories() int {
	repos := map[string]bool{}
	for _, u := range n.Users {
		repos[u.Repo] = true
	}
	return len(repos)
}
