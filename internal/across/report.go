package across

import (
	"cmp"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/query"
)

// Report says which repositories an answer rests on, and in which state.
type Report struct {
	Repositories []RepoReport `json:"repositories"`
	Skipped      []Skipped    `json:"skipped,omitempty"`
	// UnlinkedCalls counts method calls that may belong to the answer, but
	// whose receiver type would have to be inferred across repositories.
	UnlinkedCalls int `json:"unlinkedCalls,omitempty"`
}

// RepoReport is one repository that contributed to an answer.
type RepoReport struct {
	Name    string `json:"name"` // "" for this repository
	Path    string `json:"path"`
	Results int    `json:"results"`
	// Commit is the one that was indexed, "" when unknown.
	Commit             string        `json:"commit,omitempty"`
	UncommittedChanges bool          `json:"uncommittedChanges,omitempty"`
	Requires           []Requirement `json:"requires,omitempty"`
	// Stale says why the index is older than the files, "" when it is not.
	Stale       string   `json:"stale,omitempty"`
	OtherClones []string `json:"otherClones,omitempty"`
}

// Report describes the repositories that hold refs, and those that could not be
// asked. Requirements are listed with the neighbour they concern.
func (s *Set) Report(refs []query.SymbolRef) *Report {
	count := map[string]int{}
	for _, r := range refs {
		count[r.Repo]++
	}
	used := []*Repo{s.here}
	for _, r := range s.neighbors {
		if r.failure == nil && r.opened && count[r.Name] > 0 {
			used = append(used, r)
		}
	}
	slices.SortStableFunc(used[1:], func(a, b *Repo) int { return strings.Compare(a.Name, b.Name) })

	out := &Report{Repositories: make([]RepoReport, len(used)), UnlinkedCalls: 0}
	for call := range s.unlinked {
		if call.repo.failure == nil {
			out.UnlinkedCalls++
		}
	}
	inParallel(len(used), func(i int) {
		r := used[i]
		rep := RepoReport{Name: r.Name, Path: r.Root, Results: count[r.Name], Commit: r.commit, UncommittedChanges: r.dirty, Stale: r.staleness()}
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
		for _, m := range r.modules {
			if s.owners[m.path] == m {
				rep.OtherClones = append(rep.OtherClones, s.others[m.path]...)
			}
		}
		slices.Sort(rep.OtherClones)
		rep.OtherClones = slices.Compact(rep.OtherClones)
		out.Repositories[i] = rep
	})
	for _, r := range s.neighbors {
		if r.failure != nil {
			out.Skipped = append(out.Skipped, *r.failure)
		}
	}
	for m := range s.missing {
		out.Skipped = append(out.Skipped, m)
	}
	slices.SortFunc(out.Skipped, func(a, b Skipped) int { return strings.Compare(a.Path, b.Path) })
	return out
}
