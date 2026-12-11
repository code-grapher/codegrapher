package intelligence_test

import (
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
	"github.com/specscore/codegrapher/openflange"
)

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	runGitCmd(t, dir, "init", "-q")
	runGitCmd(t, dir, "config", "user.email", "review-test@example.com")
	runGitCmd(t, dir, "config", "user.name", "Review Test")
}

func writeRepoFile(t *testing.T, root, rel, content string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGetReviewPacketFourPartsAndRehearseStates(t *testing.T) {
	// Upstream federated repo (for cross-repo consumer + pin verification).
	consumerRepo := t.TempDir()
	initGitRepo(t, consumerRepo)

	// Main repo under review.
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)
	runGitCmd(t, repoDir, "remote", "add", "origin", "https://github.com/acme/billing.git")

	writeRepoFile(t, repoDir, "go.mod", "module example.com/billing\n\ngo 1.24\n")
	writeRepoFile(t, repoDir, "pkg/ledger/charge.go", `package ledger

// ComputeCharge computes a billing charge.
// specscore: billing-core#ac:compute-charge
func ComputeCharge(cents int) int {
	return cents
}
`)
	writeRepoFile(t, repoDir, "pkg/api/handler.go", `package api

import "example.com/billing/pkg/ledger"

func HandleInvoice(cents int) int {
	return ledger.ComputeCharge(cents)
}
`)
	writeRepoFile(t, repoDir, "pkg/api/handler_test.go", `package api

import "testing"

func TestHandleInvoice(t *testing.T) {
	if HandleInvoice(10) != 10 {
		t.Fatal("bad")
	}
}
`)
	writeRepoFile(t, repoDir, "flows/billing.flow.yaml", `spec: openflange.org/flow/v0.1
id: billing-flow
nodes:
  producer:
    outputs:
      charges:
        kind: records
        guarantees:
          units:
            id: g_cents
            unit: cents
  consumer:
    inputs:
      charges:
        kind: records
        expectations:
          units:
            id: e_cents
            unit: cents
edges:
  - from: producer.outputs.charges
    to: consumer.inputs.charges
`)
	writeRepoFile(t, repoDir, "spec/features/billing-core/README.md", `---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Billing Core

**Status:** Draft

## Behavior

### Charge computation

#### REQ: charge-cents

Charges are computed in integer cents.

## Acceptance Criteria

### AC: compute-charge

**Requirements:** billing-core#req:charge-cents

**Given** an amount
**When** ComputeCharge runs
**Then** it returns cents
`)
	writeRepoFile(t, repoDir, "spec/features/billing-core/_tests/compute-charge.md", `**Verifies:** billing-core#ac:compute-charge

# Verify ComputeCharge

Touches pkg/ledger/charge.go and billing-flow.

`+"```bash\ngo test ./pkg/ledger/...\n```"+`
`)
	writeRepoFile(t, repoDir, "domain/billing.meaning.yaml", `spec: meaninggraph.org/v0.1
id: billing-domain
concepts:
  - id: charge
    name: Charge
    summary: Monetary charge
`)

	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "base commit")
	baseSHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	// Set up federated consumer pinning baseSHA (will become pin_mismatch after head commit, or verified if pinned to head).
	writeRepoFile(t, consumerRepo, "flows/analytics.flow.yaml", `spec: openflange.org/flow/v0.1
id: analytics-flow
pins:
  - repo: github.com/acme/billing
    ref: `+baseSHA+`
nodes:
  upstream:
    pipe: openflange://github.com/acme/billing/billing-flow#port:producer.outputs.charges
    outputs:
      charges:
        kind: records
  sink:
    inputs:
      charges:
        kind: records
edges:
  - from: upstream.outputs.charges
    to: sink.inputs.charges
`)
	runGitCmd(t, consumerRepo, "add", ".")
	runGitCmd(t, consumerRepo, "commit", "-q", "-m", "consumer")

	// Commit HEAD change: break OpenFlange units (cents -> dollars), edit charge.go, add unverified helper.go, update spec & meaning.
	writeRepoFile(t, repoDir, "pkg/ledger/charge.go", `package ledger

// ComputeCharge computes a billing charge.
// specscore: billing-core#ac:compute-charge
func ComputeCharge(cents int, currency string) int {
	return cents
}

func UnlinkedHelper() int {
	return 42
}
`)
	writeRepoFile(t, repoDir, "flows/billing.flow.yaml", `spec: openflange.org/flow/v0.1
id: billing-flow
provenance: discovered
nodes:
  producer:
    outputs:
      charges:
        kind: records
        guarantees:
          units:
            id: g_dollars
            unit: dollars
  consumer:
    inputs:
      charges:
        kind: records
        expectations:
          units:
            id: e_cents
            unit: cents
edges:
  - from: producer.outputs.charges
    to: consumer.inputs.charges
`)
	writeRepoFile(t, repoDir, "spec/features/billing-core/README.md", `---
format: https://specscore.md/feature-specification
status: Approved
---

# Feature: Billing Core

**Status:** Approved

## Behavior

### Charge computation

#### REQ: charge-cents

Charges are computed in integer cents.

#### REQ: currency-tag

Currency tag is explicit.

## Acceptance Criteria

### AC: compute-charge

**Requirements:** billing-core#req:charge-cents

**Given** an amount
**When** ComputeCharge runs
**Then** it returns cents
`)
	writeRepoFile(t, repoDir, "domain/billing.meaning.yaml", `spec: meaninggraph.org/v0.1
id: billing-domain
concepts:
  - id: charge
    name: Charge
    summary: Monetary charge
  - id: currency
    name: Currency
    summary: ISO 4217 currency code
`)
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "head risky change")
	headSHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	idx, _, err := indexer.Init(repoDir, indexer.Options{})
	if err != nil {
		t.Fatalf("indexer.Init: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	fedReg, err := federation.NewRegistry(map[string]string{
		"github.com/acme/analytics": consumerRepo,
	})
	if err != nil {
		t.Fatalf("federation.NewRegistry: %v", err)
	}

	cciCache, err := intelligence.NewCCICache(intelligence.CCICacheConfig{
		StoreDir:    t.TempDir(),
		LedgerPath:  filepath.Join(t.TempDir(), "ledger.jsonl"),
		PrincipalID: "agent:review-test",
		ProjectRoot: repoDir,
	})
	if err != nil {
		t.Fatalf("NewCCICache: %v", err)
	}

	comp := intelligence.NewMultiStoreCompiler(
		idx.Stores(),
		intelligence.WithProjectRoot(repoDir),
		intelligence.WithCache(cciCache),
		intelligence.WithFederationRegistry(fedReg),
	)

	// 1. Missing .specscore/rehearse/latest.json -> Rehearse.OverallStatus == "missing", cold miss -> warm hit.
	pkt, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("GetReviewPacket: %v", err)
	}
	if pkt.Node == nil || pkt.Node.CacheHit {
		t.Fatalf("expected cold miss, got %+v", pkt.Node)
	}
	if pkt.BaseSHA != baseSHA || pkt.HeadSHA != headSHA {
		t.Fatalf("SHA mismatch: got %s..%s, want %s..%s", pkt.BaseSHA, pkt.HeadSHA, baseSHA, headSHA)
	}
	if len(pkt.Impact.Levels.Syntactic) == 0 || len(pkt.Impact.Levels.Structural) == 0 {
		t.Errorf("expected syntactic & structural impact, got %+v", pkt.Impact.Levels)
	}
	if len(pkt.Impact.Levels.Contractual) == 0 {
		t.Errorf("expected contractual findings in Part 1")
	}
	if len(pkt.Impact.Levels.Behavioral) == 0 {
		t.Errorf("expected behavioral links/tests in Part 1")
	}
	if len(pkt.Impact.CoverageBoundaries) < 2 {
		t.Errorf("expected S2 static-analysis coverage boundaries, got %v", pkt.Impact.CoverageBoundaries)
	}
	if len(pkt.Contracts.FlowDiffs) != 1 || pkt.Contracts.FlowDiffs[0].Diff == nil || !pkt.Contracts.FlowDiffs[0].Diff.HasBreakingDiff {
		t.Errorf("expected breaking OpenFlange FlowDiff, got %+v", pkt.Contracts.FlowDiffs)
	}
	if len(pkt.Contracts.SpecDiffs) != 1 || pkt.Contracts.SpecDiffs[0].HeadStatus != "Approved" {
		t.Errorf("expected SpecDiff with Approved status, got %+v", pkt.Contracts.SpecDiffs)
	}
	if len(pkt.Contracts.MeaningDiffs) != 1 {
		t.Errorf("expected MeaningDiff, got %+v", pkt.Contracts.MeaningDiffs)
	}
	if len(pkt.Contracts.PinVerifications) == 0 || pkt.Contracts.PinVerifications[0].Status != federation.StatusPinMismatch {
		t.Errorf("expected federation pin_mismatch against consumer pinning baseSHA, got %+v", pkt.Contracts.PinVerifications)
	}
	if pkt.Contracts.Disclaimer != openflange.StaticAnalysisDisclaimer {
		t.Errorf("missing OpenFlange StaticAnalysisDisclaimer")
	}
	if pkt.Rehearse.OverallStatus != "missing" {
		t.Errorf("Rehearse.OverallStatus = %q, want missing", pkt.Rehearse.OverallStatus)
	}
	if len(pkt.Rehearse.MatchedScenarios) != 1 || pkt.Rehearse.MatchedScenarios[0].EffectiveStatus != "unrun" {
		t.Errorf("expected 1 unrun matched scenario, got %+v", pkt.Rehearse.MatchedScenarios)
	}
	if len(pkt.UnknownsAndGaps.UnapprovedAIFindings) == 0 {
		t.Errorf("expected unapproved discovered OpenFlange provenance finding")
	}
	if len(pkt.UnknownsAndGaps.UnverifiedModifiedFiles) == 0 || !slices.Contains(pkt.UnknownsAndGaps.UnverifiedModifiedFiles, "pkg/ledger/charge.go") {
		t.Errorf("expected pkg/ledger/charge.go in UnverifiedModifiedFiles, got %v", pkt.UnknownsAndGaps.UnverifiedModifiedFiles)
	}
	if len(pkt.UnknownsAndGaps.RecommendedNextSteps) == 0 || !strings.Contains(pkt.UnknownsAndGaps.RecommendedNextSteps[0], "specscore rehearse run --compare") {
		t.Errorf("expected specscore rehearse run --compare recommendation, got %v", pkt.UnknownsAndGaps.RecommendedNextSteps)
	}
	for _, step := range pkt.UnknownsAndGaps.RecommendedNextSteps {
		if strings.Contains(step, "--affected ") && !strings.Contains(step, "--affected impact.json") {
			t.Errorf("B2 contract violation: --affected must take JSON impact file, got step %q", step)
		}
	}
	md := intelligence.FormatReviewPacketMarkdown(pkt)
	for _, heading := range []string{"## 1.", "## 2.", "## 3.", "## 4."} {
		if !strings.Contains(md, heading) {
			t.Errorf("markdown missing section %s:\n%s", heading, md)
		}
	}

	// B4f: packet with pin_mismatch must NOT be cached across repeated calls.
	pktMismatchRepeat, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("mismatch repeat GetReviewPacket: %v", err)
	}
	if pktMismatchRepeat.Node.CacheHit {
		t.Errorf("expected B4f guard to skip caching when federation pins are unverified/mismatch")
	}

	// Unfederated local compiler (zero unverified pins) -> cold miss then warm CCICache hit.
	compLocal := intelligence.NewMultiStoreCompiler(
		idx.Stores(),
		intelligence.WithProjectRoot(repoDir),
		intelligence.WithCache(cciCache),
	)
	if _, err := compLocal.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{}); err != nil {
		t.Fatalf("local cold GetReviewPacket: %v", err)
	}
	pktWarm, err := compLocal.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("warm GetReviewPacket: %v", err)
	}
	if !pktWarm.Node.CacheHit {
		t.Errorf("expected CCICache hit on repeated identical GetReviewPacket without unverified pins")
	}

	// 2. Write stale latest.json (old SHA) -> invalidates cache and reports "stale".
	writeLatestReport := func(rep map[string]any) {
		t.Helper()
		raw, _ := json.MarshalIndent(rep, "", "  ")
		// Keep .specscore/ ignored so git worktree remains clean.
		writeRepoFile(t, repoDir, ".gitignore", ".specscore/\n")
		if idxOut, _ := exec.Command("git", "-C", repoDir, "status", "--porcelain").Output(); strings.TrimSpace(string(idxOut)) != "" {
			runGitCmd(t, repoDir, "add", ".gitignore")
			runGitCmd(t, repoDir, "commit", "-q", "-m", "ignore .specscore")
			headSHA = runGitCmd(t, repoDir, "rev-parse", "HEAD")
		}
		writeRepoFile(t, repoDir, ".specscore/rehearse/latest.json", string(raw))
	}

	writeLatestReport(map[string]any{
		"git_sha":    baseSHA,
		"git_dirty":  false,
		"started_at": "2026-12-10T21:00:00Z",
		"scenarios": []map[string]any{
			{
				"file":     "spec/features/billing-core/_tests/compute-charge.md",
				"status":   "pass",
				"verifies": []string{"billing-core#ac:compute-charge"},
			},
		},
	})

	pktStale, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("stale GetReviewPacket: %v", err)
	}
	if pktStale.Rehearse.OverallStatus != "stale" {
		t.Errorf("expected Rehearse.OverallStatus=stale for old git_sha, got %q (reasons=%v)", pktStale.Rehearse.OverallStatus, pktStale.Rehearse.StalenessReasons)
	}
	if pktStale.Rehearse.MatchedScenarios[0].EffectiveStatus != "pass (stale)" {
		t.Errorf("expected effectiveStatus 'pass (stale)', got %q", pktStale.Rehearse.MatchedScenarios[0].EffectiveStatus)
	}

	// 3. Write AI-inferred latest.json at current HEAD -> inconclusive and flagged in UnapprovedAIFindings.
	writeLatestReport(map[string]any{
		"git_sha":        headSHA,
		"git_dirty":      false,
		"evidence_class": "ai_inferred",
		"started_at":     "2026-12-10T21:05:00Z",
		"scenarios": []map[string]any{
			{
				"file":     "spec/features/billing-core/_tests/compute-charge.md",
				"status":   "pass",
				"verifies": []string{"billing-core#ac:compute-charge"},
			},
		},
	})
	pktAI, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("ai_inferred GetReviewPacket: %v", err)
	}
	if pktAI.Node.CacheHit {
		t.Errorf("expected cache invalidation when latest.json updated")
	}
	if pktAI.Rehearse.OverallStatus != "inconclusive" {
		t.Errorf("expected inconclusive for ai_inferred evidence, got %q", pktAI.Rehearse.OverallStatus)
	}

	// 4. Write clean, authoritative latest.json at current HEAD -> fresh pass.
	writeLatestReport(map[string]any{
		"git_sha":        headSHA,
		"git_dirty":      false,
		"evidence_class": "deterministically_verified",
		"started_at":     "2026-12-10T21:06:00Z",
		"scenarios": []map[string]any{
			{
				"file":     "spec/features/billing-core/_tests/compute-charge.md",
				"status":   "pass",
				"verifies": []string{"billing-core#ac:compute-charge"},
			},
		},
	})
	pktFresh, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("fresh GetReviewPacket: %v", err)
	}
	if pktFresh.Rehearse.OverallStatus != "fresh" {
		t.Errorf("expected fresh rehearse status, got %q (reasons=%v)", pktFresh.Rehearse.OverallStatus, pktFresh.Rehearse.StalenessReasons)
	}
	if pktFresh.Rehearse.MatchedScenarios[0].EffectiveStatus != "pass" {
		t.Errorf("expected EffectiveStatus=pass, got %q", pktFresh.Rehearse.MatchedScenarios[0].EffectiveStatus)
	}
	if slices.Contains(pktFresh.UnknownsAndGaps.UnverifiedModifiedFiles, "pkg/ledger/charge.go") {
		t.Errorf("pkg/ledger/charge.go should be marked verified by fresh passing matched scenario, got %v", pktFresh.UnknownsAndGaps.UnverifiedModifiedFiles)
	}

	// 5. Dirty working tree invalidates cache and marks rehearse stale even if git_sha matches HEAD.
	writeRepoFile(t, repoDir, "pkg/ledger/dirty.go", "package ledger\nfunc Dirty() {}\n")
	pktDirty, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("dirty GetReviewPacket: %v", err)
	}
	if !pktDirty.GitDirty {
		t.Errorf("expected GitDirty=true")
	}
	if pktDirty.Node.CacheHit {
		t.Errorf("expected cache miss on dirty tree vs clean cached entry")
	}
	if pktDirty.Rehearse.OverallStatus != "stale" {
		t.Errorf("expected stale rehearse status on dirty tree, got %q", pktDirty.Rehearse.OverallStatus)
	}
}

func TestGetReviewPacketPart4SeedExcludesStdlibImportsAndTargetsChangedRepoSymbol(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)

	writeRepoFile(t, repoDir, "go.mod", "module example.com/seedcheck\n\ngo 1.24\n")
	writeRepoFile(t, repoDir, "README.md", "# Seed Check\n")
	writeRepoFile(t, repoDir, "pkg/digest/digest.go", `package digest

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

func unchangedTopHelper(s string) string {
	return strings.TrimSpace(s)
}

type Service struct{}

func (s *Service) Process(input string) string {
	sum := sha256.Sum256([]byte(unchangedTopHelper(input)))
	return fmt.Sprintf("%x", sum[:4])
}
`)
	writeRepoFile(t, repoDir, "pkg/caller/caller.go", `package caller

import "example.com/seedcheck/pkg/digest"

func Invoke(input string) string {
	var svc digest.Service
	return svc.Process(input)
}
`)
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "base")
	baseSHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	// Modify only (*Service).Process while leaving imports and unchangedTopHelper intact.
	writeRepoFile(t, repoDir, "pkg/digest/digest.go", `package digest

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

func unchangedTopHelper(s string) string {
	return strings.TrimSpace(s)
}

type Service struct{}

func (s *Service) Process(input string) string {
	sum := sha256.Sum256([]byte(unchangedTopHelper(input)))
	return fmt.Sprintf("v2:%x", sum[:4])
}
`)
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "modify Service.Process")
	headSHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	// Also create a doc-only commit to test <target> fallback.
	writeRepoFile(t, repoDir, "README.md", "# Seed Check\nUpdated docs.\n")
	runGitCmd(t, repoDir, "add", "README.md")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "docs only")
	docOnlySHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	idx, _, err := indexer.Init(repoDir, indexer.Options{})
	if err != nil {
		t.Fatalf("indexer.Init: %v", err)
	}
	defer func() { _ = idx.Close() }()

	comp := intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(repoDir))
	pkt, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("GetReviewPacket: %v", err)
	}

	var impactCmd string
	for _, step := range pkt.UnknownsAndGaps.RecommendedNextSteps {
		for _, bad := range []string{"crypto/sha256", " fmt ", " strings "} {
			if strings.Contains(step, bad) {
				t.Fatalf("Part 4 step leaked stdlib import %q: %q", bad, step)
			}
		}
		if strings.HasPrefix(step, "codegrapher intel impact ") {
			impactCmd = step
		}
	}
	if impactCmd == "" {
		t.Fatalf("missing codegrapher intel impact recommendation in %v", pkt.UnknownsAndGaps.RecommendedNextSteps)
	}
	fields := strings.Fields(impactCmd)
	if len(fields) < 4 {
		t.Fatalf("unexpected impact command format: %q", impactCmd)
	}
	selectedSeed := fields[3]
	if selectedSeed != "Service::Process" {
		t.Fatalf("selected seed = %q, want Service::Process (steps=%v)", selectedSeed, pkt.UnknownsAndGaps.RecommendedNextSteps)
	}
	imp, err := comp.GetChangeImpact(selectedSeed, 2)
	if err != nil {
		t.Fatalf("GetChangeImpact(%q) failed: %v", selectedSeed, err)
	}
	if imp.Target != "Service::Process" || !slices.Contains(imp.AffectedFiles, "pkg/caller/caller.go") {
		t.Fatalf("GetChangeImpact(%q) did not resolve changed Service::Process + caller: target=%q affectedFiles=%v", selectedSeed, imp.Target, imp.AffectedFiles)
	}

	// Explicit Target override is preserved.
	pktExplicit, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{Target: "unchangedTopHelper"})
	if err != nil {
		t.Fatalf("GetReviewPacket explicit: %v", err)
	}
	foundExplicit := false
	for _, step := range pktExplicit.UnknownsAndGaps.RecommendedNextSteps {
		if strings.HasPrefix(step, "codegrapher intel impact unchangedTopHelper ") {
			foundExplicit = true
		}
	}
	if !foundExplicit {
		t.Fatalf("explicit target override not reflected in RecommendedNextSteps: %v", pktExplicit.UnknownsAndGaps.RecommendedNextSteps)
	}

	// Doc-only diff without symbols falls back cleanly to <target>.
	pktDoc, err := comp.GetReviewPacket(headSHA, docOnlySHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("GetReviewPacket doc-only: %v", err)
	}
	foundFallback := false
	for _, step := range pktDoc.UnknownsAndGaps.RecommendedNextSteps {
		if strings.HasPrefix(step, "codegrapher intel impact <target> ") {
			foundFallback = true
		}
	}
	if !foundFallback {
		t.Fatalf("doc-only diff expected <target> fallback, got: %v", pktDoc.UnknownsAndGaps.RecommendedNextSteps)
	}
}
