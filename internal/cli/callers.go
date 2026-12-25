package cli

import (
	"fmt"
	"os"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/across"
	"github.com/spf13/cobra"
)

func newCallersCmd() *cobra.Command {
	var jsonOut bool
	var format string
	var limit int
	var pathFlag string
	var scope string

	var refresh, acrossRepos bool

	cmd := &cobra.Command{
		Use:   "callers <symbol>",
		Short: "Find all functions/methods that call a specific symbol",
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
			fetch := limit
			if acrossRepos {
				fetch = 0 // the limit applies to the combined answer
			}
			q := NewStoreQuerierWithLimit(fetch, stores...)
			result, err := q.Callers(symbol)
			if err != nil {
				printError(fmt.Sprintf("callers failed: %s", err))
				exitProcess(1)
			}

			if acrossRepos {
				result.Callers, result.Totals, result.Report, result.Note, err = verbAcross(idx.Indexer, stores, symbol, result.targets, result.Callers, limit, (*across.Set).Callers)
				if err != nil {
					return err
				}
			}

			if wantsJSON(format, jsonOut) {
				return idx.encodeIndent(result)
			}

			if len(result.Callers) == 0 {
				printInfo(fmt.Sprintf("No callers found for %q", symbol))
				if idx.VersionStale() {
					printWarn(oldFormatNotice)
				}
			} else {
				writeVerbHead(cmd.OutOrStdout(), "Callers", symbol, len(result.Callers), result.Totals)
			}
			if acrossRepos {
				writeReport(cmd.OutOrStdout(), result.Report, result.Note)
			}
			writeRefs(cmd.OutOrStdout(), result.Callers)
			if !acrossRepos {
				hintAcross(cmd.OutOrStdout(), idx.Indexer, stores, result.targets)
			}
			return nil
		},
	}

	addJSONOutputFlags(cmd, &format, &jsonOut)
	cmd.Flags().IntVarP(&limit, "limit", "l", defaultVerbLimit, limitUsage)
	cmd.Flags().StringVarP(&pathFlag, "path", "p", "", "Project path")
	cmd.Flags().StringVar(&scope, "scope", "", "Comma-separated scope keys to query (default: all scopes)")
	addRefreshFlag(cmd, &refresh)
	addAcrossReposFlag(cmd, &acrossRepos)
	return cmd
}
