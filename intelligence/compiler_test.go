package intelligence

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/openflange"
	"github.com/specscore/codegrapher/resolve"
	"github.com/specscore/codegrapher/store"
)

func buildTestGraph(t *testing.T) (dir string, s *store.Store) {
	t.Helper()
	dir = t.TempDir()
	s, err := store.Initialize(filepath.Join(dir, store.DatabaseFilename))
	if err != nil {
		t.Fatalf("store init: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	files := []struct {
		rel     string
		lang    model.Language
		content string
	}{
		{
			rel:  "billing/calc.go",
			lang: model.LangGo,
			content: `package billing

// openflange:produces billing-flow::ingestor.outputs.events
func ComputeTotal(cents int) int {
	return applyRounding(cents)
}

func UnrelatedHelper() string {
	return "ok"
}
`,
		},
		{
			rel:  "billing/round.go",
			lang: model.LangGo,
			content: `package billing

func applyRounding(v int) int {
	return v
}
`,
		},
		{
			rel:  "billing/calc_test.go",
			lang: model.LangGo,
			content: `package billing

import "testing"

func TestComputeTotal(t *testing.T) {
	if ComputeTotal(10) != 10 {
		t.Fatal("bad")
	}
}
`,
		},
		{
			rel:  "flows/billing.flow.yaml",
			lang: model.LangOpenFlange,
			content: `spec: openflange.org/flow/v0.1
id: billing-flow
provenance: declared
nodes:
  ingestor:
    pipe: billing-ingestor
    outputs:
      events:
        guarantees:
          units: cents
          rounding: half_up
  biller:
    pipe: invoice-biller
    inputs:
      events:
        from: ingestor.outputs.events
        expectations:
          units: cents
          rounding: half_up
`,
		},
	}

	for _, f := range files {
		full := filepath.Join(dir, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(f.content), 0o644); err != nil {
			t.Fatalf("write %s: %v", f.rel, err)
		}
		res, err := extract.ExtractFile(f.rel, []byte(f.content), f.lang)
		if err != nil {
			t.Fatalf("extract %s: %v", f.rel, err)
		}
		if err := s.UpsertFile(model.FileRecord{
			Path:        f.rel,
			ContentHash: sha256Hex([]byte(f.content)),
			Language:    f.lang,
			Size:        int64(len(f.content)),
		}); err != nil {
			t.Fatalf("UpsertFile %s: %v", f.rel, err)
		}
		if err := s.InsertNodes(res.Nodes); err != nil {
			t.Fatalf("InsertNodes: %v", err)
		}
		if err := s.InsertEdges(res.Edges); err != nil {
			t.Fatalf("InsertEdges: %v", err)
		}
		if err := s.InsertUnresolvedRefs(res.UnresolvedReferences); err != nil {
			t.Fatalf("InsertUnresolvedRefs: %v", err)
		}
	}

	if _, err := resolve.Resolve(s, dir); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return dir, s
}

func TestProgressiveOperationsAndDefaults(t *testing.T) {
	dir, s := buildTestGraph(t)
	c := NewCompiler(s, WithProjectRoot(dir))

	sb, err := c.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatalf("GetSymbolBrief: %v", err)
	}
	if sb.Node.Layer != LayerDerivedIntelligence || sb.Node.Authority != AuthorityDerived {
		t.Errorf("unexpected layer/authority: %s/%s", sb.Node.Layer, sb.Node.Authority)
	}
	if sb.Node.SharingScope != ScopeRepository || !IsPrivateScope(sb.Node.SharingScope) {
		t.Errorf("SharingScope = %q, want private repository default", sb.Node.SharingScope)
	}
	if len(sb.Callees) == 0 || sb.Callees[0].Name != "applyRounding" {
		t.Errorf("expected applyRounding callee, got %+v", sb.Callees)
	}
	if len(sb.LinkedFlows) == 0 {
		t.Errorf("expected linked OpenFlange port/flow on ComputeTotal, got none")
	}
	if len(sb.Node.ExpandableIDs) == 0 {
		t.Error("expected ExpandableIDs for progressive drill-down")
	}

	cb, err := c.GetComponentBrief("billing")
	if err != nil {
		t.Fatalf("GetComponentBrief: %v", err)
	}
	if cb.FileCount != 3 {
		t.Errorf("ComponentBrief FileCount = %d, want 3", cb.FileCount)
	}

	ab, err := c.GetArchitectureBrief()
	if err != nil {
		t.Fatalf("GetArchitectureBrief: %v", err)
	}
	if ab.TotalFiles != 4 || len(ab.OpenFlangeFlows) == 0 {
		t.Errorf("ArchitectureBrief files=%d flows=%d", ab.TotalFiles, len(ab.OpenFlangeFlows))
	}

	imp, err := c.GetChangeImpact("applyRounding", 2)
	if err != nil {
		t.Fatalf("GetChangeImpact: %v", err)
	}
	if len(imp.Levels.Structural) == 0 {
		t.Errorf("expected structural impact on ComputeTotal, got %+v", imp.Levels)
	}
	if len(imp.AffectedTests) == 0 {
		t.Errorf("expected TestComputeTotal in AffectedTests, got %+v", imp.AffectedTests)
	}

	tc, err := c.GetTaskContext("ComputeTotal", 2000)
	if err != nil {
		t.Fatalf("GetTaskContext: %v", err)
	}
	if len(tc.SelectedSymbols) == 0 {
		t.Fatal("expected selected symbols in TaskContext")
	}

	exp, err := c.ExpandContextNode(sb.Node.ExpandableIDs[0])
	if err != nil {
		t.Fatalf("ExpandContextNode: %v", err)
	}
	if exp.Node.Layer != LayerDeterministicGraph || exp.FullSource == "" {
		t.Errorf("ExpandContextNode layer=%s fullSource=%q", exp.Node.Layer, exp.FullSource)
	}
}

func TestDependencyAwareCacheInvalidationAndJSONPersistence(t *testing.T) {
	dir, s := buildTestGraph(t)
	cacheDir := filepath.Join(dir, ".cache-intel")
	fc, err := NewFileCache(cacheDir)
	if err != nil {
		t.Fatalf("NewFileCache: %v", err)
	}
	c := NewCompiler(s, WithProjectRoot(dir), WithCache(fc))

	// Cold compile of ComputeTotal (in billing/calc.go, depends on billing/round.go).
	b1, err := c.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatalf("GetSymbolBrief cold: %v", err)
	}
	if b1.Node.CacheHit {
		t.Fatal("cold compile must have CacheHit=false")
	}
	// Also warm UnrelatedHelper (no dependency on billing/round.go).
	u1, err := c.GetSymbolBrief("UnrelatedHelper")
	if err != nil {
		t.Fatalf("GetSymbolBrief unrelated: %v", err)
	}
	if u1.Node.CacheHit {
		t.Fatal("unrelated cold compile must have CacheHit=false")
	}

	// Warm hit check when nothing changed.
	b2, err := c.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatalf("GetSymbolBrief warm: %v", err)
	}
	if !b2.Node.CacheHit || b2.Node.FreshnessDigest != b1.Node.FreshnessDigest {
		t.Fatalf("expected warm CacheHit=true with matching digest; got hit=%v", b2.Node.CacheHit)
	}

	// Mutate UPSTREAM dependency billing/round.go on disk WITHOUT touching billing/calc.go!
	roundPath := filepath.Join(dir, "billing", "round.go")
	if err := os.WriteFile(roundPath, []byte("package billing\n\nfunc applyRounding(v int) int { return v + 1 }\n"), 0o644); err != nil {
		t.Fatalf("modify upstream dep: %v", err)
	}

	// Dependent ComputeTotal MUST invalidate automatically!
	b3, err := c.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatalf("GetSymbolBrief after upstream change: %v", err)
	}
	if b3.Node.CacheHit {
		t.Fatal("ComputeTotal brief MUST invalidate when upstream billing/round.go changed")
	}
	if b3.Node.FreshnessDigest == b1.Node.FreshnessDigest {
		t.Fatal("FreshnessDigest MUST change after upstream dependency change")
	}

	// UnrelatedHelper MUST still hit cache!
	u2, err := c.GetSymbolBrief("UnrelatedHelper")
	if err != nil {
		t.Fatalf("GetSymbolBrief unrelated after change: %v", err)
	}
	if !u2.Node.CacheHit {
		t.Fatal("UnrelatedHelper MUST remain cached when only billing/round.go changed")
	}

	// Verify MemoryCache JSON persistence round-trip after re-indexing billing/round.go cleanly.
	updatedRound := "package billing\n\nfunc applyRounding(v int) int { return v + 1 }\n"
	_ = s.UpsertFile(model.FileRecord{Path: "billing/round.go", ContentHash: sha256Hex([]byte(updatedRound)), Language: model.LangGo, Size: int64(len(updatedRound))})
	mem := NewMemoryCache()
	mc := NewCompiler(s, WithProjectRoot(dir), WithCache(mem))
	if _, err := mc.GetSymbolBrief("ComputeTotal"); err != nil {
		t.Fatal(err)
	}
	jsonPath := filepath.Join(dir, "mem-cache.json")
	if err := mem.SaveFile(jsonPath); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}
	mem2 := NewMemoryCache()
	if err := mem2.LoadFile(jsonPath); err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	mc2 := NewCompiler(s, WithProjectRoot(dir), WithCache(mem2))
	hit, err := mc2.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatal(err)
	}
	if !hit.Node.CacheHit {
		t.Error("expected CacheHit=true after loading JSON cache artifact")
	}
	if hit.Node.FreshnessDigest == "" || len(hit.Node.DependencyHashes) == 0 {
		t.Error("expected persisted DependencyHashes and FreshnessDigest")
	}
}

func TestGetChangeImpactIncludesContractualAndSemanticLevels(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Initialize(filepath.Join(dir, store.DatabaseFilename))
	if err != nil {
		t.Fatalf("store init: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	flowYAML := `spec: openflange.org/flow/v0.1
id: payout-flow
provenance: proposed
nodes:
  calc:
    pipe: payout-calc
    outputs:
      payouts:
        guarantees:
          units: eur
          rounding: bankers
  ledger:
    pipe: ledger-writer
    inputs:
      payouts:
        from: calc.outputs.payouts
        expectations:
          units: cents
          rounding: half_up
`
	specMD := `---
format: https://specscore.org/feature-specification
status: Draft
---
# Feature: Payouts

**Status:** Draft
`
	goSrc := `package payout

// specscore:implements spec/features/payouts/README.md
// openflange:produces payout-flow::calc.outputs.payouts
func EmitPayout() {}
`

	items := []struct {
		rel  string
		lang model.Language
		body string
	}{
		{"spec/features/payouts/README.md", model.LangSpecsCore, specMD},
		{"flows/payout.flow.yaml", model.LangOpenFlange, flowYAML},
		{"payout/emit.go", model.LangGo, goSrc},
	}
	for _, it := range items {
		full := filepath.Join(dir, filepath.FromSlash(it.rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(it.body), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := extract.ExtractFile(it.rel, []byte(it.body), it.lang)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.UpsertFile(model.FileRecord{Path: it.rel, ContentHash: sha256Hex([]byte(it.body)), Language: it.lang, Size: int64(len(it.body))})
		_ = s.InsertNodes(res.Nodes)
		_ = s.InsertEdges(res.Edges)
		_ = s.InsertUnresolvedRefs(res.UnresolvedReferences)
	}
	if _, err := resolve.Resolve(s, dir); err != nil {
		t.Fatal(err)
	}

	c := NewCompiler(s, WithProjectRoot(dir))
	imp, err := c.GetChangeImpact("EmitPayout", 2)
	if err != nil {
		t.Fatalf("GetChangeImpact: %v", err)
	}
	if len(imp.Levels.Syntactic) == 0 {
		t.Error("expected level-1 syntactic impact")
	}
	if len(imp.Levels.Contractual) < 2 {
		t.Errorf("expected >= 2 level-3 contractual breaks (units + rounding), got %+v", imp.Levels.Contractual)
	}
}

func TestWave3CacheIsolationSnapshotFreshnessAndHomonyms(t *testing.T) {
	// 1. FileCache.Clear preserves unrelated JSON files in cache root dir.
	dir, s := buildTestGraph(t)
	cacheRoot := t.TempDir()
	sentinelPath := filepath.Join(cacheRoot, "package.json")
	if err := os.WriteFile(sentinelPath, []byte(`{"name":"preserve-me"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fc, err := NewFileCache(cacheRoot)
	if err != nil {
		t.Fatal(err)
	}
	c := NewCompiler(s, WithProjectRoot(dir), WithCache(fc))
	if _, err := c.GetSymbolBrief("ComputeTotal"); err != nil {
		t.Fatal(err)
	}
	if err := fc.Clear(); err != nil {
		t.Fatalf("FileCache.Clear: %v", err)
	}
	if _, err := os.Stat(sentinelPath); err != nil {
		t.Fatalf("FileCache.Clear deleted unrelated package.json: %v", err)
	}

	// 2. Build tag change invalidates cached brief over shared FileCache.
	c1 := NewCompiler(s, WithProjectRoot(dir), WithCache(fc), WithBuildTags("prod"))
	bProd, err := c1.GetSymbolBrief("ComputeTotal")
	if err != nil || bProd.Node.CacheHit {
		t.Fatalf("expected cold miss for prod tags, err=%v", err)
	}
	c2 := NewCompiler(s, WithProjectRoot(dir), WithCache(fc), WithBuildTags("debug"))
	bDebug, err := c2.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatal(err)
	}
	if bDebug.Node.CacheHit || bDebug.Node.SnapshotDigest == bProd.Node.SnapshotDigest {
		t.Fatalf("build tag change must invalidate cache and alter SnapshotDigest")
	}

	// 3. Adding a new caller in a newly indexed file invalidates SnapshotDigest.
	newCaller := `package billing
func NewCaller() int { return ComputeTotal(5) }
`
	newRel := "billing/new_caller.go"
	if err := os.WriteFile(filepath.Join(dir, "billing", "new_caller.go"), []byte(newCaller), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := extract.ExtractFile(newRel, []byte(newCaller), model.LangGo)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.UpsertFile(model.FileRecord{Path: newRel, ContentHash: sha256Hex([]byte(newCaller)), Language: model.LangGo, Size: int64(len(newCaller))})
	_ = s.InsertNodes(res.Nodes)
	_ = s.InsertEdges(res.Edges)
	_ = s.InsertUnresolvedRefs(res.UnresolvedReferences)
	_, _ = resolve.Resolve(s, dir)

	bAfterCaller, err := c2.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatal(err)
	}
	if bAfterCaller.Node.CacheHit {
		t.Fatal("adding indexed caller file MUST invalidate GetSymbolBrief cache")
	}

	// 4. Deleting dependency file on disk MUST invalidate cache (no fallback to stale store hash).
	if err := os.Remove(filepath.Join(dir, "billing", "round.go")); err != nil {
		t.Fatal(err)
	}
	bAfterDelete, err := c2.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatal(err)
	}
	if bAfterDelete.Node.CacheHit {
		t.Fatal("deleting dependency file on disk MUST invalidate cache")
	}

	// 5. GetTaskContext resolves homonymous symbols by exact node ID (no collision).
	dir2 := t.TempDir()
	s2, err := store.Initialize(filepath.Join(dir2, store.DatabaseFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	for _, item := range []struct {
		rel  string
		body string
	}{
		{"alpha/work.go", "package alpha\n\nfunc SharedProcessTask() int { return 1 }\n"},
		{"beta/work.go", "package beta\n\nfunc SharedProcessTask() int { return 2 }\n"},
	} {
		full := filepath.Join(dir2, filepath.FromSlash(item.rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(item.body), 0o644)
		r, err := extract.ExtractFile(item.rel, []byte(item.body), model.LangGo)
		if err != nil {
			t.Fatal(err)
		}
		_ = s2.UpsertFile(model.FileRecord{Path: item.rel, ContentHash: sha256Hex([]byte(item.body)), Language: model.LangGo, Size: int64(len(item.body))})
		_ = s2.InsertNodes(r.Nodes)
		_ = s2.InsertEdges(r.Edges)
	}
	cHom := NewCompiler(s2, WithProjectRoot(dir2))
	tc, err := cHom.GetTaskContext("SharedProcessTask", 8000)
	if err != nil {
		t.Fatal(err)
	}
	seenIDs := map[string]bool{}
	for _, sb := range tc.SelectedSymbols {
		seenIDs[sb.Symbol.ID] = true
	}
	if len(seenIDs) < 2 {
		t.Fatalf("expected 2 distinct homonymous symbol briefs in GetTaskContext, got %d (%+v)", len(seenIDs), seenIDs)
	}

	// 6. GetChangeImpact surfaces broken OpenFlange YAML cleanly instead of ignoring errors.
	brokenYAML := "spec: openflange.org/flow/v0.1\nbad: [unclosed\n"
	if err := os.WriteFile(filepath.Join(dir, "flows", "billing.flow.yaml"), []byte(brokenYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	impBroken, err := c2.GetChangeImpact("ComputeTotal", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(impBroken.Levels.Contractual) == 0 || len(impBroken.Node.UncertaintyNotes) < 2 {
		t.Fatalf("expected broken OpenFlange flow parse error to surface in Contractual/UncertaintyNotes, got %+v / %v", impBroken.Levels.Contractual, impBroken.Node.UncertaintyNotes)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func indexFixtureFiles(t *testing.T, root string, s *store.Store, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := extract.ExtractFile(rel, []byte(body), model.LangGo)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertFile(model.FileRecord{Path: rel, ContentHash: sha256Hex([]byte(body)), Language: model.LangGo, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertNodes(res.Nodes); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertEdges(res.Edges); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertUnresolvedRefs(res.UnresolvedReferences); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolve.Resolve(s, root); err != nil {
		t.Fatal(err)
	}
}

func TestHardenedIntelligenceSoundnessAndCrossWorktree(t *testing.T) {
	// 1. Cross-worktree cache reuse + FileCache 0o700/0o600 permissions + scope-independent FreshnessDigest.
	sharedCacheDir := t.TempDir()
	fc, err := NewFileCache(sharedCacheDir)
	if err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(filepath.Join(sharedCacheDir, fileCacheSubdir))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("cache dir perm = %o, want 0700", dirInfo.Mode().Perm())
	}

	fixtures := map[string]string{
		"pkg/core.go":  "package pkg\n\nfunc Helper(x int) int { return x + 1 }\n\nfunc Compute(x int) int { return Helper(x) * 2 }\n",
		"pkg/other.go": "package pkg\n\nfunc Unrelated() int { return 42 }\n",
	}
	wtA := t.TempDir()
	sA, err := store.Initialize(filepath.Join(wtA, store.DatabaseFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sA.Close() })
	indexFixtureFiles(t, wtA, sA, fixtures)

	wtB := t.TempDir()
	sB, err := store.Initialize(filepath.Join(wtB, store.DatabaseFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sB.Close() })
	indexFixtureFiles(t, wtB, sB, fixtures)

	cA := NewCompiler(sA, WithProjectRoot(wtA), WithCache(fc), WithSharingScope(ScopeWorkspace))
	bA, err := cA.GetSymbolBrief("Compute")
	if err != nil {
		t.Fatal(err)
	}
	if bA.Node.CacheHit || bA.Node.IndexStale {
		t.Fatalf("expected cold fresh brief from wtA, got CacheHit=%v IndexStale=%v", bA.Node.CacheHit, bA.Node.IndexStale)
	}
	// Verify written cache file permission is 0o600.
	entries, err := os.ReadDir(filepath.Join(sharedCacheDir, fileCacheSubdir))
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected cache file written: err=%v count=%d", err, len(entries))
	}
	fInfo, err := entries[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if fInfo.Mode().Perm() != 0o600 {
		t.Fatalf("cache file perm = %o, want 0600", fInfo.Mode().Perm())
	}

	cB := NewCompiler(sB, WithProjectRoot(wtB), WithCache(fc), WithSharingScope(ScopeWorkspace))
	bB, err := cB.GetSymbolBrief("Compute")
	if err != nil {
		t.Fatal(err)
	}
	if !bB.Node.CacheHit {
		t.Fatalf("expected cross-worktree cache hit from wtB sharing FileCache with wtA, got CacheHit=false")
	}
	if bA.Node.FreshnessDigest != bB.Node.FreshnessDigest {
		t.Fatalf("cross-worktree FreshnessDigest mismatch: %s vs %s", bA.Node.FreshnessDigest, bB.Node.FreshnessDigest)
	}

	// Verify FreshnessDigest is independent of SharingScope.
	cOrg := NewCompiler(sA, WithProjectRoot(wtA), WithSharingScope(ScopeOrganization))
	bOrg, err := cOrg.GetSymbolBrief("Compute")
	if err != nil {
		t.Fatal(err)
	}
	if bOrg.Node.FreshnessDigest != bA.Node.FreshnessDigest {
		t.Fatalf("FreshnessDigest depended on sharingScope: workspace=%s vs org=%s", bA.Node.FreshnessDigest, bOrg.Node.FreshnessDigest)
	}

	// 2. Stale disk-vs-index sets IndexStale=true and MUST NOT cache the stale brief.
	if err := fc.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := cA.GetSymbolBrief("Unrelated"); err != nil {
		t.Fatal(err)
	}
	// Warm Unrelated first then clear and test stale Compute compilation.
	if err := fc.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtA, "pkg/core.go"), []byte("package pkg\n\nfunc Helper(x int) int { return x + 99 }\n\nfunc Compute(x int) int { return Helper(x) * 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bStale, err := cA.GetSymbolBrief("Compute")
	if err != nil {
		t.Fatal(err)
	}
	if !bStale.Node.IndexStale {
		t.Fatalf("expected IndexStale=true when disk differs from store")
	}
	if stats := fc.Stats(); stats.Entries != 0 {
		t.Fatalf("stale brief must NOT be stored in cache, got Entries=%d", stats.Entries)
	}

	// Re-index clean file so store matches disk again.
	indexFixtureFiles(t, wtA, sA, map[string]string{
		"pkg/core.go": "package pkg\n\nfunc Helper(x int) int { return x + 99 }\n\nfunc Compute(x int) int { return Helper(x) * 2 }\n",
	})

	// 3. New caller added & re-indexed invalidates Compute via neighborhood digest while preserving Unrelated cache hit.
	if _, err := cA.GetSymbolBrief("Compute"); err != nil {
		t.Fatal(err)
	}
	if _, err := cA.GetSymbolBrief("Unrelated"); err != nil {
		t.Fatal(err)
	}
	uWarm, err := cA.GetSymbolBrief("Unrelated")
	if err != nil || !uWarm.Node.CacheHit {
		t.Fatalf("expected Unrelated cache hit before new caller edit, got hit=%v err=%v", uWarm.Node.CacheHit, err)
	}
	indexFixtureFiles(t, wtA, sA, map[string]string{
		"pkg/new_caller.go": "package pkg\n\nfunc NewCaller() int { return Compute(10) }\n",
	})
	bAfterCaller, err := cA.GetSymbolBrief("Compute")
	if err != nil {
		t.Fatal(err)
	}
	if bAfterCaller.Node.CacheHit {
		t.Fatalf("expected Compute cache invalidation after indexing new caller NewCaller")
	}
	if len(bAfterCaller.Callers) == 0 {
		t.Fatalf("expected NewCaller in refreshed Compute brief callers")
	}
	uAfterCaller, err := cA.GetSymbolBrief("Unrelated")
	if err != nil {
		t.Fatal(err)
	}
	if !uAfterCaller.Node.CacheHit {
		t.Fatalf("expected Unrelated to remain a warm cache hit after unrelated new caller index")
	}

	// 4. GetChangeImpact exposes DepthLimitReached, TotalAffected, Truncated, and ambiguous Alternatives.
	wtAmb := t.TempDir()
	sAmb, err := store.Initialize(filepath.Join(wtAmb, store.DatabaseFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sAmb.Close() })
	ambFixtures := map[string]string{
		"alpha/h.go": "package alpha\n\nfunc SharedOp() int { return 1 }\n\nfunc DepthLeaf() int { return 1 }\nfunc Call1() int { return DepthLeaf() }\nfunc Call2() int { return Call1() }\n",
		"beta/h.go":  "package beta\n\nfunc SharedOp() int { return 2 }\n",
	}
	// Also test TotalAffected/Truncated >50 callers on BigLeaf.
	var manyCallers string
	manyCallers = "package alpha\n\nfunc BigLeaf() int { return 1 }\n"
	for i := 0; i < 55; i++ {
		manyCallers += fmt.Sprintf("func Caller%02d() int { return BigLeaf() }\n", i)
	}
	ambFixtures["alpha/many.go"] = manyCallers
	indexFixtureFiles(t, wtAmb, sAmb, ambFixtures)

	cAmb := NewCompiler(sAmb, WithProjectRoot(wtAmb))
	impShared, err := cAmb.GetChangeImpact("SharedOp", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(impShared.Alternatives) == 0 {
		t.Fatalf("expected non-empty Alternatives for ambiguous symbol SharedOp")
	}
	impDepth, err := cAmb.GetChangeImpact("DepthLeaf", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !impDepth.DepthLimitReached || impDepth.AppliedDepth != 1 {
		t.Fatalf("expected DepthLimitReached=true at depth=1 (Call1->Call2), got DepthLimitReached=%v AppliedDepth=%d", impDepth.DepthLimitReached, impDepth.AppliedDepth)
	}
	impBig, err := cAmb.GetChangeImpact("BigLeaf", 1)
	if err != nil {
		t.Fatal(err)
	}
	if impBig.TotalAffected < 55 || !impBig.Truncated || len(impBig.AffectedNodes) != 50 {
		t.Fatalf("expected TotalAffected>=55, Truncated=true, len(AffectedNodes)=50, got total=%d truncated=%v len=%d", impBig.TotalAffected, impBig.Truncated, len(impBig.AffectedNodes))
	}
}

func initIntelGitRepo(t *testing.T, dir, originURL string, files map[string]string) string {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if originURL != "" {
		runGit("remote", "add", "origin", originURL)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "initial")
	return runGit("rev-parse", "HEAD")
}

func TestGetChangeImpact_CrossRepoFederationAndPinMismatch(t *testing.T) {
	producerDir := t.TempDir()
	producerFlow := `spec: openflange.org/flow/v0.1
id: orders-flow
nodes:
  emitter:
    outputs:
      events:
        kind: records
        guarantees:
          units:
            id: g_usd
            unit: USD
`
	producerGo := `package orders

func EmitOrder() {
	// openflange:produces openflange:///orders-flow#port:emitter.outputs.events
}
`
	producerSHA := initIntelGitRepo(t, producerDir, "https://github.com/acme/orders.git", map[string]string{
		"flows/orders.flow.yaml": producerFlow,
		"orders/emit.go":         producerGo,
	})

	consumerDir := t.TempDir()
	consumerFlow := `spec: openflange.org/flow/v0.1
id: billing-consumer
pins:
  - repo: github.com/acme/orders
    ref: ` + producerSHA + `
  - repo: github.com/acme/unmapped
    ref: ` + producerSHA + `
nodes:
  orders-src:
    pipe: openflange://github.com/acme/orders/orders-flow?ref=` + producerSHA + `#port:emitter.outputs.events
    outputs:
      events:
        kind: records
        guarantees:
          units:
            id: g_cons_usd
            unit: USD
  ledger:
    inputs:
      in:
        kind: records
        expectations:
          units:
            id: e_eur
            unit: EUR
flows:
  - id: f_consume
    from: orders-src.outputs.events
    to: ledger.inputs.in
`
	_ = initIntelGitRepo(t, consumerDir, "https://github.com/acme/billing.git", map[string]string{
		"flows/billing.flow.yaml": consumerFlow,
	})

	s, err := store.Initialize(filepath.Join(producerDir, store.DatabaseFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, it := range []struct {
		p, body string
		lang    model.Language
	}{
		{"flows/orders.flow.yaml", producerFlow, model.LangOpenFlange},
		{"orders/emit.go", producerGo, model.LangGo},
	} {
		res, err := extract.ExtractFile(it.p, []byte(it.body), it.lang)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.InsertNodes(res.Nodes); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertEdges(res.Edges); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertUnresolvedRefs(res.UnresolvedReferences); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolve.Resolve(s, producerDir); err != nil {
		t.Fatal(err)
	}

	reg, err := federation.NewRegistry(map[string]string{
		"github.com/acme/billing": consumerDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	cNoFed := NewCompiler(s, WithProjectRoot(producerDir))
	impNoFed, err := cNoFed.GetChangeImpact("EmitOrder", 2)
	if err != nil {
		t.Fatal(err)
	}

	cFed := NewCompiler(s, WithProjectRoot(producerDir), WithFederationRegistry(reg))
	impFed, err := cFed.GetChangeImpact("EmitOrder", 2)
	if err != nil {
		t.Fatal(err)
	}
	if impFed.Node.SnapshotDigest == impNoFed.Node.SnapshotDigest {
		t.Fatalf("expected SnapshotDigest to reflect federation registry fingerprint")
	}
	if len(impFed.CrossRepoFlows) != 1 {
		t.Fatalf("expected 1 inbound_consumer cross-repo flow from billing, got %+v", impFed.CrossRepoFlows)
	}
	cf := impFed.CrossRepoFlows[0]
	if cf.Direction != "inbound_consumer" || cf.PinStatus.Status != federation.StatusVerified || cf.FlowID != "billing-consumer" {
		t.Fatalf("unexpected CrossRepoFlowImpact: %+v", cf)
	}
	if cf.CriticalBreaks == 0 || cf.Compatible {
		t.Fatalf("expected consumer USD vs EUR mismatch to surface CriticalBreaks > 0, got %+v", cf)
	}

	// Advance producer HEAD and verify fresh registry detects pin_mismatch instead of silently succeeding.
	if err := os.WriteFile(filepath.Join(producerDir, "README.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", producerDir, "add", ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, string(out))
	}
	cmd = exec.Command("git", "-C", producerDir, "commit", "-q", "-m", "bump head")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, string(out))
	}

	reg2, err := federation.NewRegistry(map[string]string{
		"github.com/acme/billing": consumerDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	cMismatch := NewCompiler(s, WithProjectRoot(producerDir), WithFederationRegistry(reg2))
	impMis, err := cMismatch.GetChangeImpact("EmitOrder", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(impMis.CrossRepoFlows) != 1 || impMis.CrossRepoFlows[0].PinStatus.Status != federation.StatusPinMismatch {
		t.Fatalf("expected CrossRepoFlow with status=pin_mismatch, got %+v", impMis.CrossRepoFlows)
	}
	var sawPinFinding bool
	for _, f := range impMis.Levels.Contractual {
		if f.Dimension == "federation_pin" && f.Severity == openflange.SeverityUncertain {
			sawPinFinding = true
		}
	}
	if !sawPinFinding {
		t.Errorf("expected Levels.Contractual federation_pin uncertain finding on pin_mismatch")
	}
	if !slices.ContainsFunc(impMis.Node.UncertaintyNotes, func(s string) bool {
		return strings.Contains(s, "pins github.com/acme/orders") && strings.Contains(s, "local HEAD is")
	}) {
		t.Errorf("expected UncertaintyNotes to explain pin mismatch, got %v", impMis.Node.UncertaintyNotes)
	}

	// B4f: GetChangeImpact with pin_mismatch must not persist into cache.
	cMismatchCached := NewCompiler(s, WithProjectRoot(producerDir), WithFederationRegistry(reg2), WithCache(NewMemoryCache()))
	impFirst, err := cMismatchCached.GetChangeImpact("EmitOrder", 2)
	if err != nil {
		t.Fatal(err)
	}
	if impFirst.Node.CacheHit {
		t.Errorf("expected initial miss")
	}
	impSecond, err := cMismatchCached.GetChangeImpact("EmitOrder", 2)
	if err != nil {
		t.Fatal(err)
	}
	if impSecond.Node.CacheHit {
		t.Errorf("expected B4f guard to skip caching GetChangeImpact when federation pins are unverified")
	}
}
