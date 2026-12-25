package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/query"
)

// AI agents are the main readers of callers, callees and impact. This file holds
// the text form of those answers: totals first, then one line per result.

const limitUsage = "Maximum results to show; 0 shows all"

func checkLimit(limit int) error {
	if limit < 0 {
		return errors.New("--limit must not be negative; 0 shows all")
	}
	return nil
}

// testsNote is the part of a total that says how many results are tests, or "".
func testsNote(t query.Totals) string {
	switch t.Tests {
	case 0:
		return ""
	case t.Total:
		return ", all in tests"
	}
	return fmt.Sprintf(", %d of them in tests", t.Tests)
}

// writeRefs writes one line per result as `path:line kind name`. Neighbouring
// results of one directory share a heading, and their paths continue it. A
// change of repository gets a line of its own; the first results are from this
// one unless it says otherwise.
func writeRefs(w io.Writer, refs []SymbolRef) {
	repo := ""
	for len(refs) > 0 {
		if refs[0].Repo != repo {
			repo = refs[0].Repo
			_, _ = fmt.Fprintln(w, bold("In "+cmp.Or(repo, "this repository")+":"))
		}
		dir := path.Dir(refs[0].FilePath)
		n := 1
		for n < len(refs) && refs[n].Repo == repo && path.Dir(refs[n].FilePath) == dir {
			n++
		}
		grouped := n > 1 && dir != "."
		if grouped {
			_, _ = fmt.Fprintln(w, cyan(dir+"/"))
		}
		for _, r := range refs[:n] {
			file := r.FilePath
			if grouped {
				file = "  " + path.Base(file)
			}
			_, _ = fmt.Fprintf(w, "%s:%d %s %s\n", cyan(file), r.StartLine, r.Kind, r.Name)
		}
		refs = refs[n:]
	}
}

// writeVerbHead writes the totals of callers and callees.
func writeVerbHead(w io.Writer, title, symbol string, shown int, t query.Totals) {
	head := fmt.Sprintf("%s of %q: %d", title, symbol, t.Total) + testsNote(t)
	if t.Truncated {
		head += fmt.Sprintf("; first %d shown, --limit 0 shows all", shown)
	}
	_, _ = fmt.Fprintln(w, bold(head))
}

// maxImpactPackages is how many packages the impact summary names.
const maxImpactPackages = 10

// writeImpactAnswer writes the text answer of impact: a summary, then the
// direct callers up to limit, or every affected symbol when all is set.
func writeImpactAnswer(w io.Writer, r *ImpactResult, limit int, all bool) {
	direct, dt := query.Bound(r.direct, limit)
	_, _ = fmt.Fprintln(w, bold(fmt.Sprintf("Impact of changing %q: %d affected symbols (itself included)%s, up to %d calls away",
		r.Symbol, r.Total, testsNote(r.Totals), r.Depth)))
	if r.Report != nil {
		writeReport(w, r.Report, r.Note)
	}
	writeImpactPackages(w, r.Affected)
	if all {
		_, _ = fmt.Fprintf(w, "Direct callers: %d%s\nAffected symbols:\n", dt.Total, testsNote(dt))
		writeRefs(w, r.Affected)
		return
	}
	head := fmt.Sprintf("Direct callers: %d", dt.Total) + testsNote(dt)
	if dt.Truncated {
		head += fmt.Sprintf("; first %d shown, --limit 0 shows all", len(direct))
	}
	_, _ = fmt.Fprintln(w, head)
	writeRefs(w, direct)
	if r.Total > len(direct) {
		_, _ = fmt.Fprintf(w, "--all lists all %d affected symbols\n", r.Total)
	}
}

// writeImpactPackages names the directories holding most of the affected symbols.
func writeImpactPackages(w io.Writer, affected []SymbolRef) {
	count := map[string]int{}
	var dirs []string
	for _, r := range affected {
		dir := path.Dir(r.FilePath)
		if r.Repo != "" {
			dir = r.Repo + ":" + dir
		}
		if count[dir] == 0 {
			dirs = append(dirs, dir)
		}
		count[dir]++
	}
	slices.SortFunc(dirs, func(a, b string) int {
		return cmp.Or(cmp.Compare(count[b], count[a]), strings.Compare(a, b))
	})
	head := fmt.Sprintf("Affected packages: %d", len(dirs))
	if len(dirs) > maxImpactPackages {
		head += fmt.Sprintf("; %d with the most symbols shown", maxImpactPackages)
		dirs = dirs[:maxImpactPackages]
	}
	_, _ = fmt.Fprintln(w, head)
	for _, dir := range dirs {
		_, _ = fmt.Fprintf(w, "  %d %s\n", count[dir], dir)
	}
}
