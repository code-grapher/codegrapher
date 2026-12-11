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
	}
}
