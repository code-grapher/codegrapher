package query

import (
	"cmp"
	"path"
	"slices"
	"strings"
)

// Totals says how much of an answer is shown.
type Totals struct {
	Total     int  `json:"total"`     // results that exist
	Tests     int  `json:"tests"`     // of those, results in test code
	Truncated bool `json:"truncated"` // fewer than Total are shown
}

func isTestRef(r SymbolRef) bool {
	// Specifications live in spec/ but do not test anything.
	return path.Ext(r.FilePath) != ".md" && IsTestCode(r.FilePath)
}

// Bound puts production code before tests, orders both by repository and
// position, and cuts refs to limit (0 keeps all). The order does not depend on how the index was
// built, so repeated questions get the same answer.
func Bound(refs []SymbolRef, limit int) ([]SymbolRef, Totals) {
	t := Totals{Total: len(refs)}
	for _, r := range refs {
		if isTestRef(r) {
			t.Tests++
		}
	}
	slices.SortStableFunc(refs, func(a, b SymbolRef) int {
		if ta, tb := isTestRef(a), isTestRef(b); ta != tb {
			if tb {
				return -1
			}
			return 1
		}
		return cmp.Or(
			strings.Compare(a.Repo, b.Repo), // this repository first
			strings.Compare(path.Dir(a.FilePath), path.Dir(b.FilePath)),
			strings.Compare(a.FilePath, b.FilePath),
			cmp.Compare(a.StartLine, b.StartLine),
			strings.Compare(a.Name, b.Name),
		)
	})
	if limit > 0 && len(refs) > limit {
		refs, t.Truncated = refs[:limit], true
	}
	return refs, t
}
