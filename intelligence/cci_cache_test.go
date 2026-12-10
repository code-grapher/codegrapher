package intelligence

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/resolve"
	"github.com/specscore/codegrapher/store"
	"github.com/specscore/specscore-cli/pkg/cci"
)

func clearCCIEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"WB_CCI_DIR",
		"CODEGRAPH_CCI_DIR",
		"WB_CCI_LEDGER",
		"WB_CCI_PRINCIPAL",
		"CODEGRAPH_CCI_PRINCIPAL",
		"AGENT_RUNTIME",
		"WB_AGENT_RUNTIME",
		"GITHUB_WORKFLOW",
		"CI",
	} {
		t.Setenv(k, "")
	}
}

func TestCCIResolutionPrecedence(t *testing.T) {
	clearCCIEnv(t)
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", home)

	// 1. StoreDir fallback: ~/.cache/specscore/cci
	gotDir, err := ResolveCCIStoreDir("")
	if err != nil {
		t.Fatalf("ResolveCCIStoreDir default: %v", err)
	}
	wantDefault := filepath.Join(home, ".cache", "specscore", "cci")
	if gotDir != wantDefault {
		t.Fatalf("default StoreDir = %q, want %q", gotDir, wantDefault)
	}

	// CODEGRAPH_CCI_DIR overrides default
	cgDir := filepath.Join(t.TempDir(), "cg-cci")
	t.Setenv("CODEGRAPH_CCI_DIR", cgDir)
	if got, err := ResolveCCIStoreDir(""); err != nil || got != cgDir {
		t.Fatalf("CODEGRAPH_CCI_DIR = (%q, %v), want %q", got, err, cgDir)
	}

	// WB_CCI_DIR overrides CODEGRAPH_CCI_DIR
	wbDir := filepath.Join(t.TempDir(), "wb-cci")
	t.Setenv("WB_CCI_DIR", wbDir)
	if got, err := ResolveCCIStoreDir(""); err != nil || got != wbDir {
		t.Fatalf("WB_CCI_DIR = (%q, %v), want %q", got, err, wbDir)
	}

	// Explicit flag overrides all env vars
	flagDir := filepath.Join(t.TempDir(), "flag-cci")
	if got, err := ResolveCCIStoreDir(flagDir); err != nil || got != flagDir {
		t.Fatalf("flag StoreDir = (%q, %v), want %q", got, err, flagDir)
	}

	// 2. LedgerPath precedence: flag > WB_CCI_LEDGER > <storeDir>/ledger.jsonl
	gotLedger, err := ResolveCCILedgerPath("", flagDir)
	if err != nil || gotLedger != filepath.Join(flagDir, "ledger.jsonl") {
		t.Fatalf("storeDir ledger = (%q, %v), want %q", gotLedger, err, filepath.Join(flagDir, "ledger.jsonl"))
	}
	wbLedger := filepath.Join(t.TempDir(), "wb-ledger.jsonl")
	t.Setenv("WB_CCI_LEDGER", wbLedger)
	if got, err := ResolveCCILedgerPath("", flagDir); err != nil || got != wbLedger {
		t.Fatalf("WB_CCI_LEDGER = (%q, %v), want %q", got, err, wbLedger)
	}
	flagLedger := filepath.Join(t.TempDir(), "flag-ledger.jsonl")
	if got, err := ResolveCCILedgerPath(flagLedger, flagDir); err != nil || got != flagLedger {
		t.Fatalf("flag LedgerPath = (%q, %v), want %q", got, err, flagLedger)
	}

	// 3. PrincipalID precedence: flag > WB_CCI_PRINCIPAL > CODEGRAPH_CCI_PRINCIPAL > ResolvePrincipalID (never worktree path!)
	wtDir := filepath.Join(t.TempDir(), "unique-worktree-name-xyz")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, wtDir, "init")
	runGit(t, wtDir, "config", "user.email", "dev@example.com")

	pFallback := ResolveCCIPrincipalID("", wtDir)
	if strings.Contains(pFallback, "unique-worktree-name-xyz") {
		t.Fatalf("PrincipalID must never contain worktree path, got %q", pFallback)
	}
	if !strings.HasPrefix(pFallback, "human:") {
		t.Fatalf("expected human:<hash> fallback from git email, got %q", pFallback)
	}

	t.Setenv("CODEGRAPH_CCI_PRINCIPAL", "cg-principal")
	if got := ResolveCCIPrincipalID("", wtDir); got != "cg-principal" {
		t.Fatalf("CODEGRAPH_CCI_PRINCIPAL = %q, want cg-principal", got)
	}
	t.Setenv("WB_CCI_PRINCIPAL", "wb-principal")
	if got := ResolveCCIPrincipalID("", wtDir); got != "wb-principal" {
		t.Fatalf("WB_CCI_PRINCIPAL = %q, want wb-principal", got)
	}
	if got := ResolveCCIPrincipalID("flag-principal", wtDir); got != "flag-principal" {
		t.Fatalf("flag PrincipalID = %q, want flag-principal", got)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func buildGraphAtDir(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Initialize(filepath.Join(dir, store.DatabaseFilename))
	if err != nil {
		t.Fatalf("store init: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	files := []struct {
		rel     string
		content string
	}{
		{
			rel: "billing/calc.go",
			content: `package billing

func ComputeTotal(cents int) int {
	return applyRounding(cents)
}

func UnrelatedHelper() string {
	return "ok"
}
`,
		},
		{
			rel: "billing/round.go",
			content: `package billing

func applyRounding(v int) int {
	return v
}
`,
		},
	}

	for _, f := range files {
		full := filepath.Join(dir, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(f.content), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := extract.ExtractFile(f.rel, []byte(f.content), model.LangGo)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertFile(model.FileRecord{
			Path:        f.rel,
			ContentHash: sha256Hex([]byte(f.content)),
			Language:    model.LangGo,
			Size:        int64(len(f.content)),
		}); err != nil {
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
	if _, err := resolve.Resolve(s, dir); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCCICacheHitMissInvalidationCrossWorktreeAndLedger(t *testing.T) {
	clearCCIEnv(t)
	cciDir := filepath.Join(t.TempDir(), "shared-cci")
	ledgerPath := filepath.Join(cciDir, "ledger.jsonl")

	// Prepare two separate worktree directories with identical git content and email.
	wtA := filepath.Join(t.TempDir(), "wt-alpha")
	wtB := filepath.Join(t.TempDir(), "wt-beta")
	sA := buildGraphAtDir(t, wtA)
	sB := buildGraphAtDir(t, wtB)

	for _, wt := range []string{wtA, wtB} {
		runGit(t, wt, "init")
		runGit(t, wt, "config", "user.name", "Dev")
		runGit(t, wt, "config", "user.email", "shared-dev@example.com")
		_ = os.WriteFile(filepath.Join(wt, ".gitignore"), []byte(".codegraph/\n"), 0o644)
		runGit(t, wt, "add", ".")
		runGit(t, wt, "commit", "-m", "init")
	}

	now := time.Unix(1735000000, 0)
	nowFn := func() time.Time { return now }

	cacheA, err := NewCCICache(CCICacheConfig{
		StoreDir:    cciDir,
		LedgerPath:  ledgerPath,
		ProjectRoot: wtA,
		Now:         nowFn,
	})
	if err != nil {
		t.Fatalf("NewCCICache wtA: %v", err)
	}
	cacheB, err := NewCCICache(CCICacheConfig{
		StoreDir:    cciDir,
		LedgerPath:  ledgerPath,
		ProjectRoot: wtB,
		Now:         nowFn,
	})
	if err != nil {
		t.Fatalf("NewCCICache wtB: %v", err)
	}

	if cacheA.PrincipalID() != cacheB.PrincipalID() {
		t.Fatalf("cross-worktree PrincipalID mismatch: %q vs %q", cacheA.PrincipalID(), cacheB.PrincipalID())
	}
	if strings.Contains(cacheA.PrincipalID(), "wt-alpha") || strings.Contains(cacheB.PrincipalID(), "wt-beta") {
		t.Fatalf("PrincipalID leaked worktree path: %q", cacheA.PrincipalID())
	}

	compA := NewCompiler(sA, WithProjectRoot(wtA), WithCache(cacheA))
	compB := NewCompiler(sB, WithProjectRoot(wtB), WithCache(cacheB))

	// 1. Cold miss in wtA
	sbA, err := compA.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatalf("wtA ComputeTotal: %v", err)
	}
	if sbA.Node.CacheHit {
		t.Fatalf("expected cold miss in wtA")
	}

	// Unrelated symbol warmed in wtA
	if _, err := compA.GetSymbolBrief("UnrelatedHelper"); err != nil {
		t.Fatalf("wtA UnrelatedHelper: %v", err)
	}

	// 2. Cross-worktree warm hit in wtB (no shared FileCache, strictly cci.LocalStore!)
	sbB, err := compB.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatalf("wtB ComputeTotal: %v", err)
	}
	if !sbB.Node.CacheHit {
		t.Fatalf("expected cross-worktree CacheHit=true in wtB")
	}
	if sbB.Node.FreshnessDigest != sbA.Node.FreshnessDigest {
		t.Fatalf("FreshnessDigest mismatch: %s vs %s", sbB.Node.FreshnessDigest, sbA.Node.FreshnessDigest)
	}

	// Verify integer-only RFC 8785 JCS envelope & attestation stored in cci.LocalStore
	entries, err := cci.ReadLedger(ledgerPath)
	if err != nil {
		t.Fatalf("ReadLedger: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 ledger entries (2 misses + 1 hit), got %d: %+v", len(entries), entries)
	}
	if entries[0].Outcome != "miss" || entries[2].Outcome != "hit" {
		t.Fatalf("unexpected ledger outcomes: %+v", entries)
	}
	if entries[0].Worktree != wtA || entries[2].Worktree != wtB {
		t.Fatalf("expected worktree metadata recorded separately: %q vs %q", entries[0].Worktree, entries[2].Worktree)
	}
	if entries[2].ActionDigest != entries[0].ActionDigest {
		t.Fatalf("cross-worktree ActionDigest mismatch: %q vs %q", entries[2].ActionDigest, entries[0].ActionDigest)
	}
	if entries[2].SavedCostMicros <= 0 {
		t.Fatalf("expected positive SavedCostMicros on hit, got %d", entries[2].SavedCostMicros)
	}

	localStore := cci.NewLocalStore(cciDir)
	env, att, payload, err := localStore.Get(entries[0].ActionDigest)
	if err != nil {
		t.Fatalf("LocalStore.Get(%s): %v", entries[0].ActionDigest, err)
	}
	if env.EnvelopeVersion != cci.EnvelopeVersionV01 || env.ArtifactKind != CCIArtifactKind || env.ModelSpecifier != nil {
		t.Fatalf("unexpected ActionEnvelope: %+v", env)
	}
	if att.EvidenceClass != cci.EvidenceDeterministicallyVerified || len(payload) == 0 {
		t.Fatalf("unexpected attestation: %+v", att)
	}

	// 3. Tamper with LocalStore payload -> fail closed on Get
	objDir, err := localStore.ObjectDir(entries[0].ActionDigest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objDir, "payload"), []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := cacheB.Get("symbol:" + sbA.Symbol.ID); ok {
		t.Fatalf("tampered CCI payload must fail closed")
	}

	// Re-warm cleanly after tamper test.
	if _, err := compA.GetSymbolBrief("ComputeTotal"); err != nil {
		t.Fatal(err)
	}

	// 4. Edit upstream dependency file in wtA -> invalidation
	roundPath := filepath.Join(wtA, "billing", "round.go")
	origRound, err := os.ReadFile(roundPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roundPath, append(origRound, []byte("\n// upstream edit\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	sbAfterEdit, err := compA.GetSymbolBrief("ComputeTotal")
	if err != nil {
		t.Fatalf("wtA ComputeTotal after edit: %v", err)
	}
	if sbAfterEdit.Node.CacheHit {
		t.Fatalf("expected invalidation after upstream edit")
	}
	if !sbAfterEdit.Node.IndexStale {
		t.Fatalf("expected IndexStale=true after upstream disk edit")
	}

	// Unrelated symbol in wtA stays a cache hit!
	unrelAfter, err := compA.GetSymbolBrief("UnrelatedHelper")
	if err != nil {
		t.Fatal(err)
	}
	if !unrelAfter.Node.CacheHit {
		t.Fatalf("expected UnrelatedHelper to remain a cache hit")
	}

	entries, err = cci.ReadLedger(ledgerPath)
	if err != nil {
		t.Fatalf("ReadLedger after invalidation: %v", err)
	}
	foundInvalidation := false
	for _, e := range entries {
		if e.Outcome == "invalidation" {
			foundInvalidation = true
		}
	}
	if !foundInvalidation {
		t.Fatalf("expected invalidation ledger entry, got %+v", entries)
	}

	rep := cci.EvaluateBLK06(entries, cci.DefaultBLK06Config())
	if rep.EntryCount != len(entries) || rep.TotalSavedCostMicros <= 0 {
		t.Fatalf("unexpected BLK-06 report: %+v", rep)
	}
}

func TestCCICacheDirtyRepoCanWriteGuardAndLocalFallback(t *testing.T) {
	clearCCIEnv(t)
	cciDir := filepath.Join(t.TempDir(), "cci-dirty")
	ledgerPath := filepath.Join(cciDir, "ledger.jsonl")

	wt := filepath.Join(t.TempDir(), "wt-dirty")
	s := buildGraphAtDir(t, wt)
	runGit(t, wt, "init")
	runGit(t, wt, "config", "user.name", "Dev")
	runGit(t, wt, "config", "user.email", "dev@example.com")
	_ = os.WriteFile(filepath.Join(wt, ".gitignore"), []byte(".codegraph/\n"), 0o644)
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-m", "init")

	// Make worktree dirty via an untracked file.
	if err := os.WriteFile(filepath.Join(wt, "untracked.txt"), []byte("dirty"), 0o644); err != nil {
		t.Fatal(err)
	}

	fc, err := NewFileCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache, err := NewCCICache(CCICacheConfig{
		StoreDir:      cciDir,
		LedgerPath:    ledgerPath,
		ProjectRoot:   wt,
		LocalFallback: fc,
	})
	if err != nil {
		t.Fatal(err)
	}

	comp := NewCompiler(s, WithProjectRoot(wt), WithCache(cache))
	sb1, err := comp.GetSymbolBrief("ComputeTotal")
	if err != nil || sb1.Node.CacheHit {
		t.Fatalf("expected cold compile, err=%v hit=%v", err, sb1 != nil && sb1.Node.CacheHit)
	}

	// Dirty worktree MUST NOT write into cci.LocalStore objects/.
	if _, err := os.Stat(filepath.Join(cciDir, "objects")); err == nil {
		entries, _ := os.ReadDir(filepath.Join(cciDir, "objects"))
		if len(entries) > 0 {
			t.Fatalf("dirty worktree must not write objects to cci.LocalStore, found %d", len(entries))
		}
	}

	// LocalFallback still serves subsequent warm hit locally.
	sb2, err := comp.GetSymbolBrief("ComputeTotal")
	if err != nil || !sb2.Node.CacheHit {
		t.Fatalf("expected LocalFallback hit on second call, err=%v hit=%v", err, sb2 != nil && sb2.Node.CacheHit)
	}

	// Direct Cache interface (RecordMiss/RecordHit/RecordInvalidation/Clear) works cleanly.
	directCache, err := NewCCICache(CCICacheConfig{
		StoreDir:    filepath.Join(t.TempDir(), "direct-cci"),
		ProjectRoot: wt,
	})
	if err != nil {
		t.Fatal(err)
	}
	directCache.RecordMiss()
	directCache.RecordInvalidation()
	directCache.RecordHit()
	st := directCache.Stats()
	if st.Misses != 1 || st.Invalidations != 1 || st.Hits != 1 {
		t.Fatalf("unexpected direct stats: %+v", st)
	}
	if err := directCache.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
}
