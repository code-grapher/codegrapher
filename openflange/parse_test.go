package openflange

import (
	"slices"
	"strings"
	"testing"
)

func TestParsePipeManifestSafeYAML(t *testing.T) {
	manifest := `---
spec: openflange.org/pipe/v0.1
id: normalize-amount
version: 0.1.0
title: Normalize Amount
description: Normalizes amount using meaning://billing/invoice-amount and specscore:spec/features/billing#req:normalize
scope: record
cardinality: one-to-one
inputs:
  raw_amount:
    kind: records
    expectations:
      units: cents
      rounding: half_up
    meaning: meaning://billing/raw-amount
outputs:
  normalized_amount:
    kind: records
    guarantees:
      units: cents
      rounding: half_up
      zero_value_handling: preserve
    specscore: spec/features/billing#req:normalize
implementation:
  type: expression
  language: starlark
  expression: record
---
# Normalize Amount

Implements the [OpenFlange](https://openflange.org/) specification.
`
	doc, err := ParseFile("pipes/normalize-amount/OPENFLANGE.md", []byte(manifest))
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if doc.Kind != DocKindPipe {
		t.Fatalf("Kind = %q, want %q", doc.Kind, DocKindPipe)
	}
	if !doc.HasAttributionLink {
		t.Error("HasAttributionLink = false, want true")
	}
	if doc.Pipe == nil || doc.Pipe.ID != "normalize-amount" {
		t.Fatalf("unexpected pipe: %+v", doc.Pipe)
	}
	in := doc.Pipe.Inputs["raw_amount"]
	if in.Expectations.Units != "cents" || in.Expectations.Rounding != "half_up" {
		t.Errorf("unexpected input expectations: %+v", in.Expectations)
	}
	if !slices.Contains(in.MeaningRefs, "meaning://billing/raw-amount") {
		t.Errorf("missing input meaning ref: %v", in.MeaningRefs)
	}
	out := doc.Pipe.Outputs["normalized_amount"]
	if out.Guarantees.ZeroValueHandling != "preserve" {
		t.Errorf("ZeroValueHandling = %q, want preserve", out.Guarantees.ZeroValueHandling)
	}
	if !slices.Contains(out.SpecRefs, "spec/features/billing#req:normalize") {
		t.Errorf("missing output spec ref: %v", out.SpecRefs)
	}
}

func TestSafeYAMLRejectsUnsafeConstructs(t *testing.T) {
	cases := []struct {
		name string
		path string
		body string
	}{
		{
			name: "anchors-and-aliases",
			path: "flow.yaml",
			body: "spec: openflange.org/flow/v0.1\nnodes:\n  a: &base\n    pipe: p1\n  b: *base\n",
		},
		{
			name: "duplicate-keys",
			path: "flow.yaml",
			body: "spec: openflange.org/flow/v0.1\nnodes:\n  a:\n    pipe: p1\n  a:\n    pipe: p2\n",
		},
		{
			name: "custom-tag",
			path: "flow.yaml",
			body: "spec: openflange.org/flow/v0.1\nnodes:\n  a: !custom\n    pipe: p1\n",
		},
		{
			name: "multi-doc",
			path: "flow.yaml",
			body: "spec: openflange.org/flow/v0.1\nnodes:\n  a:\n    pipe: p1\n---\nspec: openflange.org/flow/v0.1\n",
		},
		{
			name: "utf8-bom",
			path: "flow.yaml",
			body: "\xEF\xBB\xBFspec: openflange.org/flow/v0.1\nnodes:\n  a:\n    pipe: p1\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseFile(tc.path, []byte(tc.body)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestAnalyzeFlowCompatibilityAndCompareFlows(t *testing.T) {
	baselineYAML := `
spec: openflange.org/flow/v0.1
id: billing-flow
provenance: declared
nodes:
  ingestor:
    pipe: billing-ingestor
    outputs:
      events:
        guarantees:
          cardinality: one-to-one
          completeness: complete
          zero_value_handling: preserve
          ordering: asc
          units: cents
          rounding: half_up
          timing: event_time
          freshness: max_lag:1m
          uniqueness: unique
          error_semantics: dead_letter
          interpretation: net
          defaults:
            tax_rate: standard
  biller:
    pipe: invoice-biller
    inputs:
      events:
        from: ingestor.outputs.events
        expectations:
          cardinality: one-to-one
          completeness: complete
          zero_value_handling: preserve
          ordering: asc
          units: cents
          rounding: half_up
          timing: event_time
          freshness: max_lag:5m
          uniqueness: unique
          error_semantics: dead_letter
          interpretation: net
          defaults:
            tax_rate: standard
        assumptions:
          - dimension: timezone
            expected: UTC
            documented: false
            provenance: discovered
`

	proposedYAML := `
spec: openflange.org/flow/v0.1
id: billing-flow
provenance: proposed
nodes:
  ingestor:
    pipe: billing-ingestor
    outputs:
      events:
        guarantees:
          cardinality: one-to-one
          completeness: partial_window
          zero_value_handling: drop_zero
          ordering: desc
          units: eur
          rounding: bankers
          timing: processing_time
          freshness: max_lag:10m
          uniqueness: duplicates_possible
          error_semantics: drop_invalid
          interpretation: gross
          defaults:
            tax_rate: 0%
  biller:
    pipe: invoice-biller
    inputs:
      events:
        from: ingestor.outputs.events
        expectations:
          cardinality: one-to-one
          completeness: complete
          zero_value_handling: preserve
          ordering: asc
          units: cents
          rounding: half_up
          timing: event_time
          freshness: max_lag:5m
          uniqueness: unique
          error_semantics: dead_letter
          interpretation: net
          defaults:
            tax_rate: standard
        assumptions:
          - dimension: timezone
            expected: UTC
            documented: false
            provenance: discovered
`

	baseFlow, err := ParseFlowFile("baseline.flow.yaml", []byte(baselineYAML))
	if err != nil {
		t.Fatalf("ParseFlowFile baseline: %v", err)
	}
	baseRep := AnalyzeFlowCompatibility(baseFlow)
	if !baseRep.Compatible {
		t.Fatalf("baseline Compatible = false, want true; findings=%+v", baseRep.Findings)
	}
	if baseRep.UndeclaredAssumptions != 1 {
		t.Fatalf("baseline UndeclaredAssumptions = %d, want 1 (timezone)", baseRep.UndeclaredAssumptions)
	}
	if !strings.Contains(baseRep.Disclaimer, "NOT proof") {
		t.Errorf("Disclaimer missing non-proof caveat: %q", baseRep.Disclaimer)
	}

	propFlow, err := ParseFlowFile("proposed.flow.yaml", []byte(proposedYAML))
	if err != nil {
		t.Fatalf("ParseFlowFile proposed: %v", err)
	}
	diff := CompareFlows(baseFlow, propFlow)
	if !diff.HasBreakingDiff {
		t.Fatal("HasBreakingDiff = false, want true")
	}
	if diff.ProposedReport.CriticalBreaks < 10 {
		t.Fatalf("ProposedReport.CriticalBreaks = %d, want >= 10", diff.ProposedReport.CriticalBreaks)
	}
	if !strings.Contains(diff.Disclaimer, "Rehearsal") {
		t.Errorf("Disclaimer should reference Rehearsal dynamic validation: %q", diff.Disclaimer)
	}
}
