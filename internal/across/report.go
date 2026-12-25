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
	// NotAsked lists clones left out for another clone of the same module.
	NotAsked []NotAsked `json:"notAsked,omitempty"`
	// UnlinkedCalls is how many method calls at least may belong to the answer,
	// but are not in it because the calling file does not state their receiver
	// type. There can be more: a field or variable of another file does not tell
	// where its type comes from. It is nil when the answer cannot lack such calls.
	UnlinkedCalls *int `json:"unlinkedCallsAtLeast,omitempty"`
}

// NotAsked names the clones of a module that could hold more of the answer, but
// for which another clone was used.
type NotAsked struct {
	Module string   `json:"module"`
	Used   string   `json:"used"`
	Clones []string `json:"clones"`
}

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
// those asked through an old index, those not asked and those that could not be. Requirements are listed with the neighbour they concern.
func (s *Set) Report(refs []query.SymbolRef) *Report {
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
		if r == s.here || count[r.Name] > 0 || stale[i] != "" {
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
	for _, r := range s.neighbors {
		if r.failure != nil {
			out.Skipped = append(out.Skipped, *r.failure)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(s.others)) {
		var clones []string
		for _, m := range s.others[p] {
			if s.relevant[m] {
				clones = append(clones, m.repo.Root)
			}
		}
		if len(clones) > 0 {
			slices.Sort(clones)
			out.NotAsked = append(out.NotAsked, NotAsked{Module: p, Used: s.owners[p].repo.Root, Clones: slices.Compact(clones)})
		}
	}
	for m := range s.missing {
		out.Skipped = append(out.Skipped, m)
	}
	slices.SortFunc(out.Skipped, func(a, b Skipped) int { return strings.Compare(a.Path, b.Path) })
	return out
}
