package cli

import (
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/query"
)

// UsageResult is the JSON payload of `codegrapher usage`.
type UsageResult struct {
	Symbol string `json:"symbol,omitempty"` // the one asked about, if any
	// Asked is how many repositories require this one and could be read. The
	// names in Unused have no use in them; that does not make them unused.
	Asked  int       `json:"asked"`
	Used   UsedNames `json:"used"`
	Unused UsedNames `json:"noUseFound"`
	// FieldUses counts declarations that use fields of a type which their file
	// does not state, so that it may be one of these.
	FieldUses int `json:"unstatedFieldUsesAtLeast"`
	*across.Report
}

// UsedNames is a list of exported names, cut to a limit.
type UsedNames struct {
	Names     []UsedName `json:"names"`
	Total     int        `json:"total"`
	Truncated bool       `json:"truncated"`
}

// UsedName is an exported name with its users in other repositories.
type UsedName struct {
	Symbol       string         `json:"symbol"`
	Package      string         `json:"package"`
	Kind         model.NodeKind `json:"kind"`
	FilePath     string         `json:"filePath"`
	StartLine    int            `json:"startLine"`
	Uses         int            `json:"uses"`
	TestUses     int            `json:"testUses"`
	Repositories int            `json:"usingRepositories"`
	// Users is only filled in when one symbol was asked about.
	Users     []SymbolRef `json:"users,omitempty"`
	Truncated bool        `json:"truncated,omitempty"`
}

func newUsageCmd() *cobra.Command {
	var jsonOut, refresh bool
	var format, pathFlag string
	var limit int

	cmd := &cobra.Command{
		Use:   "usage [<symbol>]",
		Short: "Show who uses the exported names of this Go library in the repositories cloned nearby",
		Long: `usage, run in a Go library, lists its exported names with the number of
functions and repositories that use them, and the version of the library that
each repository requires. With a symbol, such as Greet, Client.Send or
client.New, it lists the functions that use it.

It asks the repositories cloned beside this one or in $` + across.EnvRepos + `, each
through its own index. Other users of the library are not known here.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkLimit(limit); err != nil {
				return err
			}
			symbol := ""
			if len(args) > 0 {
				symbol = strings.ReplaceAll(args[0], "::", ".")
			}
			idx, err := openLibraryAnswer(cmd, pathFlag, refresh)
			if err != nil {
				return err
			}
			defer func() { _ = idx.Close() }()

			set, err := across.Open(idx.Indexer, idx.StoresFiltered(nil))
			var own *across.Error
			if errors.As(err, &own) && own.Err != nil {
				err = own.Err
			}
			if err != nil {
				return err
			}
			defer set.Close()
			usage, err := set.Usage(func(pkg, receiver, name string) bool {
				return symbol == "" || goesByName(symbol, pkg, receiver, name)
			})
			if err != nil {
				return err
			}
			if len(usage.Names) == 0 {
				if symbol == "" {
					return fmt.Errorf("this repository exports no Go declarations that another module can use")
				}
				return fmt.Errorf("no exported Go declaration %q here that another module can use", args[0])
			}
			result := newUsageResult(symbol, usage, limit)
			var users []SymbolRef
			for _, n := range usage.Names {
				users = append(users, n.Users...)
			}
			result.Report = set.Report(users, clonesToName(limit))
			if err := requireComplete(idx.check); err != nil {
				return err
			}
			if wantsJSON(format, jsonOut) {
				return idx.encodeIndent(result)
			}
			writeUsage(cmd.OutOrStdout(), result)
			return nil
		},
	}
	addJSONOutputFlags(cmd, &format, &jsonOut)
	cmd.Flags().IntVarP(&limit, "limit", "l", defaultVerbLimit, "Maximum names, or users of one symbol, to show; 0 shows all")
	cmd.Flags().StringVarP(&pathFlag, "path", "p", "", "Project path")
	addRefreshFlag(cmd, &refresh)
	return cmd
}

// goesByName reports whether symbol names the declaration: by its name, with or
// without its type, its package or the path of that.
func goesByName(symbol, pkg, receiver, name string) bool {
	if receiver != "" {
		if symbol == name {
			return true
		}
		name = receiver + "." + name
	}
	return symbol == name || strings.HasSuffix("/"+pkg+"."+name, "/"+symbol)
}

func newUsageResult(symbol string, usage *across.Usage, limit int) UsageResult {
	out := UsageResult{Symbol: symbol, Asked: usage.Asked, FieldUses: usage.UnstatedFields}
	for _, n := range usage.Names {
		name := n.Declaration.Name
		if n.Receiver != "" {
			name = n.Receiver + "." + name
		}
		u := UsedName{Symbol: path.Base(n.Package) + "." + name, Package: n.Package, Kind: n.Declaration.Kind,
			FilePath: n.Declaration.FilePath, StartLine: n.Declaration.StartLine, Repositories: n.Repositories()}
		shown, totals := query.Bound(slices.Clone(n.Users), limit)
		u.Uses, u.TestUses = totals.Total, totals.Tests
		if symbol != "" {
			u.Users, u.Truncated = shown, totals.Truncated
		}
		list := &out.Used
		if u.Uses == 0 {
			list = &out.Unused
		}
		list.Total++
		if limit == 0 || len(list.Names) < limit {
			list.Names = append(list.Names, u)
		} else {
			list.Truncated = true
		}
	}
	for _, list := range []*UsedNames{&out.Used, &out.Unused} {
		if list.Names == nil {
			list.Names = []UsedName{}
		}
	}
	return out
}

func writeUsage(w io.Writer, r UsageResult) {
	asked := "in no repository here: no clone that requires this module could be read"
	switch {
	case r.Asked == 1:
		asked = "in 1 repository that requires this module"
	case r.Asked > 1:
		asked = fmt.Sprintf("in %d repositories that require this module", r.Asked)
	}
	if r.Symbol == "" {
		head := fmt.Sprintf("Exported names with a use found: %d of %d, %s", r.Used.Total, r.Used.Total+r.Unused.Total, asked)
		if r.Used.Truncated {
			head += fmt.Sprintf("; first %d shown, --limit 0 shows all", len(r.Used.Names))
		}
		_, _ = fmt.Fprintln(w, bold(head))
	}
	writeReport(w, r.Report, "")
	if r.FieldUses > 0 {
		_, _ = fmt.Fprintf(w, "Not listed: at least %s that use fields of a type which their file does not state\n", count(r.FieldUses, "declaration"))
	}
	for _, n := range r.Used.Names {
		totals := query.Totals{Total: n.Uses, Tests: n.TestUses}
		line := fmt.Sprintf("%s (%s): %s%s in %d of them", cyan(n.Symbol), n.Kind, count(n.Uses, "user"), testsNote(totals), n.Repositories)
		if r.Symbol == "" {
			_, _ = fmt.Fprintln(w, line)
			continue
		}
		if n.Truncated {
			line += fmt.Sprintf("; first %d shown, --limit 0 shows all", len(n.Users))
		}
		_, _ = fmt.Fprintln(w, bold(line))
		writeRefs(w, n.Users)
	}
	if r.Unused.Total == 0 {
		return
	}
	var names []string
	for _, n := range r.Unused.Names {
		names = append(names, n.Symbol)
	}
	list := strings.Join(names, ", ")
	if r.Unused.Truncated {
		list += fmt.Sprintf(" and %d more; --limit 0 shows all", r.Unused.Total-len(names))
	}
	_, _ = fmt.Fprintf(w, "No use found %s: %s\n", asked, list)
}
