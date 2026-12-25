package across

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/query"
)

// Report says which repositories an answer rests on, and in which state.
type Report struct {
	Repositories []RepoReport `json:"repositories"`
	Skipped      []Skipped    `json:"skipped,omitempty"`
	// NotAsked lists clones left out for another clone of the same module, and
	// NotAskedTotal counts them all, also those that a limit left out here.
	NotAsked      []NotAsked `json:"notAsked,omitempty"`
	NotAskedTotal int        `json:"notAskedTotal,omitempty"`
	// UnlinkedCalls is how many method calls at least may belong to the answer,
	// but are not in it because the calling file does not state their receiver
	// type. There can be more: a field or variable of another file does not tell
	// where its type comes from. It is nil when the answer cannot lack such calls.
	UnlinkedCalls *int `json:"unlinkedCallsAtLeast,omitempty"`
}

// NotAsked is a clone that could hold more of the answer, but holds modules for
// which another clone was used. Modules can be shortened; ModuleCount counts all.
type NotAsked struct {
	Path        string          `json:"path"`
	Modules     []UsedElsewhere `json:"modules"`
	ModuleCount int             `json:"moduleCount"`
}

// UsedElsewhere is a module and the clone that was used for it.
type UsedElsewhere struct {
	Module string `json:"module"`
	Used   string `json:"used"`
}

// maxNamedModules is how many modules of a clone that was not asked are named.
const maxNamedModules = 3

// RepoReport is one repository that contributed to an answer, or that was asked
// through an index older than its files.
type RepoReport struct {
	Name    string `json:"name"` // "" for this repository
	Path    string `json:"path"`
	Results int    `json:"results"`
	// Commit is the one that was indexed, "" when unknown.
	Commit             string        `json:"commit,omitempty"`
	UncommittedChanges bool          `json:"uncommittedChanges,omitempty"`
	Requires           []Requirement `json:"requires,omitempty"`
	// Stale says why the index is older than the files, "" when it is not.
	Stale string `json:"stale,omitempty"`
}

// Report describes the repositories that hold refs, and all that may hold more:
// those asked through an old index, those not asked and those that could not be.
// After Usage it describes every repository asked, with or without a use.
// Requirements are listed with the neighbour they concern. At most maxClones
// clones that were not asked are named; 0 names all, with all their modules.
func (s *Set) Report(refs []query.SymbolRef, maxClones int) *Report {
	count := map[string]int{}
	for _, r := range refs {
		count[r.Repo]++
	}
	asked := []*Repo{s.here}
	for _, r := range s.neighbors {
		if r.failure == nil && r.opened {
			asked = append(asked, r)
		}
	}
	stale := make([]string, len(asked))
	inParallel(len(asked), func(i int) { stale[i] = asked[i].staleness() })
	why := map[*Repo]string{}
	var used []*Repo
	for i, r := range asked {
		if r == s.here || s.users || count[r.Name] > 0 || stale[i] != "" {
			used = append(used, r)
			why[r] = stale[i]
		}
	}
	slices.SortStableFunc(used[1:], func(a, b *Repo) int { return strings.Compare(a.Name, b.Name) })

	out := &Report{Repositories: make([]RepoReport, len(used))}
	if s.methods {
		n := 0
		for call := range s.unlinked {
			if call.repo.failure == nil {
				n++
			}
		}
		out.UnlinkedCalls = &n
	}
	inParallel(len(used), func(i int) {
		r := used[i]
		rep := RepoReport{Name: r.Name, Path: r.Root, Results: count[r.Name], Commit: r.commit, UncommittedChanges: r.dirty, Stale: why[r]}
		for l := range s.links {
			// A link between two neighbours is listed with the one that asks.
			if l.user.repo == r && r != s.here || l.used.repo == r && l.user.repo == s.here {
				if l.used.repo == s.here || slices.Contains(used, l.used.repo) {
					rep.Requires = append(rep.Requires, requirement(l))
				}
			}
		}
		slices.SortFunc(rep.Requires, func(a, b Requirement) int {
			return cmp.Or(strings.Compare(a.Module, b.Module), strings.Compare(a.By, b.By), strings.Compare(a.Version, b.Version))
		})
		rep.Requires = slices.Compact(rep.Requires)
		out.Repositories[i] = rep
	})
	if s.users && stale[0] == "" {
		out.Repositories = out.Repositories[1:] // it is not one of its users
	}
	for _, r := range s.neighbors {
		if r.failure != nil {
			out.Skipped = append(out.Skipped, *r.failure)
		}
	}
	out.NotAsked, out.NotAskedTotal = s.notAsked(maxClones)
	for m := range s.missing {
		out.Skipped = append(out.Skipped, m)
	}
	slices.SortFunc(out.Skipped, func(a, b Skipped) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// notAsked returns the clones left out for another one, and how many there are.
func (s *Set) notAsked(maxClones int) (clones []NotAsked, total int) {
	modules := map[string][]UsedElsewhere{}
	for _, p := range slices.Sorted(maps.Keys(s.others)) {
		elsewhere := UsedElsewhere{Module: p, Used: s.owners[p].repo.Root}
		for _, m := range s.others[p] {
			if root := m.repo.Root; s.relevant[m] && !slices.Contains(modules[root], elsewhere) {
				modules[root] = append(modules[root], elsewhere)
			}
		}
	}
	for _, root := range slices.Sorted(maps.Keys(modules)) {
		if maxClones > 0 && len(clones) == maxClones {
			break
		}
		c := NotAsked{Path: root, Modules: modules[root], ModuleCount: len(modules[root])}
		if maxClones > 0 {
			c.Modules = c.Modules[:min(len(c.Modules), maxNamedModules)]
		}
		clones = append(clones, c)
	}
	return clones, len(modules)
}
