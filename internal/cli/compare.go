package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/specscore/codegrapher/compare"
	json "github.com/specscore/codegrapher/internal/jsoncompat"
	"github.com/spf13/cobra"
)

func newCompareCmd() *cobra.Command {
	var path, base, head, format string
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "compare",
		Short: "Compare files, declarations and relationships between two Git states",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != "text" && format != "json" {
				return fmt.Errorf("unsupported output format %q", format)
			}
			result, err := compare.Repository(cmd.Context(), path, base, head)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if wantsJSON(format, jsonOutput) {
				return writeCompareJSON(out, result)
			}
			var summary strings.Builder
			_, _ = fmt.Fprintf(&summary, "%s (%s) → %s (%s)\n", result.Base.Ref, result.Base.Commit, result.Head.Ref, result.Head.Commit)
			for _, f := range result.Files {
				_, _ = fmt.Fprintf(&summary, "%s file %s\n", f.Status, f.Path)
			}
			for _, s := range result.Symbols {
				node := s.After
				if node == nil {
					node = s.Before
				}
				_, _ = fmt.Fprintf(&summary, "%s %s %s (%s:%d)\n", s.Status, node.Kind, node.QualifiedName, node.FilePath, node.StartLine)
			}
			for _, e := range result.Relationships {
				_, _ = fmt.Fprintf(&summary, "%s %s: %s → %s (%s; %s)\n", e.Status, e.Kind, e.Source, e.Target, e.FilePath, e.Evidence)
			}
			for _, w := range result.Warnings {
				_, _ = fmt.Fprintln(&summary, "warning:", w)
			}
			_, err = io.WriteString(out, summary.String())
			return err
		},
	}
	cmd.Flags().StringVarP(&path, "path", "p", ".", "Git worktree root")
	cmd.Flags().StringVar(&base, "base", "HEAD", "Base Git ref, commit or WORKTREE")
	cmd.Flags().StringVar(&head, "head", compare.Worktree, "Head Git ref, commit or WORKTREE")
	addJSONOutputFlags(cmd, &format, &jsonOutput)
	return cmd
}

// writeCompareJSON keeps the command's wire formatting independent of Git reads.
func writeCompareJSON(out io.Writer, result compare.Result) error {
	return json.EncodeIndent(out, result)
}
