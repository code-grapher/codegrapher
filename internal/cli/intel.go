package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
	json "github.com/specscore/codegrapher/internal/jsoncompat"
	"github.com/spf13/cobra"
)

const intelCacheDirEnv = "CODEGRAPH_INTELLIGENCE_CACHE_DIR"

type intelOptions struct {
	pathFlag  string
	cacheDir  string
	noCache   bool
	cciDir    string
	cciLedger string
	principal string
	noCCI     bool
	scope     string
	format    string
	jsonOut   bool
	refresh   bool
	repos     []string
}

func newIntelCmd() *cobra.Command {
	opts := &intelOptions{}

	cmd := &cobra.Command{
		Use:     "intel",
		Aliases: []string{"intelligence"},
		Short:   "Query progressive, dependency-verified code intelligence briefs",
		Long: `Compile and inspect lazy, dependency-freshness-verified intelligence briefs
(symbol, component, architecture, change impact, task context, and node expansion)
with persistent local FileCache reuse across worktrees.`,
	}

	pf := cmd.PersistentFlags()
	pf.StringVarP(&opts.pathFlag, "path", "p", "", "Project path")
	pf.StringVar(&opts.cacheDir, "cache-dir", "", "Directory for persistent intelligence FileCache (default: <project>/.codegraph/intelligence-cache or "+intelCacheDirEnv+")")
	pf.BoolVar(&opts.noCache, "no-cache", false, "Disable persistent FileCache and use ephemeral in-memory cache")
	pf.StringVar(&opts.cciDir, "cci-dir", "", "Directory for content-addressed CCI store (default: WB_CCI_DIR, CODEGRAPH_CCI_DIR, or ~/.cache/specscore/cci)")
	pf.StringVar(&opts.cciLedger, "cci-ledger", "", "Path to CCI BLK-06 JSONL ledger (default: WB_CCI_LEDGER or <cci-dir>/ledger.jsonl)")
	pf.StringVar(&opts.principal, "principal", "", "Acting principal ID for CCI ledger (default: WB_CCI_PRINCIPAL, CODEGRAPH_CCI_PRINCIPAL, or resolved identity)")
	pf.BoolVar(&opts.noCCI, "no-cci", false, "Disable CCI store and BLK-06 ledger recording (use FileCache only)")
	pf.StringVar(&opts.scope, "scope", string(intelligence.ScopeRepository), "Sharing scope (individual|workspace|repository|team|organization|shared_group|public_collective)")
	pf.StringVar(&opts.format, "format", "text", "Output format (text, json; markdown supported for review-packet)")
	pf.BoolVarP(&opts.jsonOut, "json", "j", false, "Output as JSON (shortcut for --format=json)")
	pf.BoolVar(&opts.refresh, "refresh", false, "Sync the index first (read-write; also upgrades an old index), then answer")
	pf.StringSliceVar(&opts.repos, "repos", nil, "Explicit cross-repo federation checkout mappings org/repo=path,... (defaults to "+federation.EnvRepos+")")

	cmd.AddCommand(
		newIntelSymbolCmd(opts),
		newIntelComponentCmd(opts),
		newIntelArchitectureCmd(opts),
		newIntelImpactCmd(opts),
		newIntelTaskCmd(opts),
		newIntelExpandCmd(opts),
		newIntelReviewPacketCmd(opts),
		newIntelCacheCmd(opts),
	)
	return cmd
}

func newIntelSymbolCmd(opts *intelOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "symbol <symbol> [path]",
		Short: "Get a progressive brief for one symbol",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pathArg := optionalPathArg(args, 1)
			return runIntelCompile(cmd, pathArg, opts, func(c *intelligence.Compiler) (*intelligence.SymbolBrief, error) {
				return c.GetSymbolBrief(args[0])
			}, printSymbolBriefText)
		},
	}
}

func newIntelComponentCmd(opts *intelOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "component <component-path> [path]",
		Short: "Get a progressive brief for a directory or package component",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pathArg := optionalPathArg(args, 1)
			return runIntelCompile(cmd, pathArg, opts, func(c *intelligence.Compiler) (*intelligence.ComponentBrief, error) {
				return c.GetComponentBrief(args[0])
			}, printComponentBriefText)
		},
	}
}

func newIntelArchitectureCmd(opts *intelOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "architecture [path]",
		Short: "Get a repository-wide architecture brief",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pathArg := optionalPathArg(args, 0)
			return runIntelCompile(cmd, pathArg, opts, func(c *intelligence.Compiler) (*intelligence.ArchitectureBrief, error) {
				return c.GetArchitectureBrief()
			}, printArchitectureBriefText)
		},
	}
}

func newIntelImpactCmd(opts *intelOptions) *cobra.Command {
	var depth int
	cmd := &cobra.Command{
		Use:   "impact <target> [path]",
		Short: "Analyze five-level semantic change impact for a symbol or flow",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pathArg := optionalPathArg(args, 1)
			return runIntelCompile(cmd, pathArg, opts, func(c *intelligence.Compiler) (*intelligence.ChangeImpact, error) {
				return c.GetChangeImpact(args[0], depth)
			}, printChangeImpactText)
		},
	}
	cmd.Flags().IntVarP(&depth, "depth", "d", 2, "Traversal depth (1-6)")
	return cmd
}

func newIntelTaskCmd(opts *intelOptions) *cobra.Command {
	var budget int
	cmd := &cobra.Command{
		Use:   "task <query> [path]",
		Short: "Compile a budget-bounded progressive context bundle for a task query",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pathArg := optionalPathArg(args, 1)
			return runIntelCompile(cmd, pathArg, opts, func(c *intelligence.Compiler) (*intelligence.TaskContext, error) {
				return c.GetTaskContext(args[0], budget)
			}, printTaskContextText)
		},
	}
	cmd.Flags().IntVarP(&budget, "budget", "b", 2000, "Approximate token budget")
	return cmd
}

func newIntelExpandCmd(opts *intelOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "expand <node-id> [path]",
		Short: "Drill down into an expandable node ID surfaced by a brief",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pathArg := optionalPathArg(args, 1)
			return runIntelCompile(cmd, pathArg, opts, func(c *intelligence.Compiler) (*intelligence.ExpandedNode, error) {
				return c.ExpandContextNode(args[0])
			}, printExpandedNodeText)
		},
	}
}

func newIntelReviewPacketCmd(opts *intelOptions) *cobra.Command {
	var baseRef string
	var headRef string
	var target string
	var depth int
	cmd := &cobra.Command{
		Use:   "review-packet [path]",
		Short: "Build a DEC-08 4-part risky-change PR review packet across base..head",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pathArg := optionalPathArg(args, 0)
			if err := validateReviewPacketFormat(opts.format); err != nil {
				return err
			}
			printer := printReviewPacketText
			effectiveOpts := *opts
			switch strings.ToLower(strings.TrimSpace(opts.format)) {
			case "markdown", "md":
				printer = printReviewPacketMarkdown
				effectiveOpts.format = "text"
			}
			return runIntelCompile(cmd, pathArg, &effectiveOpts, func(c *intelligence.Compiler) (*intelligence.ReviewPacket, error) {
				return c.GetReviewPacket(baseRef, headRef, intelligence.ReviewPacketOptions{
					Target: target,
					Depth:  depth,
				})
			}, printer)
		},
	}
	cmd.Flags().StringVar(&baseRef, "base", "HEAD~1", "Base git ref to compare from")
	cmd.Flags().StringVar(&headRef, "head", "HEAD", "Head git ref to compare to")
	cmd.Flags().StringVar(&target, "target", "", "Optional target symbol, file, or flow override")
	cmd.Flags().IntVarP(&depth, "depth", "d", 2, "Traversal depth (1-6)")
	return cmd
}

type intelCacheStatsResult struct {
	CacheDir string `json:"cacheDir"`
	intelligence.CacheStats
}

type intelCacheClearResult struct {
	CacheDir      string `json:"cacheDir"`
	Cleared       bool   `json:"cleared"`
	EntriesBefore int    `json:"entriesBefore"`
}

func newIntelCacheCmd(opts *intelOptions) *cobra.Command {
	cacheCmd := &cobra.Command{
		Use:   "cache",
		Short: "Inspect or clear the local intelligence FileCache",
	}

	statsCmd := &cobra.Command{
		Use:   "stats [path]",
		Short: "Show statistics for the resolved intelligence FileCache",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateIntelOutputFormat(opts.format); err != nil {
				return err
			}
			cacheDir := resolveIntelCacheDir(resolveIntelCacheProject(opts.pathFlag, optionalPathArg(args, 0)), opts.cacheDir)
			var stats intelligence.CacheStats
			if _, err := os.Stat(filepath.Join(cacheDir, ".codegrapher-cache")); err == nil {
				fc, ferr := intelligence.NewFileCache(cacheDir)
				if ferr != nil {
					return fmt.Errorf("open intelligence cache %s: %w", cacheDir, ferr)
				}
				stats = fc.Stats()
			} else if !os.IsNotExist(err) {
				return fmt.Errorf("stat intelligence cache %s: %w", cacheDir, err)
			}

			res := intelCacheStatsResult{
				CacheDir:   cacheDir,
				CacheStats: stats,
			}
			out := cmd.OutOrStdout()
			if wantsJSON(opts.format, opts.jsonOut) {
				return json.EncodeIndent(out, res)
			}
			_, _ = fmt.Fprintf(out, "CacheDir:      %s\nEntries:       %d\nHits:          %d\nMisses:        %d\nInvalidations: %d\n",
				res.CacheDir, res.Entries, res.Hits, res.Misses, res.Invalidations)
			return nil
		},
	}

	clearCmd := &cobra.Command{
		Use:   "clear [path]",
		Short: "Clear cached entries from the resolved intelligence FileCache",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateIntelOutputFormat(opts.format); err != nil {
				return err
			}
			cacheDir := resolveIntelCacheDir(resolveIntelCacheProject(opts.pathFlag, optionalPathArg(args, 0)), opts.cacheDir)
			entriesBefore := 0
			if _, err := os.Stat(filepath.Join(cacheDir, ".codegrapher-cache")); err == nil {
				fc, ferr := intelligence.NewFileCache(cacheDir)
				if ferr != nil {
					return fmt.Errorf("open intelligence cache %s: %w", cacheDir, ferr)
				}
				entriesBefore = fc.Stats().Entries
				if cerr := fc.Clear(); cerr != nil {
					return fmt.Errorf("clear intelligence cache %s: %w", cacheDir, cerr)
				}
			} else if !os.IsNotExist(err) {
				return fmt.Errorf("stat intelligence cache %s: %w", cacheDir, err)
			}

			res := intelCacheClearResult{
				CacheDir:      cacheDir,
				Cleared:       true,
				EntriesBefore: entriesBefore,
			}
			out := cmd.OutOrStdout()
			if wantsJSON(opts.format, opts.jsonOut) {
				return json.EncodeIndent(out, res)
			}
			_, _ = fmt.Fprintf(out, "Cleared intelligence cache at %s (%d entries removed)\n", res.CacheDir, res.EntriesBefore)
			return nil
		},
	}

	cacheCmd.AddCommand(statsCmd, clearCmd)
	return cacheCmd
}

func optionalPathArg(args []string, idx int) string {
	if idx >= 0 && idx < len(args) {
		return args[idx]
	}
	return ""
}

func validateIntelOutputFormat(format string) error {
	switch format {
	case "", "text", "json":
		return nil
	default:
		return fmt.Errorf("invalid --format %q: must be text or json", format)
	}
}

func validateReviewPacketFormat(format string) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text", "json", "markdown", "md":
		return nil
	default:
		return fmt.Errorf("invalid --format %q: must be text, markdown, or json", format)
	}
}

func parseSharingScope(raw string) (intelligence.SharingScope, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return intelligence.ScopeRepository, nil
	}
	scope := intelligence.SharingScope(trimmed)
	switch scope {
	case intelligence.ScopeIndividual,
		intelligence.ScopeWorkspace,
		intelligence.ScopeRepository,
		intelligence.ScopeTeam,
		intelligence.ScopeOrganization,
		intelligence.ScopeSharedGroup,
		intelligence.ScopePublicCollective:
		return scope, nil
	default:
		return "", fmt.Errorf("invalid --scope %q: must be one of individual, workspace, repository, team, organization, shared_group, public_collective", raw)
	}
}

func resolveIntelCacheProject(pathFlag, pathArg string) string {
	var startArgs []string
	if pathFlag != "" {
		startArgs = []string{pathFlag}
	} else if pathArg != "" {
		startArgs = []string{pathArg}
	}
	return findNearestExisting(resolveExactArg(startArgs))
}

func resolveIntelCacheDir(projectPath, flagVal string) string {
	dir := strings.TrimSpace(flagVal)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv(intelCacheDirEnv))
	}
	if dir == "" {
		dir = filepath.Join(projectPath, ".codegraph", "intelligence-cache")
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

func runIntelCompile[T any](
	cmd *cobra.Command,
	pathArg string,
	opts *intelOptions,
	fn func(*intelligence.Compiler) (T, error),
	printText func(io.Writer, T),
) error {
	if err := validateIntelOutputFormat(opts.format); err != nil {
		return err
	}
	scope, err := parseSharingScope(opts.scope)
	if err != nil {
		return err
	}

	var startArgs []string
	if opts.pathFlag != "" {
		startArgs = []string{opts.pathFlag}
	} else if pathArg != "" {
		startArgs = []string{pathArg}
	}
	startPath := resolveExactArg(startArgs)
	projectPath := resolveArg(startArgs)
	if mismatch := indexer.DetectWorktreeIndexMismatch(startPath, projectPath); mismatch != nil {
		return fmt.Errorf("cannot read a different git worktree's index:\n%s", indexer.WorktreeMismatchWarning(*mismatch))
	}
	if !indexer.IsInitialized(projectPath) {
		return fmt.Errorf("CodeGraph not initialized in %s; run 'codegrapher init' there first", projectPath)
	}

	idx, _, err := openAnswer(cmd, projectPath, opts.refresh)
	if err != nil {
		return fmt.Errorf("open index: %w", err)
	}
	defer func() { _ = idx.Close() }()

	var cache intelligence.Cache
	if opts.noCache {
		cache = intelligence.NewMemoryCache()
	} else {
		cacheDir := resolveIntelCacheDir(projectPath, opts.cacheDir)
		fc, ferr := intelligence.NewFileCache(cacheDir)
		if ferr != nil {
			return fmt.Errorf("open intelligence cache %s: %w", cacheDir, ferr)
		}
		if opts.noCCI {
			cache = fc
		} else {
			cciCache, cerr := intelligence.NewCCICache(intelligence.CCICacheConfig{
				StoreDir:      opts.cciDir,
				LedgerPath:    opts.cciLedger,
				PrincipalID:   opts.principal,
				ProjectRoot:   projectPath,
				LocalFallback: fc,
			})
			if cerr != nil {
				return fmt.Errorf("open CCI cache: %w", cerr)
			}
			cache = cciCache
		}
	}

	fedReg, rerr := federation.NewRegistryFromFlags(opts.repos, os.Getenv(federation.EnvRepos))
	if rerr != nil {
		return fmt.Errorf("invalid --repos: %w", rerr)
	}

	comp := intelligence.NewMultiStoreCompiler(
		idx.Stores(),
		intelligence.WithProjectRoot(projectPath),
		intelligence.WithCache(cache),
		intelligence.WithSharingScope(scope),
		intelligence.WithFederationRegistry(fedReg),
		intelligence.WithCacheable(func() bool { return idx.check.Warning() == nil }),
	)

	res, err := fn(comp)
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	if wantsJSON(opts.format, opts.jsonOut) {
		return idx.encodeIndent(res)
	}
	printText(out, res)
	return nil
}

func printIntelNodeHeader(w io.Writer, node *intelligence.IntelligenceNode) {
	if node == nil {
		return
	}
	_, _ = fmt.Fprintf(w, "%s (%s)\n", node.Operation, node.Target)
	_, _ = fmt.Fprintf(w, "Summary:          %s\n", node.Summary)
	_, _ = fmt.Fprintf(w, "Layer:            %s\n", node.Layer)
	_, _ = fmt.Fprintf(w, "Authority:        %s\n", node.Authority)
	_, _ = fmt.Fprintf(w, "FreshnessDigest:  %s\n", node.FreshnessDigest)
	_, _ = fmt.Fprintf(w, "CacheHit:         %t\n", node.CacheHit)
	_, _ = fmt.Fprintf(w, "IndexStale:       %t\n", node.IndexStale)
}

func printIntelNodeFooter(w io.Writer, node *intelligence.IntelligenceNode) {
	if node == nil {
		return
	}
	_, _ = fmt.Fprintf(w, "EvidenceRefs (%d):\n", len(node.EvidenceRefs))
	if len(node.EvidenceRefs) == 0 {
		_, _ = fmt.Fprintln(w, "  (none)")
	} else {
		for _, ref := range node.EvidenceRefs {
			loc := ref.FilePath
			if ref.StartLine > 0 {
				loc = fmt.Sprintf("%s:%d-%d", ref.FilePath, ref.StartLine, ref.EndLine)
			}
			_, _ = fmt.Fprintf(w, "  - %s [%s]\n", loc, ref.Layer)
		}
	}

	_, _ = fmt.Fprintf(w, "ExpandableIDs (%d):\n", len(node.ExpandableIDs))
	if len(node.ExpandableIDs) == 0 {
		_, _ = fmt.Fprintln(w, "  (none)")
	} else {
		for _, id := range node.ExpandableIDs {
			_, _ = fmt.Fprintf(w, "  - %s\n", id)
		}
	}

	_, _ = fmt.Fprintf(w, "UncertaintyNotes (%d):\n", len(node.UncertaintyNotes))
	if len(node.UncertaintyNotes) == 0 {
		_, _ = fmt.Fprintln(w, "  (none)")
	} else {
		for _, note := range node.UncertaintyNotes {
			_, _ = fmt.Fprintf(w, "  - %s\n", note)
		}
	}
}

func printSymbolBriefText(w io.Writer, b *intelligence.SymbolBrief) {
	if b == nil {
		return
	}
	printIntelNodeHeader(w, b.Node)
	_, _ = fmt.Fprintf(w, "Symbol:           %s (%s) at %s:%d-%d\n", b.Symbol.Name, b.Symbol.Kind, b.Symbol.FilePath, b.Symbol.StartLine, b.Symbol.EndLine)
	if b.Symbol.Signature != "" {
		_, _ = fmt.Fprintf(w, "Signature:        %s\n", b.Symbol.Signature)
	}
	_, _ = fmt.Fprintf(w, "Callers/Callees:  %d callers, %d callees, %d linkedFlows, %d linkedSpecs\n",
		len(b.Callers), len(b.Callees), len(b.LinkedFlows), len(b.LinkedSpecs))
	printIntelNodeFooter(w, b.Node)
}

func printComponentBriefText(w io.Writer, b *intelligence.ComponentBrief) {
	if b == nil {
		return
	}
	printIntelNodeHeader(w, b.Node)
	_, _ = fmt.Fprintf(w, "Component:        %s (%d files, %d symbols, %d exported, %d internal)\n",
		b.Component, b.FileCount, b.SymbolCount, len(b.ExportedSymbols), b.InternalCount)
	_, _ = fmt.Fprintf(w, "Dependencies:     inbound=%d outbound=%d\n", len(b.InboundDeps), len(b.OutboundDeps))
	printIntelNodeFooter(w, b.Node)
}

func printArchitectureBriefText(w io.Writer, b *intelligence.ArchitectureBrief) {
	if b == nil {
		return
	}
	printIntelNodeHeader(w, b.Node)
	langs := make([]string, 0, len(b.Languages))
	for k, v := range b.Languages {
		langs = append(langs, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(langs)
	_, _ = fmt.Fprintf(w, "Graph Totals:     %d files, %d nodes, %d edges\n", b.TotalFiles, b.TotalNodes, b.TotalEdges)
	_, _ = fmt.Fprintf(w, "Languages:        %s\n", strings.Join(langs, ", "))
	_, _ = fmt.Fprintf(w, "Components:       %d\n", len(b.Components))
	printIntelNodeFooter(w, b.Node)
}

func printChangeImpactText(w io.Writer, imp *intelligence.ChangeImpact) {
	if imp == nil {
		return
	}
	printIntelNodeHeader(w, imp.Node)
	_, _ = fmt.Fprintf(w, "Depth:            %d (applied=%d, limitReached=%t)\n", imp.Depth, imp.AppliedDepth, imp.DepthLimitReached)
	_, _ = fmt.Fprintf(w, "Affected:         %d symbols across %d files (%d tests)\n", imp.TotalAffected, len(imp.AffectedFiles), len(imp.AffectedTests))
	_, _ = fmt.Fprintf(w, "RiskSummary:      %s\n", imp.RiskSummary)
	if len(imp.CrossRepoFlows) > 0 {
		_, _ = fmt.Fprintf(w, "CrossRepoFlows (%d):\n", len(imp.CrossRepoFlows))
		for _, cf := range imp.CrossRepoFlows {
			_, _ = fmt.Fprintf(w, "  - [%s] %s flow=%s pin=%s compatible=%t", cf.Direction, cf.Repo, cf.FlowID, cf.PinStatus.Status, cf.Compatible)
			if cf.Diagnostic != "" {
				_, _ = fmt.Fprintf(w, " (%s)", cf.Diagnostic)
			}
			_, _ = fmt.Fprintln(w)
		}
	}
	if len(imp.PinVerifications) > 0 {
		_, _ = fmt.Fprintf(w, "PinVerifications (%d):\n", len(imp.PinVerifications))
		for _, pst := range imp.PinVerifications {
			_, _ = fmt.Fprintf(w, "  - %s pin=%s status=%s", pst.Repo, pst.ExpectedPin, pst.Status)
			if pst.Reason != "" {
				_, _ = fmt.Fprintf(w, ": %s", pst.Reason)
			}
			_, _ = fmt.Fprintln(w)
		}
	}
	printIntelNodeFooter(w, imp.Node)
}

func printTaskContextText(w io.Writer, tc *intelligence.TaskContext) {
	if tc == nil {
		return
	}
	printIntelNodeHeader(w, tc.Node)
	_, _ = fmt.Fprintf(w, "BudgetTokens:     %d\n", tc.BudgetTokens)
	_, _ = fmt.Fprintf(w, "SelectedSymbols:  %d (flows=%d, specs=%d, omitted=%d)\n",
		len(tc.SelectedSymbols), len(tc.RelatedFlows), len(tc.RelatedSpecs), len(tc.Omitted))
	for _, s := range tc.SelectedSymbols {
		_, _ = fmt.Fprintf(w, "  * %s (%s) — %s:%d\n", s.Symbol.Name, s.Symbol.Kind, s.Symbol.FilePath, s.Symbol.StartLine)
	}
	printIntelNodeFooter(w, tc.Node)
}

func printExpandedNodeText(w io.Writer, exp *intelligence.ExpandedNode) {
	if exp == nil {
		return
	}
	printIntelNodeHeader(w, exp.Node)
	_, _ = fmt.Fprintf(w, "Target:           %s (%s) at %s:%d-%d\n", exp.Target.Name, exp.Target.Kind, exp.Target.FilePath, exp.Target.StartLine, exp.Target.EndLine)
	_, _ = fmt.Fprintf(w, "Edges:            %d incoming, %d outgoing\n", len(exp.Incoming), len(exp.Outgoing))
	printIntelNodeFooter(w, exp.Node)
}

func printReviewPacketMarkdown(w io.Writer, pkt *intelligence.ReviewPacket) {
	if pkt == nil {
		return
	}
	_, _ = io.WriteString(w, intelligence.FormatReviewPacketMarkdown(pkt))
}

func printReviewPacketText(w io.Writer, pkt *intelligence.ReviewPacket) {
	if pkt == nil {
		return
	}
	printIntelNodeHeader(w, pkt.Node)
	_, _ = fmt.Fprintf(w, "Range:            %s (%s) .. %s (%s) dirty=%t\n",
		pkt.BaseRef, pkt.BaseSHA, pkt.HeadRef, pkt.HeadSHA, pkt.GitDirty)
	_, _ = fmt.Fprintf(w, "ChangedFiles:     %d\n", len(pkt.ChangedFiles))
	_, _ = fmt.Fprintf(w, "Part1 Impact:     syntactic=%d structural=%d contractual=%d behavioral=%d meaning=%d boundaries=%d\n",
		len(pkt.Impact.Levels.Syntactic), len(pkt.Impact.Levels.Structural),
		len(pkt.Impact.Levels.Contractual), len(pkt.Impact.Levels.Behavioral),
		len(pkt.Impact.Levels.Meaning), len(pkt.Impact.CoverageBoundaries))
	_, _ = fmt.Fprintf(w, "Part2 Contracts:  flows=%d specs=%d meaning=%d crossRepo=%d pins=%d\n",
		len(pkt.Contracts.FlowDiffs), len(pkt.Contracts.SpecDiffs),
		len(pkt.Contracts.MeaningDiffs), len(pkt.Contracts.CrossRepoFlows),
		len(pkt.Contracts.PinVerifications))
	_, _ = fmt.Fprintf(w, "Part3 Rehearse:   status=%s discovered=%d matched=%d\n",
		pkt.Rehearse.OverallStatus, len(pkt.Rehearse.DiscoveredFiles), len(pkt.Rehearse.MatchedScenarios))
	_, _ = fmt.Fprintf(w, "Part4 Gaps:       unverifiedFiles=%d unverifiedSymbols=%d unapprovedAI=%d assumptions=%d\n",
		len(pkt.UnknownsAndGaps.UnverifiedModifiedFiles), len(pkt.UnknownsAndGaps.UnverifiedSymbols),
		len(pkt.UnknownsAndGaps.UnapprovedAIFindings), len(pkt.UnknownsAndGaps.ImplicitAssumptions))
	for _, step := range pkt.UnknownsAndGaps.RecommendedNextSteps {
		_, _ = fmt.Fprintf(w, "  Next: %s\n", step)
	}
	printIntelNodeFooter(w, pkt.Node)
}
