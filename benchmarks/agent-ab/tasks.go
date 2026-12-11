package agentab

import "strings"

const (
	RepoCodeGrapher  = "code-grapher/codegrapher"
	RepoSpecScoreCLI = "specscore/specscore-cli"
)

// DefaultTasks returns curated multi-repo benchmark tasks derived from real commits
// across code-grapher/codegrapher and specscore/specscore-cli, including a
// graph-neutral task so graph tools cannot artificially win on localized edits.
func DefaultTasks() []TaskSpec {
	return []TaskSpec{
		{
			ID:           "cg-flowedge-unknown-keys",
			Repo:         RepoCodeGrapher,
			Category:     "graph-dependent",
			Description:  "Capture unrecognized YAML keys on OpenFlange FlowEdge definitions and report StatusUncertain in AnalyzeFlowCompatibility.",
			BaseCommit:   "c526590",
			SourceCommit: "eddde35",
			Prompt: strings.TrimSpace(`In the openflange package, unrecognized YAML keys on a FlowEdge (excluding x- extension keys) are currently silently ignored during YAML unmarshaling, causing AnalyzeFlowCompatibility to report StatusCompatible even when an edge uses legacy or typoed keys like contractTerms or expectation.

Update FlowEdge YAML parsing, flow normalization, and AnalyzeFlowCompatibility so any unknown key on a FlowEdge (not starting with "x-") is captured and emitted as a CompatibilityFinding with SeverityUncertain (Dimension "unknown_edge_key"), resulting in StatusUncertain and Compatible == false.

Run the existing openflange tests to verify nothing regresses.`),
			HiddenTestFiles: []HiddenTestFile{
				{
					RelPath: "openflange/agentab_hidden_n2_test.go",
					Content: `package openflange

import "testing"

func agentABHasFinding(rep *CompatibilityReport, sev Severity, dim string) bool {
	for _, f := range rep.Findings {
		if f.Severity == sev && f.Dimension == dim {
			return true
		}
	}
	return false
}

func TestHidden_FlowEdgeUnknownKeysYieldUncertain(t *testing.T) {
	legacyContractTermsYAML := ` + "`" + `spec: openflange.org/flow/v0.1
id: edge-legacy-contract-terms
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          timing:
            maxLatencyMs: 5000
  consumer:
    kind: pipe
    inputs:
      events: {}
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
    contractTerms:
      timing:
        slaLatencyMs: 100
` + "`" + `
	ctFlow, err := ParseFlowFile("edge-unknown-ct.flow.yaml", []byte(legacyContractTermsYAML))
	if err != nil {
		t.Fatal(err)
	}
	ctRep := AnalyzeFlowCompatibility(ctFlow)
	if ctRep.Compatible || ctRep.Status != StatusUncertain || !agentABHasFinding(ctRep, SeverityUncertain, "unknown_edge_key") {
		t.Fatalf("expected StatusUncertain with unknown_edge_key finding for flows[].contractTerms, got status=%q compatible=%v findings=%+v",
			ctRep.Status, ctRep.Compatible, ctRep.Findings)
	}

	typoExpectationYAML := ` + "`" + `spec: openflange.org/flow/v0.1
id: edge-typo-expectation
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events: {}
  consumer:
    kind: pipe
    inputs:
      events: {}
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
    expectation:
      completeness:
        includeZeroValues: true
` + "`" + `
	typoFlow, err := ParseFlowFile("edge-unknown-typo.flow.yaml", []byte(typoExpectationYAML))
	if err != nil {
		t.Fatal(err)
	}
	typoRep := AnalyzeFlowCompatibility(typoFlow)
	if typoRep.Compatible || typoRep.Status != StatusUncertain || !agentABHasFinding(typoRep, SeverityUncertain, "unknown_edge_key") {
		t.Fatalf("expected StatusUncertain with unknown_edge_key finding for flows[].expectation typo, got status=%q compatible=%v findings=%+v",
			typoRep.Status, typoRep.Compatible, typoRep.Findings)
	}
}
`,
				},
			},
			VerifyCommand: []string{"go", "test", "-count=1", "-run", "TestHidden_FlowEdgeUnknownKeysYieldUncertain", "./openflange/..."},
		},
		{
			ID:           "specscore-sourceref-relation",
			Repo:         RepoSpecScoreCLI,
			Category:     "graph-dependent",
			Description:  "Validate OpenFlange relation compatibility inside ScanOpenFlangeDirective in pkg/sourceref.",
			BaseCommit:   "3b9a319",
			SourceCommit: "9a36765",
			Prompt: strings.TrimSpace(`In pkg/sourceref, ScanOpenFlangeDirective parses comment-prefixed OpenFlange directives but does not validate relation/target compatibility (for example, an incompatible produces->expectation directive such as "// openflange:produces openflange:///feed#expectation:req-zero").

Update ScanOpenFlangeDirective so directives failing ValidateOpenFlangeDirective return nil. Verify with go test ./pkg/sourceref/....`),
			HiddenTestFiles: []HiddenTestFile{
				{
					RelPath: "pkg/sourceref/agentab_hidden_relation_test.go",
					Content: `package sourceref

import "testing"

func TestHidden_ScanOpenFlangeDirectiveRejectsIncompatibleRelation(t *testing.T) {
	if got := ScanOpenFlangeDirective("// openflange:produces openflange:///feed#expectation:req-zero"); got != nil {
		t.Fatalf("incompatible produces->expectation directive unexpectedly scanned: %+v", got)
	}
	if got := ScanOpenFlangeDirective("% openflange:produces openflange:///feed#port:out"); got == nil || got.Relation != OpenFlangeProduces {
		t.Fatalf("valid comment directive not scanned: %+v", got)
	}
}
`,
				},
			},
			VerifyCommand: []string{"go", "test", "-count=1", "-run", "TestHidden_ScanOpenFlangeDirectiveRejectsIncompatibleRelation", "./pkg/sourceref/..."},
		},
		{
			ID:          "cg-graph-neutral-scope-label",
			Repo:        RepoCodeGrapher,
			Category:    "graph-neutral",
			Description: "Graph-neutral localized normalization: make parseSharingScope in internal/cli/intel.go case-insensitive.",
			BaseCommit:  "908114b",
			Prompt: strings.TrimSpace(`In internal/cli/intel.go, parseSharingScope currently trims whitespace but requires exact lowercase scope names.

Make parseSharingScope accept case-insensitive scope names (e.g., " Team " or "PUBLIC_COLLECTIVE") while preserving the exact error format on invalid values. Verify with go test ./internal/cli/....`),
			HiddenTestFiles: []HiddenTestFile{
				{
					RelPath: "internal/cli/scope_parse_hidden_test.go",
					Content: `package cli

import (
	"testing"

	"github.com/specscore/codegrapher/intelligence"
)

func TestHiddenParseSharingScopeCaseInsensitive(t *testing.T) {
	cases := []struct {
		raw  string
		want intelligence.SharingScope
	}{
		{" Team ", intelligence.ScopeTeam},
		{"REPOSITORY", intelligence.ScopeRepository},
		{"Public_Collective", intelligence.ScopePublicCollective},
	}
	for _, tc := range cases {
		got, err := parseSharingScope(tc.raw)
		if err != nil {
			t.Fatalf("parseSharingScope(%q) error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("parseSharingScope(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if _, err := parseSharingScope("bogus_scope"); err == nil {
		t.Fatalf("expected error for bogus_scope")
	}
}
`,
				},
			},
			VerifyCommand: []string{"go", "test", "-count=1", "-run", "TestHiddenParseSharingScopeCaseInsensitive", "./internal/cli/..."},
		},
		{
			ID:           "cg-unlocalized-unverified-pin-cache-and-affected",
			Repo:         RepoCodeGrapher,
			Category:     "unlocalized-cross-package",
			Description:  "Unlocalized discovery: skip writing unverified federation pin results to intelligence cache and fix review-packet --affected recommendations.",
			BaseCommit:   "6054cec",
			SourceCommit: "8e83f0f",
			Prompt: strings.TrimSpace(`Two cross-file reliability issues affect change impact and review-packet intelligence:

1. Whenever cross-repo federation pin checks produce any status other than verified (such as a pin mismatch or inconclusive offline pin check), both change-impact analysis and review-packet compilation still write the unverified result into the intelligence cache. Update both paths so any unverified federation pin skips writing to the cache and repeated identical calls report CacheHit == false.
2. When building review-packet verification recommendations for matched rehearsal scenarios, the --affected flag is wrongly given scenario file paths directly instead of JSON impact output. Pass matched scenario files positionally to "specscore rehearse run --compare <base>..<head> <files...>", and emit a separate pipeline step running "codegrapher intel impact <target> --format json" into a JSON file passed via "--affected".

Run the intelligence package tests to verify the fix.`),
			HiddenTestFiles: []HiddenTestFile{
				{
					RelPath: "intelligence/agentab_hidden_unverified_pin_test.go",
					Content: `package intelligence_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
)

func agentABRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func agentABInitGit(t *testing.T, dir string) {
	t.Helper()
	agentABRunGit(t, dir, "init", "-q")
	agentABRunGit(t, dir, "config", "user.email", "ab@example.com")
	agentABRunGit(t, dir, "config", "user.name", "AB")
}

func agentABWriteFile(t *testing.T, root, rel, content string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHidden_UnverifiedPinCacheAndAffected(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())

	consumerDir := t.TempDir()
	agentABInitGit(t, consumerDir)
	agentABRunGit(t, consumerDir, "remote", "add", "origin", "https://github.com/acme/consumer.git")
	agentABWriteFile(t, consumerDir, "go.mod", "module example.com/cons\n\ngo 1.24\n")
	agentABWriteFile(t, consumerDir, "flows/consume.flow.yaml", "spec: openflange.org/flow/v0.1\nid: cons\n")
	agentABRunGit(t, consumerDir, "add", ".")
	agentABRunGit(t, consumerDir, "commit", "-q", "-m", "consumer init")

	repoDir := t.TempDir()
	agentABInitGit(t, repoDir)
	agentABRunGit(t, repoDir, "remote", "add", "origin", "https://github.com/acme/billing.git")
	agentABWriteFile(t, repoDir, "go.mod", "module example.com/billing\n\ngo 1.24\n")
	agentABWriteFile(t, repoDir, "ledger/charge.go", ` + "`" + `package ledger
// specscore: billing-core#ac:compute-charge
func ComputeCharge(cents int) int {
	// openflange:produces openflange:///billing-flow#port:producer.outputs.charges
	return cents
}
` + "`" + `)
	agentABWriteFile(t, repoDir, "flows/billing.flow.yaml", ` + "`" + `spec: openflange.org/flow/v0.1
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
` + "`" + `)
	agentABWriteFile(t, repoDir, "spec/features/billing-core/README.md", "# Feature: Billing Core\n\n#### REQ: charge\n\n##### AC: compute-charge\n")
	agentABWriteFile(t, repoDir, "spec/features/billing-core/_tests/charge.md", "---\nverifies:\n  - billing-core#ac:compute-charge\n---\n# Test\n")
	agentABRunGit(t, repoDir, "add", ".")
	agentABRunGit(t, repoDir, "commit", "-q", "-m", "base")
	baseSHA := agentABRunGit(t, repoDir, "rev-parse", "HEAD")

	// Rewrite consumer flow pinning baseSHA before advancing repoDir to headSHA.
	agentABWriteFile(t, consumerDir, "flows/consume.flow.yaml", ` + "`" + `spec: openflange.org/flow/v0.1
id: billing-consumer
pins:
  - repo: github.com/acme/billing
    ref: ` + "`" + `+baseSHA+` + "`" + `
nodes:
  src:
    pipe: openflange://github.com/acme/billing/billing-flow?ref=` + "`" + `+baseSHA+` + "`" + `#port:producer.outputs.charges
    outputs:
      charges:
        kind: records
  sink:
    inputs:
      in:
        kind: records
        expectations:
          units:
            id: e_cents
            unit: cents
flows:
  - id: f1
    from: src.outputs.charges
    to: sink.inputs.in
` + "`" + `)
	agentABRunGit(t, consumerDir, "add", ".")
	agentABRunGit(t, consumerDir, "commit", "-q", "-m", "pin base")

	agentABWriteFile(t, repoDir, "ledger/charge.go", ` + "`" + `package ledger
// specscore: billing-core#ac:compute-charge
func ComputeCharge(cents int) int {
	// openflange:produces openflange:///billing-flow#port:producer.outputs.charges
	return cents * 2
}
` + "`" + `)
	agentABRunGit(t, repoDir, "add", ".")
	agentABRunGit(t, repoDir, "commit", "-q", "-m", "head")
	headSHA := agentABRunGit(t, repoDir, "rev-parse", "HEAD")

	idx, _, err := indexer.Init(repoDir, indexer.Options{})
	if err != nil {
		t.Fatalf("indexer.Init: %v", err)
	}
	defer func() { _ = idx.Close() }()

	fedReg, err := federation.NewRegistry(map[string]string{
		"github.com/acme/consumer": consumerDir,
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	comp := intelligence.NewMultiStoreCompiler(
		idx.Stores(),
		intelligence.WithProjectRoot(repoDir),
		intelligence.WithCache(intelligence.NewMemoryCache()),
		intelligence.WithFederationRegistry(fedReg),
	)

	imp1, err := comp.GetChangeImpact("ComputeCharge", 2)
	if err != nil {
		t.Fatalf("GetChangeImpact 1: %v", err)
	}
	if len(imp1.PinVerifications) == 0 || imp1.PinVerifications[0].Status != federation.StatusPinMismatch {
		t.Fatalf("expected impact pin_mismatch status, got %+v", imp1.PinVerifications)
	}
	if imp1.Node != nil && imp1.Node.CacheHit {
		t.Fatalf("expected cold miss for impact")
	}
	imp2, err := comp.GetChangeImpact("ComputeCharge", 2)
	if err != nil {
		t.Fatalf("GetChangeImpact 2: %v", err)
	}
	if imp2.Node != nil && imp2.Node.CacheHit {
		t.Fatalf("expected unverified federation pin to skip caching GetChangeImpact")
	}

	pkt1, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("GetReviewPacket 1: %v", err)
	}
	if len(pkt1.Contracts.PinVerifications) == 0 || pkt1.Contracts.PinVerifications[0].Status != federation.StatusPinMismatch {
		t.Fatalf("expected pin_mismatch status, got %+v", pkt1.Contracts.PinVerifications)
	}
	pkt2, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatalf("GetReviewPacket 2: %v", err)
	}
	if pkt2.Node != nil && pkt2.Node.CacheHit {
		t.Fatalf("expected unverified federation pin to skip caching GetReviewPacket")
	}

	sawImpactPipe := false
	for _, step := range pkt1.UnknownsAndGaps.RecommendedNextSteps {
		if strings.Contains(step, "_tests/") && strings.Contains(step, "--affected") {
			t.Fatalf("--affected must not receive scenario markdown paths directly: %q", step)
		}
		if strings.Contains(step, "codegrapher intel impact") && strings.Contains(step, "--affected ") {
			sawImpactPipe = true
		}
	}
	if !sawImpactPipe {
		t.Fatalf("expected codegrapher intel impact -> --affected pipeline step, got %v", pkt1.UnknownsAndGaps.RecommendedNextSteps)
	}
}
`,
				},
			},
			VerifyCommand: []string{"go", "test", "-count=1", "-run", "TestHidden_UnverifiedPinCacheAndAffected", "./intelligence/..."},
		},
		{
			ID:          "cg-unlocalized-review-packet-max-files",
			Repo:        RepoCodeGrapher,
			Category:    "unlocalized-cross-package",
			Description: "Unlocalized 3-package discovery: wire MaxFiles across CLI (--max-files), MCP (codegraph_review_packet maxFiles), and intelligence cache keys.",
			BaseCommit:  "8e83f0f",
			Prompt: strings.TrimSpace(`Expose max-files bounding end-to-end across the CLI, MCP server, and intelligence compiler for review-packet generation:

1. In the CLI subcommand for intel review-packet, add an integer --max-files flag (default 50) and pass it into ReviewPacketOptions.MaxFiles.
2. In the MCP server schema and handler for codegraph_review_packet, add an optional integer/number maxFiles parameter and forward it into ReviewPacketOptions.MaxFiles.
3. Include the normalized MaxFiles value in the review-packet cache key so compiling a diff with MaxFiles=1 followed immediately by MaxFiles=10 (or vice versa) does not hit the stale cached entry from a different MaxFiles limit.

Verify across intelligence, CLI, and MCP tests.`),
			HiddenTestFiles: []HiddenTestFile{
				{
					RelPath: "intelligence/agentab_hidden_maxfiles_cache_test.go",
					Content: `package intelligence_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
)

func TestHidden_ReviewPacketMaxFilesCacheKey(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	repoDir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.email", "ab@example.com")
	runGit("config", "user.name", "AB")
	if err := os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module example.com/mf\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "a.go"), []byte("package mf\nfunc A() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "b.go"), []byte("package mf\nfunc B() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	baseSHA := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(repoDir, "a.go"), []byte("package mf\nfunc A() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "b.go"), []byte("package mf\nfunc B() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "head")
	headSHA := runGit("rev-parse", "HEAD")

	idx, _, err := indexer.Init(repoDir, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()

	comp := intelligence.NewMultiStoreCompiler(
		idx.Stores(),
		intelligence.WithProjectRoot(repoDir),
		intelligence.WithCache(intelligence.NewMemoryCache()),
	)
	p1, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{MaxFiles: 1})
	if err != nil {
		t.Fatalf("MaxFiles=1: %v", err)
	}
	if len(p1.ChangedFiles) != 1 {
		t.Fatalf("MaxFiles=1 ChangedFiles len = %d, want 1", len(p1.ChangedFiles))
	}
	p2, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{MaxFiles: 10})
	if err != nil {
		t.Fatalf("MaxFiles=10: %v", err)
	}
	if p2.Node != nil && p2.Node.CacheHit {
		t.Fatalf("expected cache miss when MaxFiles changed from 1 to 10")
	}
	if len(p2.ChangedFiles) != 2 {
		t.Fatalf("MaxFiles=10 ChangedFiles len = %d, want 2", len(p2.ChangedFiles))
	}
}
`,
				},
				{
					RelPath: "internal/cli/agentab_hidden_maxfiles_cli_test.go",
					Content: `package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
)

func TestHidden_ReviewPacketMaxFilesCLI(t *testing.T) {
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
	runGit("config", "user.email", "ab@example.com")
	runGit("config", "user.name", "AB")
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/climf\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "one.go"), []byte("package climf\nfunc One() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "two.go"), []byte("package climf\nfunc Two() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	baseSHA := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(projDir, "one.go"), []byte("package climf\nfunc One() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "two.go"), []byte("package climf\nfunc Two() int { return 2 }\n"), 0o644); err != nil {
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

	out, err := runIntelCLI(t, "review-packet", "--base", baseSHA, "--head", headSHA, "--max-files", "1", "--path", projDir, "--json")
	if err != nil {
		t.Fatalf("review-packet --max-files 1: %v", err)
	}
	var pkt intelligence.ReviewPacket
	if err := json.Unmarshal([]byte(out), &pkt); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(pkt.ChangedFiles) != 1 {
		t.Fatalf("CLI --max-files 1 returned %d ChangedFiles, want 1", len(pkt.ChangedFiles))
	}
}
`,
				},
				{
					RelPath: "mcp/agentab_hidden_maxfiles_mcp_test.go",
					Content: `package mcp_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
	"github.com/specscore/codegrapher/mcp"
)

func TestHidden_ReviewPacketMaxFilesMCP(t *testing.T) {
	t.Setenv("CODEGRAPH_MCP_INTELLIGENCE", "1")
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
	runGit("config", "user.email", "ab@example.com")
	runGit("config", "user.name", "AB")
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/mcpmf\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "one.go"), []byte("package mcpmf\nfunc One() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "two.go"), []byte("package mcpmf\nfunc Two() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	baseSHA := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(projDir, "one.go"), []byte("package mcpmf\nfunc One() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "two.go"), []byte("package mcpmf\nfunc Two() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "head")
	headSHA := runGit("rev-parse", "HEAD")

	idx, _, err := indexer.Init(projDir, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()

	backend := mcp.NewMultiBackend(idx.Stores(), projDir)
	client := startTestMCPServer(t, mcp.NewServer(backend))

	listResp := client.call(1, "tools/list", nil)
	resMap, _ := listResp["result"].(map[string]any)
	rawTools, _ := resMap["tools"].([]any)
	hasMaxFilesProp := false
	for _, rt := range rawTools {
		tm, _ := rt.(map[string]any)
		if tm["name"] == "codegraph_review_packet" {
			schema, _ := tm["inputSchema"].(map[string]any)
			props, _ := schema["properties"].(map[string]any)
			if _, ok := props["maxFiles"]; ok {
				hasMaxFilesProp = true
			}
		}
	}
	if !hasMaxFilesProp {
		t.Fatalf("codegraph_review_packet inputSchema missing maxFiles property")
	}

	outText, isErr := client.callToolText(2, "codegraph_review_packet", map[string]any{
		"baseRef":  baseSHA,
		"headRef":  headSHA,
		"maxFiles": 1,
	})
	if isErr {
		t.Fatalf("codegraph_review_packet failed: %s", outText)
	}
	var pkt intelligence.ReviewPacket
	if err := json.Unmarshal([]byte(outText), &pkt); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(pkt.ChangedFiles) != 1 {
		t.Fatalf("MCP maxFiles=1 returned %d ChangedFiles, want 1", len(pkt.ChangedFiles))
	}
}
`,
				},
			},
			VerifyCommand: []string{"go", "test", "-count=1", "-run", "TestHidden_ReviewPacketMaxFiles", "./intelligence/...", "./internal/cli/...", "./mcp/..."},
		},
		{
			ID:           "specscore-unlocalized-code-deps-ignore-and-long-lines",
			Repo:         RepoSpecScoreCLI,
			Category:     "unlocalized-cross-package",
			Description:  "Unlocalized cross-package discovery: exclude gitignored files during glob expansion and skip over-long lines with stderr warnings in code deps.",
			BaseCommit:   "cfb4a17a",
			SourceCommit: "a734580b",
			Prompt: strings.TrimSpace(`Two cross-cutting bugs affect "specscore code deps":

1. Glob expansion enumerates every file in the directory tree instead of respecting Git ignore rules, so inside a git work tree build artifacts and dangling symlinks inside gitignored directories get opened and read. Inside a git work tree, restrict glob candidates to files git does not ignore (tracked files plus non-ignored untracked files via git ls-files), while continuing to walk all files outside a git work tree.
2. Scanning a file whose line exceeds the buffered scanner's 64 KiB token limit aborts the entire scan instead of skipping that file. Skip any file hitting bufio.ErrTooLong so none of its partial references count, and emit a sorted warning line on stderr for each skipped file when running "code deps" without altering stdout or failing the exit code.

Verify across the affected packages.`),
			HiddenTestFiles: []HiddenTestFile{
				{
					RelPath: "pkg/sourceref/agentab_hidden_ignore_longline_test.go",
					Content: `package sourceref

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHidden_CodeDepsIgnoreAndLongLineScan(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	longLine := strings.Repeat("x", 70*1024) + "\n"
	mustWrite(".gitignore", "/ignored-build/\n")
	mustWrite("ignored-build/artifact.go", "// specscore:feature/a#REQ:b\n")
	mustWrite("kept.go", "// specscore:feature/a#REQ:b\n")
	mustWrite("long.txt", "// specscore:feature/a#REQ:b\n"+longLine)
	if out, err := exec.Command("git", "-C", root, "init", "-b", "main").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	matches, err := ExpandGlobPattern("**/*")
	if err != nil {
		t.Fatalf("ExpandGlobPattern: %v", err)
	}
	if slices.Contains(matches, "ignored-build/artifact.go") {
		t.Fatalf("gitignored path included in ExpandGlobPattern: %v", matches)
	}
	if !slices.Contains(matches, "kept.go") {
		t.Fatalf("non-ignored path missing from ExpandGlobPattern: %v", matches)
	}

	res, err := ScanFiles([]string{"kept.go", "long.txt"})
	if err != nil {
		t.Fatalf("ScanFiles must skip oversized-line file instead of failing: %v", err)
	}
	if refs := res.FileRefs["long.txt"]; len(refs) > 0 {
		t.Fatalf("partial reference leaked from skipped oversized file: %+v", refs)
	}
	if refs := res.FileRefs["kept.go"]; len(refs) == 0 {
		t.Fatalf("expected reference from kept.go, got %+v", res.FileRefs)
	}
}
`,
				},
				{
					RelPath: "internal/cli/agentab_hidden_code_deps_warn_test.go",
					Content: `package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/specscore/specscore-cli/pkg/projectdef"
)

func TestHidden_CodeDepsIgnoreAndLongLineCLI(t *testing.T) {
	root := t.TempDir()
	if err := projectdef.WriteSpecConfig(root, projectdef.SpecConfig{}); err != nil {
		t.Fatal(err)
	}
	longLine := strings.Repeat("x", 70*1024) + "\n"
	for rel, body := range map[string]string{
		"spec/features/x/README.md":    "# Feature\n\n#### REQ: y\n",
		"source.go":                    "// specscore:feature/x#REQ:y\n",
		".gitignore":                   "/.lake/\n",
		".lake/build/bin/formal-audit": longLine,
		"data/blob.bin":                longLine,
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", root, "init", "-b", "main").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	withCwd(t, root)
	out, errOut, err := runCode(t, "deps", "--check")
	if err != nil {
		t.Fatalf("--check must succeed: %v\nstderr=%s", err, errOut)
	}
	if out != "spec/features/x#REQ:y\n" {
		t.Fatalf("stdout = %q, want only source.go ref", out)
	}
	if strings.Contains(out+errOut, ".lake") {
		t.Fatalf("gitignored .lake leaked: stdout=%q stderr=%q", out, errOut)
	}
	if !strings.Contains(errOut, "data/blob.bin") || !strings.Contains(strings.ToLower(errOut), "skip") {
		t.Fatalf("expected stderr warning mentioning skipped data/blob.bin, got %q", errOut)
	}
}
`,
				},
			},
			VerifyCommand: []string{"go", "test", "-count=1", "-run", "TestHidden_CodeDepsIgnoreAndLongLine", "./pkg/sourceref/...", "./internal/cli/..."},
		},
	}
}
