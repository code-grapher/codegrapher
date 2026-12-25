package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/query"
	"github.com/specscore/codegrapher/store"
)

const acrossReposFlag = "across-repos"

func addAcrossReposFlag(cmd *cobra.Command, across *bool) {
	cmd.Flags().BoolVar(across, acrossReposFlag, false,
		"Also ask the indexes of Go repositories cloned nearby (beside this one, or in $"+acrossEnv+")")
}

const acrossEnv = across.EnvRepos

// located places the symbols of an answer in this repository.
func located(set *across.Set, targets []matchedNode) []across.Located {
	out := make([]across.Located, len(targets))
	for i, t := range targets {
		out[i] = across.Located{Repo: set.Here(), Store: t.store, Node: t.node}
	}
	return out
}

// verbAcross completes the refs of callers or callees, taken without a limit,
// with those of other repositories.
func verbAcross(idx *indexer.Indexer, stores []*store.Store, symbol string, targets []matchedNode, refs []SymbolRef, limit int,
	ask func(*across.Set, []across.Located) []SymbolRef) ([]SymbolRef, query.Totals, *across.Report, string, error) {
	set, err := across.Open(idx, stores)
	if err != nil {
		return nil, query.Totals{}, nil, "", err
	}
	defer set.Close()
	refs = append(refs, ask(set, located(set, targets))...)
	note := declaredElsewhere(set, symbol, targets)
	if err := set.Err(); err != nil {
		return nil, query.Totals{}, nil, "", err
	}
	report := set.Report(refs, clonesToName(limit))
	bounded, totals := query.Bound(refs, limit)
	return bounded, totals, report, note, nil
}

// impactAcross replaces r with the impact in this and the other repositories.
func impactAcross(idx *indexer.Indexer, stores []*store.Store, r *ImpactResult, depth, clones int) error {
	set, err := across.Open(idx, stores)
	if err != nil {
		return err
	}
	defer set.Close()
	all, err := set.Impact(located(set, r.targets), depth)
	if err != nil {
		return err
	}
	r.Note = declaredElsewhere(set, r.Symbol, r.targets)
	if err := set.Err(); err != nil {
		return err
	}
	r.NodeCount, r.EdgeCount = all.NodeCount, all.EdgeCount
	r.Affected, r.Totals = all.Affected, all.Totals
	r.Direct, r.direct = all.Direct, all.DirectRefs
	r.Report = set.Report(all.Affected, clones)
	return nil
}

// declaredElsewhere says where to ask when this repository only uses symbol.
func declaredElsewhere(set *across.Set, symbol string, targets []matchedNode) string {
	if slices.ContainsFunc(targets, func(t matchedNode) bool { return t.node.Name == symbol }) {
		return ""
	}
	if root, ok := set.DeclaredElsewhere(symbol); ok {
		return fmt.Sprintf("%s is declared in %s; run this command there", symbol, root)
	}
	return ""
}

// maxNamedClones is how many of the clones that were not asked an answer names.
const maxNamedClones = 5

// clonesToName applies the --limit of a verb to them: 0 shows everything.
func clonesToName(limit int) int {
	if limit == 0 {
		return 0
	}
	return maxNamedClones
}

// writeReport writes what an answer across repositories rests on.
func writeReport(w io.Writer, r *across.Report, note string) {
	if len(r.Repositories) > 0 {
		_, _ = fmt.Fprintln(w, "Repositories:")
	}
	for _, repo := range r.Repositories {
		_, _ = fmt.Fprintf(w, "  %d %s\n", repo.Results, describeRepo(repo))
	}
	for _, s := range r.Skipped {
		_, _ = fmt.Fprintf(w, "Skipped %s: %s; fix: %s\n", s.Path, s.Reason, s.Fix)
	}
	for _, n := range r.NotAsked {
		_, _ = fmt.Fprintf(w, "Not asked: %s\n", describeNotAsked(n))
	}
	if named := len(r.NotAsked); named < r.NotAskedTotal {
		_, _ = fmt.Fprintf(w, "Not asked: %d clones in total, %d of them named; --limit 0 names all\n", r.NotAskedTotal, named)
	}
	if n := r.UnlinkedCalls; n != nil && *n > 0 {
		_, _ = fmt.Fprintf(w, "Not listed: at least %d method calls that may belong here; the calling file does not state their receiver type\n", *n)
	} else if n != nil {
		_, _ = fmt.Fprintln(w, "Not listed: method calls, if any, whose receiver type the calling file does not state")
	}
	if note != "" {
		_, _ = fmt.Fprintln(w, note)
	}
}

func describeNotAsked(n across.NotAsked) string {
	var b strings.Builder
	b.WriteString(n.Path)
	used := ""
	for _, m := range n.Modules {
		if m.Used == used {
			b.WriteString(", " + m.Module)
			continue
		}
		used = m.Used
		fmt.Fprintf(&b, "; %s is used for %s", m.Used, m.Module)
	}
	if more := n.ModuleCount - len(n.Modules); more > 0 {
		fmt.Fprintf(&b, "; and %d more modules", more)
	}
	return b.String()
}

func describeRepo(r across.RepoReport) string {
	var b strings.Builder
	if r.Name == "" {
		b.WriteString("this repository")
	} else {
		fmt.Fprintf(&b, "%s (%s)", r.Name, r.Path)
	}
	if r.Commit == "" {
		b.WriteString(", indexed at an unknown commit")
	} else {
		b.WriteString(", indexed at " + shortCommit(r.Commit))
		if r.UncommittedChanges {
			b.WriteString(" with uncommitted changes")
		}
	}
	if r.Stale != "" {
		b.WriteString(", index is older than the files: " + r.Stale)
	}
	for _, q := range r.Requires {
		by := q.By
		switch by {
		case r.Name:
			by = "it"
		case "":
			by = "this repository"
		}
		version := q.Version
		if version == "" {
			version = "no version"
		}
		fmt.Fprintf(&b, "; %s requires %s %s", by, q.Module, version)
		if q.Replace != "" {
			b.WriteString(" replaced by " + q.Replace)
		}
		switch q.Match {
		case across.MatchSame:
			b.WriteString(", the indexed one")
		case across.MatchDifferent:
			b.WriteString(", not the indexed one")
			if q.Indexed != "" {
				b.WriteString(" (" + shortCommit(q.Indexed) + ")")
			}
		default:
			b.WriteString(", unknown if the indexed one")
		}
	}
	return b.String()
}

func shortCommit(c string) string { return c[:min(len(c), 9)] }

// hintAcross names the flag when other modules can use one of the symbols.
func hintAcross(w io.Writer, idx *indexer.Indexer, stores []*store.Store, targets []matchedNode) {
	nodes := make([]model.Node, len(targets))
	for i, t := range targets {
		nodes[i] = t.node
	}
	if across.Shareable(idx.Root(), stores, nodes) {
		_, _ = fmt.Fprintf(w, "--%s also looks in the other repositories cloned here\n", acrossReposFlag)
	}
}

// findCallPathAcross looks for the path of a local search that found none in
// the repositories this one uses, and in those that use it.
func findCallPathAcross(idx *indexer.Indexer, scopes []string, local PathResult, wantSource bool, clones int) (PathResult, error) {
	stores := idx.StoresFiltered(scopes)
	set, err := across.Open(idx, stores)
	if err != nil {
		return local, err
	}
	defer set.Close()
	result := local
	find := func(symbol string, users bool) ([]across.Located, error) {
		here, err := findNodeMatches(stores, symbol)
		if err != nil || len(here) > 0 {
			return located(set, here), err
		}
		var out []across.Located
		for _, repo := range set.Reachable(users) {
			matches, err := findNodeMatches(repo.Stores(), symbol)
			if err != nil {
				repo.Fail(err)
				continue
			}
			for _, m := range matches {
				if repo.Holds(m.node) {
					out = append(out, across.Located{Repo: repo, Store: m.store, Node: m.node})
				}
			}
		}
		return out, nil
	}
	starts, err := find(local.Start, true)
	if err != nil {
		return local, err
	}
	targets, err := find(local.Target, false)
	if err != nil {
		return local, err
	}
	brief := func(nodes []across.Located) []BriefSymbol {
		out := make([]BriefSymbol, len(nodes))
		for i, n := range nodes {
			out[i] = briefNode(n.Node)
			out[i].Repo = n.Repo.Name
		}
		return out
	}
	if len(starts) == 1 && len(targets) == 1 {
		found, err := set.Path(starts[0], targets[0], across.PathLimits{Hops: local.MaxHops, Nodes: local.MaxNodes, Edges: local.MaxEdges})
		if err != nil {
			return local, err
		}
		result.StartCandidates, result.TargetCandidates = nil, nil
		result.VisitedNodes, result.VisitedEdges, result.Truncated = found.VisitedNodes, found.VisitedEdges, found.Truncated
		result.Status, result.Hint = "not_found", "No directed calls edge connects the selected symbols, in this repository or across the others."
		if found.Truncated {
			result.Hint = pathBoundsHint
		}
		if len(found.Steps) > 0 {
			result.Status, result.Hint = "ok", ""
		}
		for i, s := range found.Steps {
			step := PathStep{Symbol: brief([]across.Located{s.Located})[0]}
			if i > 0 {
				step.Edge = &PathEdge{Kind: s.Call.Kind, Line: s.Call.Line, Column: s.Call.Column, Provenance: s.Call.Provenance}
			}
			result.Steps = append(result.Steps, step)
		}
		if wantSource && result.Status == "ok" {
			if err := addSourcesAcross(&result, found.Steps); err != nil {
				return result, err
			}
		}
	} else {
		result.StartCandidates, result.TargetCandidates = brief(starts), brief(targets)
		result.Status = "ambiguous"
		if len(starts) == 0 || len(targets) == 0 {
			result.Status = "not_found"
		}
	}
	refs := make([]SymbolRef, len(result.Steps))
	for i, s := range result.Steps {
		refs[i] = SymbolRef{Repo: s.Symbol.Repo}
	}
	result.Report = set.Report(refs, clones)
	if result.Status == "ok" {
		result.UnlinkedCalls = nil // the path does not rest on them
	}
	return result, set.Err()
}

func addSourcesAcross(result *PathResult, steps []across.PathStep) error {
	for i, s := range steps {
		source, err := "", errStaleSource
		if s.Repo.HasFile(s.Node.FilePath) {
			source, err = readVerifiedIndexedNodeSource(s.Repo.Root, matchedNode{node: s.Node, store: s.Store}, s.Repo.Stores()...)
		}
		if errors.Is(err, errStaleSource) {
			for j := range result.Steps {
				result.Steps[j].Source = ""
			}
			result.Freshness.Stale = true
			result.Hint = staleSourceHint
			return nil
		}
		if err != nil {
			return err
		}
		result.Steps[i].Source = source
	}
	result.Freshness.Verified = true
	return nil
}
