package cli

import (
	"github.com/spf13/cobra"
	"github.com/strongo/buildinfo"
	"github.com/strongo/buildinfo/cobracmd"
)

// NewRootCmd builds and returns the root Cobra command with all sub-commands
// attached. It does NOT call Execute() — the caller does.
func NewRootCmd() *cobra.Command {
	info := buildinfo.Get("codegrapher")

	root := &cobra.Command{
		Use:   "codegrapher",
		Short: "Code intelligence and knowledge graph for any codebase",
		Long: `codegrapher builds and queries a SQLite knowledge graph of every symbol,
edge, and file in a codebase. Use it to search for symbols, trace call
chains, analyse blast radius, and keep the index in sync.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().BoolVar(&noWorktreeSeed, "no-worktree-seed", false,
		"In a linked git worktree without its own index, do not seed one from the canonical clone (env "+worktreeSeedEnv+"=0)")

	root.AddCommand(
		newSelfUpdateCmd(),
		newInstallCmd(),
		newUpgradeCmd(),
		newSkillsCmd(),
		newInitCmd(),
		newUninitCmd(),
		newIndexCmd(),
		newSyncCmd(),
		newWatchCmd(),
		newDaemonCmd(),
		newStatusCmd(),
		newQueryCmd(),
		newNodeCmd(),
		newPathCmd(),
		newStacktraceCmd(),
		newFilesCmd(),
		newCallersCmd(),
		newCalleesCmd(),
		newImpactCmd(),
		newUpgradeReportCmd(),
		newLibraryReaderCmd(),
		newUsageCmd(),
		newContextCmd(),
		newUnlockCmd(),
		newAffectedCmd(),
		newCompareCmd(),
		newIntelCmd(),
		newServeCmd(),
		newExportCmd(),
		newImportCmd(),
		newCoverageCmd(),
		newTraceCmd(),
	)
	cobracmd.WireCobra(root, info)

	return root
}
