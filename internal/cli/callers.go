package cli

import (
	"fmt"
	"os"

	"github.com/specscore/codegrapher/indexer"
	json "github.com/specscore/codegrapher/internal/jsoncompat"
	"github.com/spf13/cobra"
)

func newCallersCmd() *cobra.Command {
	var jsonOut bool
	var format string
	var limit int
	var pathFlag string
	var scope string

	var refresh bool

	cmd := &cobra.Command{
		Use:   "callers <symbol>",
		Short: "Find all functions/methods that call a specific symbol",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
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

			idx, err := openIndexForRead(projectPath, refresh)
			if err != nil {
				failOpen(err)
			}
			defer func() { _ = idx.Close() }()

			q := NewStoreQuerierWithLimit(limit, idx.StoresFiltered(splitCSV(scope))...)
			result, err := q.Callers(symbol)
			if err != nil {
				printError(fmt.Sprintf("callers failed: %s", err))
				os.Exit(1)
			}

			// Apply limit.
			if limit > 0 && len(result.Callers) > limit {
				result.Callers = result.Callers[:limit]
			}

			if wantsJSON(format, jsonOut) {
				return json.EncodeIndent(os.Stdout, result)
			}

			if len(result.Callers) == 0 {
				printInfo(fmt.Sprintf("No callers found for %q", symbol))
				if idx.VersionStale() {
					printWarn(oldFormatNotice)
				}
				return nil
			}
			fmt.Println(bold(fmt.Sprintf("\nCallers of %q (%d):\n", symbol, len(result.Callers))))
			for _, n := range result.Callers {
				fmt.Printf("%s %s\n", cyan(padRight(string(n.Kind))), n.Name)
				fmt.Println(dim(fmt.Sprintf("  %s:%d", n.FilePath, n.StartLine)))
				fmt.Println()
			}
			return nil
		},
	}

	addJSONOutputFlags(cmd, &format, &jsonOut)
	cmd.Flags().IntVarP(&limit, "limit", "l", defaultVerbLimit, "Maximum results")
	cmd.Flags().StringVarP(&pathFlag, "path", "p", "", "Project path")
	cmd.Flags().StringVar(&scope, "scope", "", "Comma-separated scope keys to query (default: all scopes)")
	addRefreshFlag(cmd, &refresh)
	return cmd
}
