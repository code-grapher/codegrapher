package cli

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/internal/golib"
	"github.com/specscore/codegrapher/internal/upgrade"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// maxShownUses is how many uses of one name an answer lists.
const maxShownUses = 3

func newUpgradeReportCmd() *cobra.Command {
	var jsonOut, refresh bool
	var format, pathFlag string
	var limit int

	cmd := &cobra.Command{
		Use:   "upgrade-report <module>@<version>",
		Short: "List what another version of a Go library changes for the code that uses it",
		Long: `upgrade-report compares the version of a Go library that this repository uses
with another one, and lists the used names that are gone, changed or deprecated
there, with the functions that use them. It reads the library from Go's module
cache or from a clone nearby, and downloads nothing. Which methods and fields the
code uses is resolved with Go's type checker, from the sources on this machine.

It does not prove that an upgrade is safe: that takes a build and the tests. It
cannot know about changed behaviour, uses through reflection or in generated
files that are not indexed, new methods of an interface that this code
implements, or upgrades that the library's own requirements force.`,
		Example: "  codegrapher upgrade-report example.com/lib@v1.4.0",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkLimit(limit); err != nil {
				return err
			}
			modulePath, version, err := upgrade.ParseTarget(args[0])
			if err != nil {
				return err
			}
			idx, err := openLibraryAnswer(cmd, pathFlag, refresh)
			if err != nil {
				return err
			}
			defer func() { _ = idx.Close() }()

			limits := upgrade.Limits{Names: limit, Uses: maxShownUses}
			if wantsJSON(format, jsonOut) && cmd.Flags().Changed("limit") {
				limits.Unchecked = limit
			}
			if limit == 0 {
				limits.Uses = 0
			}
			report, err := upgrade.New(idx.Root(), idx.StoresFiltered(nil), modulePath, version, limits)
			if err != nil {
				return err
			}
			if err := requireComplete(idx.check); err != nil {
				return err
			}
			changed, err := idx.ChangedFilesForRead()
			if err != nil {
				return fmt.Errorf("look for files that changed since the index was built: %w", err)
			}
			for _, file := range slices.Concat(changed.Added, changed.Modified, changed.Removed) {
				if path.Ext(file) == ".go" {
					report.StaleFiles++
				}
			}
			if wantsJSON(format, jsonOut) {
				err = idx.encodeIndent(report)
			} else {
				writeUpgradeReport(cmd.OutOrStdout(), report, limit)
			}
			if err != nil {
				return err
			}
			for _, m := range report.Modules {
				if m.Missing != nil {
					return &ExitError{Code: 1} // the answer says what is missing
				}
			}
			return nil
		},
	}
	addJSONOutputFlags(cmd, &format, &jsonOut)
	cmd.Flags().IntVarP(&limit, "limit", "l", defaultVerbLimit, "Maximum names to show per group; 0 shows all, with all their uses")
	cmd.Flags().StringVarP(&pathFlag, "path", "p", "", "Project path")
	addRefreshFlag(cmd, &refresh)
	return cmd
}

// newLibraryReaderCmd is the process in which upgrade-report reads libraries.
func newLibraryReaderCmd() *cobra.Command {
	return &cobra.Command{Use: upgrade.ReaderCommand, Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return upgrade.Read(os.Stdin, os.Stdout) }}
}

// openLibraryAnswer opens the index for a question about uses of libraries. An
// index of another extraction version may lack such uses, so it gives no answer.
func openLibraryAnswer(cmd *cobra.Command, pathFlag string, refresh bool) (*answer, error) {
	projectPath := resolveArg([]string{pathFlag})
	if pathFlag == "" {
		cwd, _ := os.Getwd()
		projectPath = findNearestOrReturn(cwd)
	}
	if !indexer.IsInitialized(projectPath) {
		return nil, fmt.Errorf("CodeGraph not initialized in %s; run codegrapher init %s", projectPath, across.ShellQuote(projectPath))
	}
	idx, _, err := openIndexForReadResult(projectPath, refresh)
	if err != nil {
		return nil, err
	}
	if idx.VersionStale() {
		_ = idx.Close()
		return nil, &store.NeedsUpgradeError{Path: projectPath, Reason: "built by a version of codegrapher that did not record every use of a library"}
	}
	a := &answer{Indexer: idx, cmd: cmd, check: idx.StartRead()}
	// "No use found" must not rest on a part of the uses.
	if err := requireComplete(a.check); err != nil {
		_ = idx.Close()
		return nil, err
	}
	return a, nil
}

// writeUpgradeReport writes the text answer: totals first, then the names that
// need attention, then what the report does not know.
func writeUpgradeReport(w io.Writer, r *upgrade.Report, limit int) {
	if r.Unread != "" {
		_, _ = fmt.Fprintln(w, bold("Nothing was compared: "+r.Unread))
	}
	for i, m := range r.Modules {
		if i > 0 {
			_, _ = fmt.Fprintln(w)
		}
		if len(r.Modules) > 1 {
			_, _ = fmt.Fprintln(w, bold(fmt.Sprintf("%s (%s)", m.Module, m.GoMod)))
		}
		writeModuleReport(w, r, m, limit)
	}
	if r.StaleFiles > 0 {
		_, _ = fmt.Fprintf(w, "\nUses may be missing: the index is older than %s; fix: codegrapher sync\n", count(r.StaleFiles, "Go file"))
	}
	for _, o := range r.Others {
		_, _ = fmt.Fprintf(w, "\n%s also requires %s, with at least %s; this upgrade leaves them as they are\n", o.GoMod, o.Module, count(o.Uses, "use"))
	}
	_, _ = fmt.Fprint(w, "\nThis does not prove that the upgrade works. To prove it: ")
	for i, m := range r.Modules {
		if i > 0 {
			_, _ = fmt.Fprint(w, "\nand: ")
		}
		if m.ChangeImports {
			_, _ = fmt.Fprintf(w, "change the imports of %s to %s, then ", m.Requires, r.Library)
		}
		if dir := path.Dir(m.GoMod); dir != "." {
			_, _ = fmt.Fprintf(w, "cd %s && ", across.ShellQuote(dir))
		}
		_, _ = fmt.Fprint(w, m.Prove)
		if m.ProveNote != "" {
			_, _ = fmt.Fprint(w, "\n"+m.ProveNote)
		}
	}
	_, _ = fmt.Fprintln(w)
}

func writeModuleReport(w io.Writer, r *upgrade.Report, m upgrade.Module, limit int) {
	from := m.InUse.Module + " " + describeVersion(m.InUse)
	if m.Missing != nil {
		_, _ = fmt.Fprintln(w, bold(fmt.Sprintf("No report on %s to %s", from, r.Version)))
		_, _ = fmt.Fprintf(w, "Missing: %s; fix: %s\n", strings.TrimSpace(m.Missing.Module+" "+m.Missing.Version), m.Missing.Fix)
	} else {
		to := r.Version
		if r.Library != m.InUse.Module {
			to = r.Library + " " + to
		}
		if m.Replaced != "" {
			to += " (replaced)"
		}
		_, _ = fmt.Fprintln(w, bold(fmt.Sprintf("%s to %s: %d gone, %d changed, %d deprecated, %d without a change found, at least %s unchecked",
			from, to, m.Gone.Total, m.Changed.Total, m.Deprecated.Total, m.NoChangeFound, count(m.Unchecked.UsesAtLeast, "use"))))
		writeSource(w, m.InUse)
		writeSource(w, m.Other)
	}
	for _, s := range m.Skipped {
		_, _ = fmt.Fprintf(w, "Skipped %s: %s; fix: %s\n", s.Path, s.Reason, s.Fix)
	}
	if m.Replaced != "" {
		with := m.Other.Module + " " + describeVersion(m.Other)
		_, _ = fmt.Fprintf(w, "%s replaces %s, so Go would use, and this report reads, %s\n", m.Replaced, r.Version, with)
		if with == m.InUse.Module+" "+describeVersion(m.InUse) {
			_, _ = fmt.Fprintln(w, "It is in use already: requiring another version changes nothing until that directive is removed")
		}
	}
	if m.RequiresGo != "" {
		_, _ = fmt.Fprintf(w, "%s requires Go %s; this go.mod has %s\n", r.Version, m.RequiresGo, cmp.Or(m.Go, "none"))
	}
	if m.Missing != nil {
		return
	}
	writeGroup(w, "Gone", m.Gone, func(n upgrade.Name) []string { return nil })
	writeGroup(w, "Changed; uses may break", m.Changed, func(n upgrade.Name) []string {
		before, after := golib.Brief(n.Before, n.After)
		lines := []string{"was: " + before, "now: " + after}
		if before == after {
			lines = []string{after, "a field tag, the import path of a type or the place in an iota group differs"}
		}
		if n.UnexportedOnly {
			lines = append(lines, "only unexported fields differ")
		}
		return append(lines, deprecationLine(n)...)
	})
	writeGroup(w, "Deprecated", m.Deprecated, deprecationLine)
	writeUnchecked(w, m, limit)
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func describeVersion(v *golib.Version) string {
	if v.From == golib.FromFolder {
		return "in " + v.Path
	}
	return v.Version
}

func writeSource(w io.Writer, v *golib.Version) {
	if v.From == golib.FromFolder || v.From == "" {
		return // named already, or not read
	}
	_, _ = fmt.Fprintf(w, "  %s: %s", v.Version, v.From)
	if v.From == golib.FromClone {
		_, _ = fmt.Fprintf(w, " %s, where the tag may not be published", v.Path)
	}
	if v.Commit != "" {
		_, _ = fmt.Fprintf(w, ", commit %s", shortCommit(v.Commit))
	}
	_, _ = fmt.Fprintln(w)
}

func deprecationLine(n upgrade.Name) []string {
	if n.Deprecation == "" {
		return nil
	}
	line := n.Deprecation
	if r := []rune(line); len(r) > 300 {
		line = string(r[:300]) + "…"
	}
	if n.NewlyDeprecated {
		return []string{line + " (new)"}
	}
	return []string{line + " (already in the version in use)"}
}

func writeGroup(w io.Writer, title string, g upgrade.Group, details func(upgrade.Name) []string) {
	if g.Total == 0 {
		return
	}
	head := fmt.Sprintf("%s: %d", title, g.Total) + testsNote(g.Totals)
	if g.Truncated {
		head += fmt.Sprintf("; first %d shown, --limit 0 shows all", len(g.Names))
	}
	_, _ = fmt.Fprintln(w, bold(head))
	for _, n := range g.Names {
		_, _ = fmt.Fprintf(w, "%s (%s)\n", cyan(n.Symbol), n.Kind)
		for _, line := range details(n) {
			_, _ = fmt.Fprintln(w, "  "+line)
		}
		writeUses(w, n)
	}
}

func writeUses(w io.Writer, n upgrade.Name) {
	for _, u := range n.Uses {
		user := fmt.Sprintf(" %s %s", u.Kind, u.Name)
		if u.Kind == model.KindFile {
			user = ""
		}
		_, _ = fmt.Fprintf(w, "  %s:%d%s\n", u.FilePath, u.Line, user)
	}
	if more := n.UsesTotal - len(n.Uses); more > 0 {
		_, _ = fmt.Fprintf(w, "  and %d more\n", more)
	}
}

// maxUncheckedNames is how many names an answer gives for each reason.
const maxUncheckedNames = 3

// writeUnchecked says what was not compared: the uses for each reason and the
// names with most of them, all with limit 0.
func writeUnchecked(w io.Writer, m upgrade.Module, limit int) {
	u := m.Unchecked
	if u.Total > 0 {
		_, _ = fmt.Fprintln(w, bold(fmt.Sprintf("Unchecked: at least %s", count(u.UsesAtLeast, "use"))))
	}
	names := map[string][]upgrade.Name{}
	for _, n := range u.Names {
		names[n.Reason] = append(names[n.Reason], n)
	}
	for _, r := range u.Reasons {
		list := names[r.Reason]
		slices.SortStableFunc(list, func(a, b upgrade.Name) int { return cmp.Compare(b.UsesTotal, a.UsesTotal) })
		if limit != 0 && len(list) > maxUncheckedNames {
			list = list[:maxUncheckedNames]
		}
		shown := make([]string, len(list))
		for i, n := range list {
			shown[i] = fmt.Sprintf("%s (%d)", n.Symbol, n.UsesTotal)
			if len(n.ChangedFields) > 0 {
				shown[i] = fmt.Sprintf("%s (%d; changed: %s)", n.Symbol, n.UsesTotal, strings.Join(n.ChangedFields, ", "))
			}
		}
		more := ""
		if n := r.Names - len(list); n > 0 {
			more = fmt.Sprintf(" and %d more; --limit 0 shows all", n)
		}
		_, _ = fmt.Fprintf(w, "  %d, %s: %s%s\n", r.Uses, r.Reason, strings.Join(shown, ", "), more)
	}
	if n := len(m.Unavailable); n > 0 {
		first := m.Unavailable[0]
		fix := first.Fix
		more := ""
		if n > 1 {
			fix, more = "go mod download", fmt.Sprintf(" and %d more", n-1)
		}
		_, _ = fmt.Fprintf(w, "Uses may be missing: %s%s is not on this machine, so types that come from there are not known; fix: %s\n",
			strings.TrimSpace(first.Module+" "+first.Version), more, fix)
	}
	if m.OtherFiles > 0 {
		_, _ = fmt.Fprintf(w, "Uses may be missing: a build on this machine leaves out %s, because of build constraints\n", count(m.OtherFiles, "file"))
	}
}
