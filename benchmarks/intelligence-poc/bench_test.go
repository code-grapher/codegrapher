package poc

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestSemanticImpactCorpusBenchmark(t *testing.T) {
	root := repoRoot(t)
	corpusDir := filepath.Join(root, "benchmarks", "intelligence-poc", "corpus")

	rep, err := RunSemanticBenchmark(corpusDir)
	if err != nil {
		t.Fatalf("RunSemanticBenchmark: %v", err)
	}
	if rep.PositiveCases != 9 {
		t.Fatalf("PositiveCases = %d, want 9 (all 9 §14.4 classes)", rep.PositiveCases)
	}
	if rep.NegativeControl < 4 {
		t.Fatalf("NegativeControls = %d, want >= 4", rep.NegativeControl)
	}
	for _, c := range rep.Cases {
		if !c.Passed {
			t.Errorf("case %s (%s) failed: verdict=%s breaks=%d assumptions=%d dims=%v",
				c.ID, c.Class, c.Verdict, c.ActualCriticalBreaks, c.ActualAssumptions, c.ActualDimensions)
		}
		if !c.DisclaimerPresent {
			t.Errorf("case %s missing explicit static-analysis non-proof disclaimer", c.ID)
		}
	}
	if rep.Precision != 1.0 || rep.Recall != 1.0 {
		t.Fatalf("Precision=%.3f Recall=%.3f (FP=%d FN=%d), want 1.000/1.000",
			rep.Precision, rep.Recall, rep.FalsePositives, rep.FalseNegatives)
	}
}

func TestCodebaseContextCompactionAndInvalidation(t *testing.T) {
	root := repoRoot(t)
	targets := DefaultTargets(root)
	if len(targets) == 0 {
		t.Fatal("no benchmark targets resolved")
	}
	for _, tgt := range targets {
		t.Run(tgt.Name, func(t *testing.T) {
			cb, err := RunCodebaseBenchmark(tgt)
			if err != nil {
				t.Fatalf("RunCodebaseBenchmark(%s): %v", tgt.Name, err)
			}
			if cb.WarmCacheHitRate != 1.0 {
				t.Errorf("WarmCacheHitRate = %.2f, want 1.0", cb.WarmCacheHitRate)
			}
			if cb.InvalidationCheck.InvalidationAccuracy != 1.0 {
				t.Errorf("InvalidationAccuracy = %.2f (%+v), want 1.0", cb.InvalidationCheck.InvalidationAccuracy, cb.InvalidationCheck)
			}
			if cb.AvgCompactionRatio <= 1.0 {
				t.Errorf("AvgCompactionRatio = %.2f, want > 1.0", cb.AvgCompactionRatio)
			}
		})
	}
}

func TestS1RealEditInvalidationStress_Fast(t *testing.T) {
	root := repoRoot(t)
	res, err := RunS1InvalidationBenchmark(root, DefaultS1Seed, 5)
	if err != nil {
		t.Fatalf("RunS1InvalidationBenchmark(N=5): %v", err)
	}
	if res.EditsExecuted != 5 || res.SyncCalls != 5 {
		t.Fatalf("unexpected edits/syncs: %+v", res)
	}
	if res.StaleHits != 0 {
		t.Fatalf("expected 0 stale hits, got %d: %v", res.StaleHits, res.StaleHitDetails)
	}
	if res.FreshVerifyChecks == 0 || res.UnrelatedBriefRetentionRate <= 0 {
		t.Fatalf("expected positive fresh verify checks and retention rate, got %+v", res)
	}
	if !res.CCIStoreVerified || res.CCILedgerEntries == 0 {
		t.Fatalf("expected CCI store and ledger verification, got %+v", res)
	}
}

func BenchmarkColdVsWarmSymbolBrief(b *testing.B) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		b.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	// Index a compact slice (openflange + model + intelligence) into temp dir for fast setup.
	tmpDir := b.TempDir()
	for _, dir := range []string{"model", "openflange", "intelligence"} {
		for _, rel := range indexer.ScanDirectory(filepath.Join(root, dir)) {
			src := filepath.Join(root, dir, filepath.FromSlash(rel))
			dst := filepath.Join(tmpDir, dir, filepath.FromSlash(rel))
			if _, err := copyFileBytes(src, dst); err != nil {
				b.Fatal(err)
			}
		}
	}
	idx, res, err := indexer.Init(tmpDir, indexer.Options{})
	if err != nil || !res.Success {
		b.Fatalf("Init: %v %+v", err, res.Errors)
	}
	defer func() { _ = idx.Close() }()

	b.Run("cold", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			c := intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(tmpDir))
			if _, err := c.GetSymbolBrief("AnalyzeFlowCompatibility"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("warm", func(b *testing.B) {
		c := intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(tmpDir))
		if _, err := c.GetSymbolBrief("AnalyzeFlowCompatibility"); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			br, err := c.GetSymbolBrief("AnalyzeFlowCompatibility")
			if err != nil || !br.Node.CacheHit {
				b.Fatalf("expected warm hit, got err=%v hit=%v", err, br != nil && br.Node.CacheHit)
			}
		}
	})
}
