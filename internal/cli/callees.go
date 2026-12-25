package cli

import (
	"fmt"
	"os"

	"github.com/specscore/codegrapher/indexer"
	"github.com/spf13/cobra"
)

func newCalleesCmd() *cobra.Command {
	var jsonOut bool
	var format string
	var limit int
	var pathFlag string
	var scope string

	var refresh bool

	cmd := &cobra.Command{
		Use:   "callees <symbol>",
		Short: "Find all functions/methods that a specific symbol calls",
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

			q := NewStoreQuerierWithLimit(limit, idx.StoresFiltered(splitCSV(scope))...)
			result, err := q.Callees(symbol)
			if err != nil {
				printError(fmt.Sprintf("callees failed: %s", err))
				os.Exit(1)
			}

			if wantsJSON(format, jsonOut) {
				return idx.encodeIndent(result)
			}

			if len(result.Callees) == 0 {
				printInfo(fmt.Sprintf("No callees found for %q", symbol))
				return nil
			}
			writeVerbAnswer(cmd.OutOrStdout(), "Callees", symbol, result.Callees, result.Totals)
			return nil
		},
	}

	addJSONOutputFlags(cmd, &format, &jsonOut)
	cmd.Flags().IntVarP(&limit, "limit", "l", defaultVerbLimit, limitUsage)
	cmd.Flags().StringVarP(&pathFlag, "path", "p", "", "Project path")
	cmd.Flags().StringVar(&scope, "scope", "", "Comma-separated scope keys to query (default: all scopes)")
	addRefreshFlag(cmd, &refresh)
	return cmd
}
