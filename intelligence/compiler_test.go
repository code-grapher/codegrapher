package intelligence

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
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
			ContentHash: "hash:" + f.rel,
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

	// Verify MemoryCache JSON persistence round-trip.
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
format: https://specscore.md/feature-specification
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
		_ = s.UpsertFile(model.FileRecord{Path: it.rel, ContentHash: "h:" + it.rel, Language: it.lang, Size: int64(len(it.body))})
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
