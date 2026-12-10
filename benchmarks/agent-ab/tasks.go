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
			HiddenTestPatch: strings.ReplaceAll(`diff --git a/openflange/compat_test.go b/openflange/compat_test.go
index 743a3ca..78465c7 100644
--- a/openflange/compat_test.go
+++ b/openflange/compat_test.go
@@ -950,3 +950,70 @@ flows:
 __SP__\t\tt.Fatalf("expected edge_contract critical break when edge guarantee contradicts producer idempotencyKey, got %+v", idemGuarRep.Findings)
 __SP__\t}
 }
+
+// N2 (intentional schema-negative fixtures): unknown keys on a flow edge (e.g. legacy contractTerms or typo expectation)
+// must produce StatusUncertain rather than silent compatible.
+func TestCompat_FlowEdgeUnknownKeysYieldUncertain(t *testing.T) {
+	legacyContractTermsYAML := `+"`"+`spec: openflange.org/flow/v0.1
+id: edge-legacy-contract-terms
+mode: declared
+systems:
+  producer:
+    kind: pipe
+    outputs:
+      events:
+        guarantees:
+          timing:
+            maxLatencyMs: 5000
+  consumer:
+    kind: pipe
+    inputs:
+      events: {}
+flows:
+  - id: p-to-c
+    from: producer.outputs.events
+    to: consumer.inputs.events
+    contractTerms:
+      timing:
+        slaLatencyMs: 100
+`+"`"+`
+	ctFlow, err := ParseFlowFile("edge-unknown-ct.flow.yaml", []byte(legacyContractTermsYAML))
+	if err != nil {
+		t.Fatal(err)
+	}
+	ctRep := AnalyzeFlowCompatibility(ctFlow)
+	if ctRep.Compatible || ctRep.Status != StatusUncertain || !hasFinding(ctRep, SeverityUncertain, "unknown_edge_key") {
+		t.Fatalf("expected StatusUncertain with unknown_edge_key finding for flows[].contractTerms, got status=%q compatible=%v findings=%+v",
+			ctRep.Status, ctRep.Compatible, ctRep.Findings)
+	}
+
+	typoExpectationYAML := `+"`"+`spec: openflange.org/flow/v0.1
+id: edge-typo-expectation
+mode: declared
+systems:
+  producer:
+    kind: pipe
+    outputs:
+      events: {}
+  consumer:
+    kind: pipe
+    inputs:
+      events: {}
+flows:
+  - id: p-to-c
+    from: producer.outputs.events
+    to: consumer.inputs.events
+    expectation:
+      completeness:
+        includeZeroValues: true
+`+"`"+`
+	typoFlow, err := ParseFlowFile("edge-unknown-typo.flow.yaml", []byte(typoExpectationYAML))
+	if err != nil {
+		t.Fatal(err)
+	}
+	typoRep := AnalyzeFlowCompatibility(typoFlow)
+	if typoRep.Compatible || typoRep.Status != StatusUncertain || !hasFinding(typoRep, SeverityUncertain, "unknown_edge_key") {
+		t.Fatalf("expected StatusUncertain with unknown_edge_key finding for flows[].expectation typo, got status=%q compatible=%v findings=%+v",
+			typoRep.Status, ctRep.Compatible, typoRep.Findings)
+	}
+}
`, "__SP__", " "),
			VerifyCommand: []string{"go", "test", "-count=1", "-run", "TestCompat_FlowEdgeUnknownKeysYieldUncertain", "./openflange/..."},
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
			HiddenTestPatch: strings.ReplaceAll(`diff --git a/pkg/sourceref/openflange_test.go b/pkg/sourceref/openflange_test.go
index 5270c67..db87079 100644
--- a/pkg/sourceref/openflange_test.go
+++ b/pkg/sourceref/openflange_test.go
@@ -103,6 +103,9 @@ func TestScanAndDetectOpenFlangeDirective(t *testing.T) {
 __SP__\tif got := ScanOpenFlangeDirective("// openflange:unknown openflange:///feed"); got != nil {
 __SP__\t\tt.Fatalf("invalid directive unexpectedly scanned: %+v", got)
 __SP__\t}
+	if got := ScanOpenFlangeDirective("// openflange:produces openflange:///feed#expectation:req-zero"); got != nil {
+		t.Fatalf("incompatible produces->expectation directive unexpectedly scanned: %+v", got)
+	}
 __SP__\tif got := ScanOpenFlangeDirective("% openflange:produces openflange:///feed#port:out"); got == nil || got.Relation != OpenFlangeProduces {
 __SP__\t\tt.Fatalf("valid comment directive not scanned: %+v", got)
 __SP__\t}
`, "__SP__", " "),
			VerifyCommand: []string{"go", "test", "-count=1", "-run", "TestScanAndDetectOpenFlangeDirective", "./pkg/sourceref/..."},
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
