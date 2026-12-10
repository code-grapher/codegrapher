package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
	"github.com/specscore/specscore-cli/pkg/cci"
)

func runIntelCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"intel"}, args...))
	err := root.Execute()
	return stdout.String(), err
}

func TestIntelAllSubcommandsAndCacheLifecycle(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	projDir, idx := initFixture(t)
	_ = idx.Close()

	// 1. Symbol brief: cold miss -> warm hit via persistent FileCache.
	coldOut, err := runIntelCLI(t, "symbol", "Lookup", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel symbol cold: %v", err)
	}
	var coldSym intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(coldOut), &coldSym); err != nil {
		t.Fatalf("unmarshal cold symbol brief: %v\nout=%s", err, coldOut)
	}
	if coldSym.Node == nil || coldSym.Node.CacheHit {
		t.Fatalf("expected cold miss (CacheHit=false), got %+v", coldSym.Node)
	}
	if coldSym.Node.SharingScope != intelligence.ScopeRepository {
		t.Errorf("SharingScope = %q, want repository", coldSym.Node.SharingScope)
	}
	if coldSym.Node.FreshnessDigest == "" || len(coldSym.Node.EvidenceRefs) == 0 {
		t.Errorf("missing FreshnessDigest or EvidenceRefs: %+v", coldSym.Node)
	}

	warmOut, err := runIntelCLI(t, "symbol", "Lookup", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel symbol warm: %v", err)
	}
	var warmSym intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(warmOut), &warmSym); err != nil {
		t.Fatalf("unmarshal warm symbol brief: %v", err)
	}
	if !warmSym.Node.CacheHit {
		t.Errorf("expected warm CacheHit=true, got false")
	}
	if warmSym.Node.FreshnessDigest != coldSym.Node.FreshnessDigest {
		t.Errorf("digest mismatch: warm=%s cold=%s", warmSym.Node.FreshnessDigest, coldSym.Node.FreshnessDigest)
	}

	// 2. Human-readable output via alias `intelligence` shows required fields.
	root := NewRootCmd()
	var textOut bytes.Buffer
	root.SetOut(&textOut)
	root.SetArgs([]string{"intelligence", "symbol", "Lookup", "--path", projDir})
	if err := root.Execute(); err != nil {
		t.Fatalf("intelligence alias text: %v", err)
	}
	for _, want := range []string{"Layer:", "Authority:", "FreshnessDigest:", "CacheHit:", "IndexStale:", "EvidenceRefs", "ExpandableIDs", "UncertaintyNotes"} {
		if !strings.Contains(textOut.String(), want) {
			t.Errorf("text output missing %q:\n%s", want, textOut.String())
		}
	}

	// 3. Component brief.
	compOut, err := runIntelCLI(t, "component", "internal/store", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel component: %v", err)
	}
	var compBrief intelligence.ComponentBrief
	if err := json.Unmarshal([]byte(compOut), &compBrief); err != nil {
		t.Fatalf("unmarshal component brief: %v", err)
	}
	if compBrief.FileCount == 0 || compBrief.SymbolCount == 0 {
		t.Errorf("expected non-empty component brief, got %+v", compBrief)
	}

	// 4. Architecture brief (positional path).
	archOut, err := runIntelCLI(t, "architecture", projDir, "--json")
	if err != nil {
		t.Fatalf("intel architecture: %v", err)
	}
	var archBrief intelligence.ArchitectureBrief
	if err := json.Unmarshal([]byte(archOut), &archBrief); err != nil {
		t.Fatalf("unmarshal architecture brief: %v", err)
	}
	if archBrief.TotalFiles == 0 || len(archBrief.Components) == 0 {
		t.Errorf("expected non-empty architecture brief, got %+v", archBrief)
	}

	// 5. Change impact.
	impOut, err := runIntelCLI(t, "impact", "Get", "--depth", "2", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel impact: %v", err)
	}
	var imp intelligence.ChangeImpact
	if err := json.Unmarshal([]byte(impOut), &imp); err != nil {
		t.Fatalf("unmarshal impact: %v", err)
	}
	if imp.Depth != 2 || imp.Node == nil {
		t.Errorf("unexpected impact result: %+v", imp)
	}

	// 6. Task context.
	taskOut, err := runIntelCLI(t, "task", "store get", "--budget", "2000", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel task: %v", err)
	}
	var tc intelligence.TaskContext
	if err := json.Unmarshal([]byte(taskOut), &tc); err != nil {
		t.Fatalf("unmarshal task context: %v", err)
	}
	if tc.BudgetTokens != 2000 || len(tc.SelectedSymbols) == 0 {
		t.Errorf("unexpected task context: %+v", tc)
	}

	// 7. Expand node using an ExpandableID or symbol ID.
	expandID := coldSym.Symbol.ID
	if len(coldSym.Node.ExpandableIDs) > 0 {
		expandID = coldSym.Node.ExpandableIDs[0]
	}
	expOut, err := runIntelCLI(t, "expand", expandID, "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel expand: %v", err)
	}
	var exp intelligence.ExpandedNode
	if err := json.Unmarshal([]byte(expOut), &exp); err != nil {
		t.Fatalf("unmarshal expand: %v", err)
	}
	if exp.Target.ID != expandID {
		t.Errorf("expanded target ID = %q, want %q", exp.Target.ID, expandID)
	}

	// 8. Cache stats & clear.
	statsOut, err := runIntelCLI(t, "cache", "stats", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel cache stats: %v", err)
	}
	var statsRes intelCacheStatsResult
	if err := json.Unmarshal([]byte(statsOut), &statsRes); err != nil {
		t.Fatalf("unmarshal cache stats: %v", err)
	}
	if statsRes.Entries < 6 {
		t.Errorf("expected >= 6 cached entries, got %d", statsRes.Entries)
	}

	clearOut, err := runIntelCLI(t, "cache", "clear", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel cache clear: %v", err)
	}
	var clearRes intelCacheClearResult
	if err := json.Unmarshal([]byte(clearOut), &clearRes); err != nil {
		t.Fatalf("unmarshal cache clear: %v", err)
	}
	if !clearRes.Cleared || clearRes.EntriesBefore < 6 {
		t.Errorf("unexpected cache clear result: %+v", clearRes)
	}

	statsAfterOut, err := runIntelCLI(t, "cache", "stats", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("intel cache stats after clear: %v", err)
	}
	var statsAfter intelCacheStatsResult
	if err := json.Unmarshal([]byte(statsAfterOut), &statsAfter); err != nil {
		t.Fatalf("unmarshal cache stats after clear: %v", err)
	}
	if statsAfter.Entries != 0 {
		t.Errorf("expected 0 entries after clear, got %d", statsAfter.Entries)
	}
}

func TestIntelCrossDirectoryCacheReuseAndUpstreamInvalidation(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	dirA, idxA := initFixture(t)
	_ = idxA.Close()
	dirB, idxB := initFixture(t)
	_ = idxB.Close()

	sharedCache := filepath.Join(t.TempDir(), "shared-intel-cache")

	// Cold compile in dirA populates sharedCache.
	outA, err := runIntelCLI(t, "symbol", "Lookup", "--path", dirA, "--cache-dir", sharedCache, "--json")
	if err != nil {
		t.Fatalf("dirA symbol: %v", err)
	}
	var symA intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(outA), &symA); err != nil {
		t.Fatalf("unmarshal symA: %v", err)
	}
	if symA.Node.CacheHit {
		t.Fatalf("expected cold miss in dirA")
	}
	if !slices.Contains(symA.Node.DependencyFiles, "internal/store/store.go") {
		t.Fatalf("expected Lookup to depend on internal/store/store.go, got %v", symA.Node.DependencyFiles)
	}

	// Cross-directory warm hit in dirB using CODEGRAPH_INTELLIGENCE_CACHE_DIR.
	t.Setenv(intelCacheDirEnv, sharedCache)
	outB, err := runIntelCLI(t, "symbol", "Lookup", "--path", dirB, "--json")
	if err != nil {
		t.Fatalf("dirB symbol: %v", err)
	}
	var symB intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(outB), &symB); err != nil {
		t.Fatalf("unmarshal symB: %v", err)
	}
	if !symB.Node.CacheHit {
		t.Errorf("expected cross-directory CacheHit=true in dirB, got false")
	}

	// Edit upstream dependency file (internal/store/store.go) in dirB while cache.go is untouched.
	storeFile := filepath.Join(dirB, "internal", "store", "store.go")
	orig, err := os.ReadFile(storeFile)
	if err != nil {
		t.Fatalf("read store.go: %v", err)
	}
	if err := os.WriteFile(storeFile, append(orig, []byte("\n// upstream edit\n")...), 0o644); err != nil {
		t.Fatalf("write store.go: %v", err)
	}

	outInvalidated, err := runIntelCLI(t, "symbol", "Lookup", "--path", dirB, "--json")
	if err != nil {
		t.Fatalf("dirB symbol after upstream edit: %v", err)
	}
	var symAfter intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(outInvalidated), &symAfter); err != nil {
		t.Fatalf("unmarshal symAfter: %v", err)
	}
	if symAfter.Node.CacheHit {
		t.Errorf("expected cache invalidation (CacheHit=false) after upstream edit")
	}
	if !symAfter.Node.IndexStale {
		t.Errorf("expected IndexStale=true after upstream disk edit")
	}
	if symAfter.Node.FreshnessDigest == symB.Node.FreshnessDigest {
		t.Errorf("expected FreshnessDigest to change after upstream edit")
	}
}

func TestIntelScopeValidationAndNoCache(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	projDir, idx := initFixture(t)
	_ = idx.Close()

	if _, err := runIntelCLI(t, "architecture", "--path", projDir, "--scope", "invalid_scope"); err == nil {
		t.Fatalf("expected error for invalid --scope")
	}

	out, err := runIntelCLI(t, "architecture", "--path", projDir, "--scope", "team", "--no-cache", "--json")
	if err != nil {
		t.Fatalf("intel architecture --scope team --no-cache: %v", err)
	}
	var arch intelligence.ArchitectureBrief
	if err := json.Unmarshal([]byte(out), &arch); err != nil {
		t.Fatalf("unmarshal architecture: %v", err)
	}
	if arch.Node.SharingScope != intelligence.ScopeTeam {
		t.Errorf("SharingScope = %q, want team", arch.Node.SharingScope)
	}

	// Verify --no-cache left FileCache empty.
	statsOut, err := runIntelCLI(t, "cache", "stats", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("cache stats: %v", err)
	}
	var stats intelCacheStatsResult
	if err := json.Unmarshal([]byte(statsOut), &stats); err != nil {
		t.Fatalf("unmarshal stats: %v", err)
	}
	if stats.Entries != 0 {
		t.Errorf("expected 0 entries with --no-cache, got %d", stats.Entries)
	}
}

func TestServeIntelligenceFlagsRegistered(t *testing.T) {
	cmd := newServeCmd()
	for _, name := range []string{"intelligence", "intelligence-cache-dir"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("serve flag --%s is missing", name)
		}
	}

	// Verify resolveIntelCacheDir precedence: flag > env > default.
	proj := t.TempDir()
	defaultDir := resolveIntelCacheDir(proj, "")
	wantDefault := filepath.Join(proj, ".codegraph", "intelligence-cache")
	if defaultDir != wantDefault {
		t.Errorf("default cache dir = %q, want %q", defaultDir, wantDefault)
	}
	t.Setenv(intelCacheDirEnv, "/tmp/env-intel-cache")
	if got := resolveIntelCacheDir(proj, ""); got != "/tmp/env-intel-cache" {
		t.Errorf("env cache dir = %q, want /tmp/env-intel-cache", got)
	}
	if got := resolveIntelCacheDir(proj, "/tmp/flag-intel-cache"); got != "/tmp/flag-intel-cache" {
		t.Errorf("flag cache dir = %q, want /tmp/flag-intel-cache", got)
	}

	// Ensure indexer import stays exercised.
	if indexer.IsInitialized(proj) {
		t.Fatalf("temp dir should not be initialized")
	}
}

func TestIntelCCIFlagsAndLedgerRecording(t *testing.T) {
	cmd := newIntelCmd()
	for _, name := range []string{"cci-dir", "cci-ledger", "principal", "no-cci"} {
		if cmd.PersistentFlags().Lookup(name) == nil {
			t.Fatalf("intel persistent flag --%s is missing", name)
		}
	}

	dirA, idxA := initFixture(t)
	_ = idxA.Close()
	dirB, idxB := initFixture(t)
	_ = idxB.Close()

	cciDir := filepath.Join(t.TempDir(), "cci-store")
	ledgerPath := filepath.Join(t.TempDir(), "custom-ledger.jsonl")

	// 1. --no-cci writes FileCache but does NOT write to CCI ledger.
	noCCIOut, err := runIntelCLI(t, "symbol", "Lookup", "--path", dirA, "--cci-dir", cciDir, "--cci-ledger", ledgerPath, "--no-cci", "--json")
	if err != nil {
		t.Fatalf("intel --no-cci: %v", err)
	}
	var noCCISym intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(noCCIOut), &noCCISym); err != nil {
		t.Fatalf("unmarshal noCCIOut: %v", err)
	}
	if _, err := os.Stat(ledgerPath); !os.IsNotExist(err) {
		t.Fatalf("expected no ledger created with --no-cci, stat err=%v", err)
	}

	// 2. With CCI enabled (different --cache-dir per directory), dirA populates CCI store and ledger,
	//    and dirB hits cross-worktree via shared --cci-dir!
	cacheA := filepath.Join(t.TempDir(), "fc-a")
	cacheB := filepath.Join(t.TempDir(), "fc-b")
	outA, err := runIntelCLI(t, "symbol", "Lookup", "--path", dirA, "--cache-dir", cacheA, "--cci-dir", cciDir, "--cci-ledger", ledgerPath, "--principal", "agent:test-cli", "--json")
	if err != nil {
		t.Fatalf("dirA intel with CCI: %v", err)
	}
	var symA intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(outA), &symA); err != nil {
		t.Fatalf("unmarshal symA: %v", err)
	}
	if symA.Node.CacheHit {
		t.Fatalf("expected cold miss in dirA with fresh cacheA and fresh cciDir")
	}

	outB, err := runIntelCLI(t, "symbol", "Lookup", "--path", dirB, "--cache-dir", cacheB, "--cci-dir", cciDir, "--cci-ledger", ledgerPath, "--principal", "agent:test-cli", "--json")
	if err != nil {
		t.Fatalf("dirB intel with CCI: %v", err)
	}
	var symB intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(outB), &symB); err != nil {
		t.Fatalf("unmarshal symB: %v", err)
	}
	if !symB.Node.CacheHit {
		t.Fatalf("expected cross-directory CCI cache hit in dirB")
	}

	entries, err := cci.ReadLedger(ledgerPath)
	if err != nil {
		t.Fatalf("ReadLedger(%s): %v", ledgerPath, err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 ledger entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].Outcome != "miss" || entries[1].Outcome != "hit" {
		t.Fatalf("unexpected ledger outcomes: %+v", entries)
	}
	if entries[0].PrincipalID != "agent:test-cli" || entries[1].PrincipalID != "agent:test-cli" {
		t.Fatalf("unexpected principals: %+v", entries)
	}
	if entries[1].SavedCostMicros <= 0 {
		t.Fatalf("expected positive SavedCostMicros on hit, got %d", entries[1].SavedCostMicros)
	}
}

func TestIntelImpactReposFlagAndEnv(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	upstreamDir := t.TempDir()
	flowYAML := `spec: openflange.org/flow/v0.1
id: orders-flow
nodes:
  emitter:
    outputs:
      events:
        kind: records
        guarantees:
          units:
            id: g_usd
            currency: USD
`
	if err := os.MkdirAll(filepath.Join(upstreamDir, "flows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upstreamDir, "flows", "orders.flow.yaml"), []byte(flowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", upstreamDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "initial")
	sha := runGit("rev-parse", "HEAD")

	projDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/billing\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goSrc := `package billing

func HandleOrders() {
	// openflange:consumes openflange://github.com/acme/orders/orders-flow?ref=` + sha + `#port:emitter.outputs.events
}
`
	if err := os.WriteFile(filepath.Join(projDir, "orders.go"), []byte(goSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, _, err := indexer.Init(projDir, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_ = idx.Close()

	// 1. Explicit --repos flag
	outFlag, err := runIntelCLI(t, "impact", "HandleOrders", "--path", projDir, "--no-cache", "--repos", "github.com/acme/orders="+upstreamDir, "--json")
	if err != nil {
		t.Fatalf("intel impact --repos: %v", err)
	}
	var impFlag intelligence.ChangeImpact
	if err := json.Unmarshal([]byte(outFlag), &impFlag); err != nil {
		t.Fatalf("unmarshal impFlag: %v", err)
	}
	if len(impFlag.CrossRepoFlows) != 1 || impFlag.CrossRepoFlows[0].PinStatus.Status != federation.StatusVerified {
		t.Fatalf("expected 1 verified CrossRepoFlow via --repos flag, got %+v", impFlag.CrossRepoFlows)
	}

	// 2. CODEGRAPH_REPOS env var fallback
	t.Setenv(federation.EnvRepos, "github.com/acme/orders="+upstreamDir)
	outEnv, err := runIntelCLI(t, "impact", "HandleOrders", "--path", projDir, "--no-cache", "--json")
	if err != nil {
		t.Fatalf("intel impact CODEGRAPH_REPOS: %v", err)
	}
	var impEnv intelligence.ChangeImpact
	if err := json.Unmarshal([]byte(outEnv), &impEnv); err != nil {
		t.Fatalf("unmarshal impEnv: %v", err)
	}
	if len(impEnv.CrossRepoFlows) != 1 || impEnv.CrossRepoFlows[0].PinStatus.Status != federation.StatusVerified {
		t.Fatalf("expected 1 verified CrossRepoFlow via CODEGRAPH_REPOS, got %+v", impEnv.CrossRepoFlows)
	}
}

func TestIntelReviewPacketCLI(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	projDir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", projDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/rp\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "calc.go"), []byte("package rp\nfunc Add(a, b int) int { return a + b }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	baseSHA := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(projDir, "calc.go"), []byte("package rp\nfunc Add(a, b, c int) int { return a + b + c }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "head")
	headSHA := runGit("rev-parse", "HEAD")

	idx, _, err := indexer.Init(projDir, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_ = idx.Close()

	jsonOut, err := runIntelCLI(t, "review-packet", "--base", baseSHA, "--head", headSHA, "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("review-packet --json: %v", err)
	}
	var pkt intelligence.ReviewPacket
	if err := json.Unmarshal([]byte(jsonOut), &pkt); err != nil {
		t.Fatalf("unmarshal review packet: %v\n%s", err, jsonOut)
	}
	if pkt.BaseSHA != baseSHA || pkt.HeadSHA != headSHA || len(pkt.ChangedFiles) != 1 {
		t.Fatalf("unexpected packet metadata: %+v", pkt)
	}

	mdOut, err := runIntelCLI(t, "review-packet", "--base", baseSHA, "--head", headSHA, "--path", projDir, "--format=markdown")
	if err != nil {
		t.Fatalf("review-packet --format=markdown: %v", err)
	}
	if !strings.Contains(mdOut, "## 1. Five-Level Change Impact") || !strings.Contains(mdOut, "## 4. Unknowns") {
		t.Fatalf("unexpected markdown output:\n%s", mdOut)
	}
}
