package cli

import (
	"fmt"
	"os"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/query"
	"github.com/spf13/cobra"
)

func newImpactCmd() *cobra.Command {
	var jsonOut bool
	var format string
	var depth, limit int
	var all bool
	var pathFlag string
	var scope string

	var refresh, acrossRepos bool

	cmd := &cobra.Command{
		Use:   "impact <symbol>",
		Short: "Analyze what code is affected by changing a symbol",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkLimit(limit); err != nil {
				return err
			}
			symbol := args[0]
			var projectPath string
			if pathFlag != "" {
				projectPath = resolveArg([]string{pathFlag})
			} else {
				cwd, _ := os.Getwd()
				projectPath = findNearestOrReturn(cwd)
			}

			if !indexer.IsInitialized(projectPath) {
				printError(fmt.Sprintf("CodeGraph not initialized in %s", projectPath))
				os.Exit(1)
			}

			idx, _, err := openAnswer(cmd, projectPath, refresh)
			if err != nil {
				failOpen(err)
			}
			defer func() { _ = idx.Close() }()

			stores := idx.StoresFiltered(splitCSV(scope))
			q := NewStoreQuerier(stores...)
			result, err := q.Impact(symbol, depth)
			if err != nil {
				printError(fmt.Sprintf("impact failed: %s", err))
				exitProcess(1)
			}

			if acrossRepos {
				clones := clonesToName(limit)
				if all {
					clones = 0
				}
				if err := impactAcross(idx.Indexer, stores, result, depth, clones); err != nil {
					return err
				}
			}

			if wantsJSON(format, jsonOut) {
				// Programs read the JSON, so only an explicit limit cuts it.
				if cmd.Flags().Changed("limit") && !all {
					result.Affected, result.Totals = query.Bound(result.Affected, limit)
				}
				return idx.encodeIndent(result)
			}

			if result.NodeCount == 0 {
				printInfo(fmt.Sprintf("No affected symbols found for %q", symbol))
				if acrossRepos {
					writeReport(cmd.OutOrStdout(), result.Report, result.Note)
				}
				return nil
			}

			writeImpactAnswer(cmd.OutOrStdout(), result, limit, all)
			if !acrossRepos {
				hintAcross(cmd.OutOrStdout(), idx.Indexer, stores, result.targets)
			}
			return nil
		},
	}

	addJSONOutputFlags(cmd, &format, &jsonOut)
	cmd.Flags().IntVarP(&depth, "depth", "d", 2, "Traversal depth")
	cmd.Flags().IntVarP(&limit, "limit", "l", defaultVerbLimit, "Maximum direct callers to show; 0 shows all. With JSON: maximum affected symbols (default all)")
	cmd.Flags().BoolVar(&all, "all", false, "List every affected symbol, not only the direct callers")
	cmd.Flags().StringVarP(&pathFlag, "path", "p", "", "Project path")
	cmd.Flags().StringVar(&scope, "scope", "", "Comma-separated scope keys to query (default: all scopes)")
	addRefreshFlag(cmd, &refresh)
	addAcrossReposFlag(cmd, &acrossRepos)
	return cmd
}
