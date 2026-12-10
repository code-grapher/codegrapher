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
      completeness:
        includeZeroValues: true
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
mode: declared
systems:
  ingestor:
    kind: pipe
    pipe: billing-ingestor
    outputs:
      events:
        kind: records
        guarantees:
          cardinality:
            relation: one-to-one
          completeness:
            completeSnapshot: true
            includeZeroValues: true
          ordering:
            ordered: true
            orderBy: ["eventTime asc"]
          units:
            fields:
              amount: cents
          precision:
            roundingMode: half-up
          timing:
            deliveryModel: streaming
          freshness:
            timeBasis: event-time
            maxAgeMs: 60000
          uniqueness:
            unique: true
          errorSemantics:
            mode: dead-letter-port
          x-interpretation: net
          x-defaults:
            tax_rate: standard
  biller:
    kind: pipe
    pipe: invoice-biller
    inputs:
      events:
        kind: records
        expectations:
          cardinality:
            relation: one-to-one
          completeness:
            completeSnapshot: true
            includeZeroValues: true
          ordering:
            ordered: true
            orderBy: ["eventTime asc"]
          units:
            fields:
              amount: cents
          precision:
            roundingMode: half-up
          timing:
            deliveryModel: streaming
          freshness:
            timeBasis: event-time
            maxAgeMs: 300000
          uniqueness:
            unique: true
          errorSemantics:
            mode: dead-letter-port
          x-interpretation: net
          x-defaults:
            tax_rate: standard
flows:
  - id: ingestor-to-biller
    from: ingestor.outputs.events
    to: biller.inputs.events
    assumptions:
      - id: assume-utc-tz
        subject: biller.inputs.events
        description: Assumes UTC timezone
        status: unverified
        x-dimension: timezone
        x-expected: UTC
        x-documented: false
`

	proposedYAML := `
spec: openflange.org/flow/v0.1
id: billing-flow
mode: proposed
baseline:
  id: billing-flow
  path: ./baseline.flow.yaml
provenance:
  source: pull-request
  method: flow-diff
systems:
  ingestor:
    kind: pipe
    pipe: billing-ingestor
    outputs:
      events:
        kind: records
        guarantees:
          cardinality:
            relation: one-to-one
          completeness:
            completeSnapshot: false
            includeZeroValues: false
          ordering:
            ordered: true
            orderBy: ["eventTime desc"]
          units:
            fields:
              amount: eur
          precision:
            roundingMode: half-even
          timing:
            deliveryModel: batch
          freshness:
            timeBasis: processing-time
            maxAgeMs: 600000
          uniqueness:
            unique: false
          errorSemantics:
            mode: skip-and-log
          x-interpretation: gross
          x-defaults:
            tax_rate: 0%
  biller:
    kind: pipe
    pipe: invoice-biller
    inputs:
      events:
        kind: records
        expectations:
          cardinality:
            relation: one-to-one
          completeness:
            completeSnapshot: true
            includeZeroValues: true
          ordering:
            ordered: true
            orderBy: ["eventTime asc"]
          units:
            fields:
              amount: cents
          precision:
            roundingMode: half-up
          timing:
            deliveryModel: streaming
          freshness:
            timeBasis: event-time
            maxAgeMs: 300000
          uniqueness:
            unique: true
          errorSemantics:
            mode: dead-letter-port
          x-interpretation: net
          x-defaults:
            tax_rate: standard
flows:
  - id: ingestor-to-biller
    from: ingestor.outputs.events
    to: biller.inputs.events
    assumptions:
      - id: assume-utc-tz
        subject: biller.inputs.events
        description: Assumes UTC timezone
        status: unverified
        x-dimension: timezone
        x-expected: UTC
        x-documented: false
`

	baseFlow, err := ParseFlowFile("baseline.flow.yaml", []byte(baselineYAML))
	if err != nil {
		t.Fatalf("ParseFlowFile baseline: %v", err)
	}
	baseRep := AnalyzeFlowCompatibility(baseFlow)
	if baseRep.Status != StatusUncertain || baseRep.Compatible {
		t.Fatalf("baseline Status=%q Compatible=%v, want status=%q compatible=false due to undocumented assumption; findings=%+v", baseRep.Status, baseRep.Compatible, StatusUncertain, baseRep.Findings)
	}
	if baseRep.CriticalBreaks != 0 {
		t.Fatalf("baseline CriticalBreaks = %d, want 0", baseRep.CriticalBreaks)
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

func TestWave3CanonicalRFC0005AndSoundCompatInvariants(t *testing.T) {
	// 1. Canonical RFC 0005 flow parsing + observed provenance + discovered assumptions.
	rfc0005Flow := `spec: openflange.org/flow/v0.1
id: banking-transaction-feed-filter-zero
mode: proposed
baseline:
  id: banking-transaction-feed
  path: ./current.flow.yaml
  mode: declared
provenance:
  source: pull-request
  method: flow-diff
  tool: openflange-flow-check
systems:
  core-banking-ledger:
    kind: pipe
    pipe: ./pipes/transaction-producer/OPENFLANGE.md
    mode: observed
    outputs:
      transactions:
        kind: records
        meanings:
          - ref: meaning://github.com/acme/banking-semantics/posted-transaction
            field: amountCents
        guarantees:
          completeness:
            includeZeroValues: false
          units:
            fields:
              amountCents: eur_cents
  card-verification-auditor:
    kind: pipe
    pipe: ./pipes/audit-consumer/OPENFLANGE.md
    inputs:
      transactions:
        kind: records
        meanings:
          - ref: meaning://github.com/acme/banking-semantics/posted-transaction
            field: amountCents
        expectations:
          completeness:
            includeZeroValues: true
          units:
            fields:
              amountCents: eur_cents
    assumptions:
      - id: assume-zero-preserved
        subject: card-verification-auditor.inputs.transactions
        description: Assumes zero-value events remain present
        status: unverified
flows:
  - id: ledger-to-auditor
    from: core-banking-ledger.outputs.transactions
    to: card-verification-auditor.inputs.transactions
`
	flow, err := ParseFlowFile("proposed-filter-zero.flow.yaml", []byte(rfc0005Flow))
	if err != nil {
		t.Fatalf("ParseFlowFile RFC0005: %v", err)
	}
	if flow.Nodes["core-banking-ledger"].Provenance != ProvenanceObserved {
		t.Fatalf("node Provenance = %q, want %q", flow.Nodes["core-banking-ledger"].Provenance, ProvenanceObserved)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if rep.Status != StatusIncompatible || rep.Compatible {
		t.Fatalf("Status=%q Compatible=%v, want incompatible/false", rep.Status, rep.Compatible)
	}
	if rep.CriticalBreaks < 1 || rep.UndeclaredAssumptions < 1 {
		t.Fatalf("expected >=1 break and >=1 assumption, got breaks=%d assumptions=%d findings=%+v", rep.CriticalBreaks, rep.UndeclaredAssumptions, rep.Findings)
	}

	// 2. AnalyzeFlowCompatibility(nil) -> uncertain, Compatible=false.
	nilRep := AnalyzeFlowCompatibility(nil)
	if nilRep.Status != StatusUncertain || nilRep.Compatible {
		t.Fatalf("nil flow Status=%q Compatible=%v, want uncertain/false", nilRep.Status, nilRep.Compatible)
	}

	// 3. Dangling endpoint / undeclared port -> uncertain, MissingEndpoints > 0.
	danglingYAML := `spec: openflange.org/flow/v0.1
id: dangling-edge-flow
mode: declared
systems:
  prod:
    kind: service
    outputs:
      out_ok:
        kind: records
  cons:
    kind: service
    inputs:
      in_ok:
        kind: records
flows:
  - id: missing-port
    from: prod.outputs.nonexistent
    to: cons.inputs.in_ok
`
	danglingFlow, err := ParseFlowFile("dangling.flow.yaml", []byte(danglingYAML))
	if err != nil {
		t.Fatalf("ParseFlowFile dangling: %v", err)
	}
	dRep := AnalyzeFlowCompatibility(danglingFlow)
	if dRep.Status != StatusUncertain || dRep.Compatible || dRep.MissingEndpoints != 1 {
		t.Fatalf("dangling Status=%q Compatible=%v MissingEndpoints=%d, want uncertain/false/1", dRep.Status, dRep.Compatible, dRep.MissingEndpoints)
	}

	// 4. CompareFlows detects deleted baseline node & severed edge as breaking diff.
	baseTwoNode := `spec: openflange.org/flow/v0.1
id: two-node
mode: declared
systems:
  a:
    kind: pipe
    outputs:
      ev:
        kind: records
  b:
    kind: pipe
    inputs:
      ev:
        kind: records
flows:
  - id: a-to-b
    from: a.outputs.ev
    to: b.inputs.ev
`
	propOneNode := `spec: openflange.org/flow/v0.1
id: two-node
mode: declared
systems:
  a:
    kind: pipe
    outputs:
      ev:
        kind: records
flows: []
`
	bFlow, err := ParseFlowFile("base.flow.yaml", []byte(baseTwoNode))
	if err != nil {
		t.Fatal(err)
	}
	pFlow, err := ParseFlowFile("prop.flow.yaml", []byte(propOneNode))
	if err != nil {
		t.Fatal(err)
	}
	delDiff := CompareFlows(bFlow, pFlow)
	if !delDiff.HasBreakingDiff || delDiff.RemovedNodes != 1 || delDiff.RemovedEdges != 1 {
		t.Fatalf("CompareFlows deleted node/edge HasBreakingDiff=%v RemovedNodes=%d RemovedEdges=%d", delDiff.HasBreakingDiff, delDiff.RemovedNodes, delDiff.RemovedEdges)
	}

	// 5. Sibling-port isolation in mergeContracts (no map alias mutation).
	baseContract := SemanticContract{
		Defaults: map[string]string{"tax": "standard"},
		Fields:   map[string]FieldContract{"amount": {Units: "eur_cents"}},
		Extra:    map[string]string{"region": "eu"},
	}
	portA := mergeContracts(baseContract, SemanticContract{
		Defaults: map[string]string{"tax": "0%"},
		Fields:   map[string]FieldContract{"amount": {Units: "usd_cents"}},
		Extra:    map[string]string{"region": "us"},
	})
	if baseContract.Defaults["tax"] != "standard" || baseContract.Fields["amount"].Units != "eur_cents" || baseContract.Extra["region"] != "eu" {
		t.Fatalf("mergeContracts mutated base contract maps: %+v", baseContract)
	}
	if portA.Fields["amount"].Units != "usd_cents" {
		t.Fatalf("portA units = %q, want usd_cents", portA.Fields["amount"].Units)
	}

	// 6. Currency isolation (eur_cents != usd_cents) & unquantified streaming freshness vs 500ms -> uncertain.
	currencyFreshnessYAML := `spec: openflange.org/flow/v0.1
id: currency-freshness
mode: declared
systems:
  p:
    kind: pipe
    outputs:
      out:
        kind: records
        guarantees:
          units:
            fields:
              amount: eur_cents
          freshness:
            maxAge: streaming
  c:
    kind: pipe
    inputs:
      in:
        kind: records
        expectations:
          units:
            fields:
              amount: usd_cents
          freshness:
            maxAgeMs: 500
flows:
  - id: p-to-c
    from: p.outputs.out
    to: c.inputs.in
`
	cfFlow, err := ParseFlowFile("cf.flow.yaml", []byte(currencyFreshnessYAML))
	if err != nil {
		t.Fatal(err)
	}
	cfRep := AnalyzeFlowCompatibility(cfFlow)
	if cfRep.CriticalBreaks != 1 || cfRep.UncertainFindings != 1 || cfRep.Compatible {
		t.Fatalf("currency/freshness breaks=%d uncertain=%d compatible=%v findings=%+v", cfRep.CriticalBreaks, cfRep.UncertainFindings, cfRep.Compatible, cfRep.Findings)
	}

	// 7. normalizeProvenance preserves observed.
	if got := normalizeProvenance("observed"); got != ProvenanceObserved {
		t.Fatalf("normalizeProvenance(observed) = %q, want %q", got, ProvenanceObserved)
	}
}

func TestParseRFC0005ExtendedMetadataAndRejectHEAD(t *testing.T) {
	flowYAML := `spec: openflange.org/flow/v0.1
id: settlement-flow
mode: proposed
pins:
  - repo: github.com/acme/settlement-pipes
    ref: 1111111111111111111111111111111111111111
meanings:
  pins:
    - repo: github.com/acme/semantics
      ref: 2222222222222222222222222222222222222222
  refs:
    - meaning://github.com/acme/semantics/settlement-amount
specs:
  pins:
    - repo: github.com/acme/specs
      ref: 3333333333333333333333333333333333333333
  features:
    - specscore://github.com/acme/specs/spec/features/settlement#req:net-zero
baseline:
  id: settlement-flow
  path: ./baseline.flow.yaml
  mode: declared
  ref: 4444444444444444444444444444444444444444
verification:
  status: verified
  method: rehearsal
  tool: rehearse
  specRef: specscore://github.com/acme/specs/spec/features/settlement#ac:rehearsed
changePropagation:
  policy: strict-review
  onBreak: block-merge
  requiresApproval: true
  notify: [payments-team]
systems:
  producer:
    kind: pipe
    pipe: openflange://github.com/acme/settlement-pipes/emit-settlement#system:emitter
    verification:
      status: passed
      method: unit-test
    changePropagation: notify-consumers
    outputs:
      settlements:
        kind: records
        schema:
          format: modelspec
          ref: modelspec://github.com/acme/models/billing.Settlement?ref=5555555555555555555555555555555555555555
        guarantees:
          id: prod-guarantees
          cardinality:
            id: card-one
            relation: one-to-one
          completeness:
            id: comp-zero
            includeZeroValues: true
          ordering:
            id: ord-part
            ordered: true
            scope: partition
          units:
            id: unit-cents
            unit: cents
          precision:
            id: prec-2
            decimalPlaces: 2
          timing:
            id: tim-stream
            deliveryModel: streaming
          freshness:
            id: fresh-5s
            maxAgeMs: 5000
          uniqueness:
            id: uniq-stream
            unique: true
          errorSemantics:
            id: err-dlq
            mode: dead-letter-port
          operationalConstraints:
            id: op-internal
            classification: internal
  consumer:
    kind: pipe
    inputs:
      settlements:
        kind: records
        schema: modelspec:///billing.Settlement
        changePropagation:
          mode: alert
        expectations:
          completeness:
            id: exp-zero
            includeZeroValues: true
flows:
  - id: producer-to-consumer
    from: producer.outputs.settlements
    to: consumer.inputs.settlements
    verification:
      status: verified
      method: static
    changePropagation:
      policy: block-breaking
`
	flow, err := ParseFlowFile("settlement.flow.yaml", []byte(flowYAML))
	if err != nil {
		t.Fatalf("ParseFlowFile: %v", err)
	}
	if len(flow.Pins) != 1 || flow.Pins[0].Repo != "github.com/acme/settlement-pipes" {
		t.Fatalf("unexpected flow.Pins: %+v", flow.Pins)
	}
	if len(flow.Meanings.Pins) != 1 || flow.Meanings.Pins[0].Repo != "github.com/acme/semantics" {
		t.Fatalf("unexpected flow.Meanings.Pins: %+v", flow.Meanings.Pins)
	}
	if len(flow.Specs.Pins) != 1 || len(flow.Specs.Features) != 1 {
		t.Fatalf("unexpected flow.Specs: %+v", flow.Specs)
	}
	if flow.Baseline == nil || flow.Baseline.Ref == "" {
		t.Fatalf("unexpected flow.Baseline: %+v", flow.Baseline)
	}
	if flow.Verification == nil || flow.Verification.Method != "rehearsal" {
		t.Fatalf("unexpected flow.Verification: %+v", flow.Verification)
	}
	if flow.ChangePropagation == nil || flow.ChangePropagation.Policy != "strict-review" || flow.ChangePropagation.RequiresApproval == nil || !*flow.ChangePropagation.RequiresApproval {
		t.Fatalf("unexpected flow.ChangePropagation: %+v", flow.ChangePropagation)
	}
	prodPort := flow.Nodes["producer"].Outputs["settlements"]
	if !strings.HasPrefix(prodPort.SchemaRef, "modelspec://github.com/acme/models/billing.Settlement?ref=") {
		t.Fatalf("unexpected prodPort.SchemaRef: %q", prodPort.SchemaRef)
	}
	consPort := flow.Nodes["consumer"].Inputs["settlements"]
	if consPort.SchemaRef != "modelspec:///billing.Settlement" {
		t.Fatalf("unexpected consPort.SchemaRef: %q", consPort.SchemaRef)
	}
	if len(flow.ModelSpecRefs) != 2 {
		t.Fatalf("expected 2 flow.ModelSpecRefs, got %v", flow.ModelSpecRefs)
	}
	dimIDs := prodPort.Guarantees.DimensionIDs
	for _, want := range []struct{ dim, id string }{
		{"cardinality", "card-one"},
		{"completeness", "comp-zero"},
		{"ordering", "ord-part"},
		{"units", "unit-cents"},
		{"precision", "prec-2"},
		{"timing", "tim-stream"},
		{"freshness", "fresh-5s"},
		{"uniqueness", "uniq-stream"},
		{"error_semantics", "err-dlq"},
		{"operational_constraints", "op-internal"},
	} {
		if dimIDs[want.dim] != want.id {
			t.Errorf("DimensionIDs[%q] = %q, want %q", want.dim, dimIDs[want.dim], want.id)
		}
	}

	// Reject ?ref=HEAD and symbolic HEAD pins everywhere.
	badCases := []struct {
		name string
		yaml string
	}{
		{
			name: "meanings-pin-head",
			yaml: "spec: openflange.org/flow/v0.1\nid: f\nmeanings:\n  pins:\n    - repo: github.com/a/b\n      ref: HEAD\nsystems:\n  a:\n    kind: pipe\n",
		},
		{
			name: "specs-pin-head",
			yaml: "spec: openflange.org/flow/v0.1\nid: f\nspecs:\n  pins:\n    - repo: github.com/a/b\n      ref: head\nsystems:\n  a:\n    kind: pipe\n",
		},
		{
			name: "flows-pin-head",
			yaml: "spec: openflange.org/flow/v0.1\nid: f\npins:\n  - repo: github.com/a/b\n    ref: HEAD\nsystems:\n  a:\n    kind: pipe\n",
		},
		{
			name: "baseline-ref-head",
			yaml: "spec: openflange.org/flow/v0.1\nid: f\nbaseline:\n  id: f\n  ref: HEAD\nsystems:\n  a:\n    kind: pipe\n",
		},
		{
			name: "openflange-uri-ref-head",
			yaml: "spec: openflange.org/flow/v0.1\nid: f\nsystems:\n  a:\n    pipe: openflange://github.com/a/b/p?ref=HEAD\n",
		},
		{
			name: "meaning-uri-ref-head",
			yaml: "spec: openflange.org/flow/v0.1\nid: f\nsystems:\n  a:\n    outputs:\n      o:\n        meanings:\n          - meaning://github.com/a/b/c?ref=HEAD\n",
		},
		{
			name: "modelspec-schema-ref-head",
			yaml: "spec: openflange.org/flow/v0.1\nid: f\nsystems:\n  a:\n    outputs:\n      o:\n        schema:\n          ref: modelspec://github.com/a/b/m.E?ref=HEAD\n",
		},
		{
			name: "specscore-uri-ref-head",
			yaml: "spec: openflange.org/flow/v0.1\nid: f\nspecs:\n  features:\n    - specscore://github.com/a/b/spec/features/x?ref=HEAD\nsystems:\n  a:\n    kind: pipe\n",
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseFlowFile("bad.flow.yaml", []byte(tc.yaml)); err == nil {
				t.Fatalf("expected error rejecting HEAD ref in %s", tc.name)
			}
		})
	}
}
