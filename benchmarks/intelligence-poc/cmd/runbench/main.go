package main

import (
	"fmt"
	"os"
	"path/filepath"

	poc "github.com/specscore/codegrapher/benchmarks/intelligence-poc"
)

func main() {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "getwd: %v\n", err)
		os.Exit(1)
	}
	root := findRepoRoot(cwd)
	targets := poc.DefaultTargets(root)

	rep, err := poc.RunAll(root, targets)
	if err != nil {
		fmt.Fprintf(os.Stderr, "runbench failed: %v\n", err)
		os.Exit(1)
	}

	outDir := filepath.Join(root, "benchmarks", "intelligence-poc")
	if err := poc.WriteArtifacts(outDir, rep); err != nil {
		fmt.Fprintf(os.Stderr, "write artifacts: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Generated %s and %s\n",
		filepath.Join(outDir, "report.json"),
		filepath.Join(outDir, "REPORT.md"))
	for _, cb := range rep.Codebases {
		fmt.Printf("  codebase=%s files=%d nodes=%d edges=%d avgCompaction=%.2fx reduction=%.1f%% warmHit=%.0f%% invalidation=%.0f%%\n",
			cb.Name, cb.IndexedFiles, cb.IndexedNodes, cb.IndexedEdges,
			cb.AvgCompactionRatio, cb.AvgTokenReductionPct,
			cb.WarmCacheHitRate*100, cb.InvalidationCheck.InvalidationAccuracy*100)
	}
	fmt.Printf("  semantic cases=%d TP=%d TN=%d FP=%d FN=%d precision=%.2f%% recall=%.2f%%\n",
		rep.SemanticBenchmark.TotalCases,
		rep.SemanticBenchmark.TruePositives, rep.SemanticBenchmark.TrueNegatives,
		rep.SemanticBenchmark.FalsePositives, rep.SemanticBenchmark.FalseNegatives,
		rep.SemanticBenchmark.Precision*100, rep.SemanticBenchmark.Recall*100)
}

func findRepoRoot(start string) string {
	dir := start
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return start
		}
		dir = parent
	}
}
