package openflange

import (
	"strings"
	"testing"
)

func hasFinding(rep *CompatibilityReport, sev Severity, dim string) bool {
	for _, f := range rep.Findings {
		if f.Severity == sev && f.Dimension == dim {
			return true
		}
	}
	return false
}

func TestCompat_EdgeCannotOverrideOrWeakenPortTerms(t *testing.T) {
	// Edge claims complete guarantees even though producer port drops zero values,
	// and edge attempts to weaken consumer expectation from preserve -> drop_zero.
	yamlDoc := `spec: openflange.org/flow/v0.1
id: edge-override-attempt
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          completeness:
            includeZeroValues: false
            completeSnapshot: false
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness:
            includeZeroValues: true
            completeSnapshot: true
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
    guarantees:
      completeness:
        includeZeroValues: true
        completeSnapshot: true
    expectations:
      completeness:
        includeZeroValues: false
        completeSnapshot: false
`
	flow, err := ParseFlowFile("edge-override.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatalf("ParseFlowFile: %v", err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if rep.Compatible || rep.Status != StatusIncompatible || rep.CriticalBreaks < 4 {
		t.Fatalf("expected incompatible with >=4 critical breaks, got status=%q compatible=%v breaks=%d findings=%+v",
			rep.Status, rep.Compatible, rep.CriticalBreaks, rep.Findings)
	}
	if !hasFinding(rep, SeverityCriticalBreak, "edge_contract") {
		t.Fatalf("expected SeverityCriticalBreak edge_contract finding when edge contradicts/weakens port terms (RFC 0005 line 79); got %+v", rep.Findings)
	}
}

func TestCompat_CompareFlowsFlagsWeakenedConsumerExpectation(t *testing.T) {
	baseYAML := `spec: openflange.org/flow/v0.1
id: fee-flow
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          completeness:
            includeZeroValues: true
            completeSnapshot: true
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness:
            includeZeroValues: true
            completeSnapshot: true
`
	propYAML := `spec: openflange.org/flow/v0.1
id: fee-flow
mode: proposed
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          completeness:
            includeZeroValues: true
            completeSnapshot: true
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness:
            completeSnapshot: false
`
	baseFlow, err := ParseFlowFile("base.flow.yaml", []byte(baseYAML))
	if err != nil {
		t.Fatal(err)
	}
	propFlow, err := ParseFlowFile("prop.flow.yaml", []byte(propYAML))
	if err != nil {
		t.Fatal(err)
	}
	diff := CompareFlows(baseFlow, propFlow)
	if !diff.HasBreakingDiff || !diff.RequiresHumanApproval || diff.Verdict != "breaking" {
		t.Fatalf("expected breaking + requiresHumanApproval, got breaking=%v approval=%v verdict=%q findings=%+v",
			diff.HasBreakingDiff, diff.RequiresHumanApproval, diff.Verdict, diff.Findings)
	}
	foundWeakened := false
	for _, f := range diff.Findings {
		if f.Kind == ChangeExpectationWeakened {
			foundWeakened = true
			break
		}
	}
	if !foundWeakened {
		t.Fatalf("expected ChangeExpectationWeakened finding, got %+v", diff.Findings)
	}
}

func TestCompat_CompareFlowsFlagsDroppedSpecsMeaningsAndInvariants(t *testing.T) {
	baseYAML := `spec: openflange.org/flow/v0.1
id: ref-drop-flow
mode: declared
systems:
  producer:
    kind: pipe
    specRef: specscore://spec/features/billing#req:all-events
    meanings:
      - ref: meaning://finance/billable-event
    outputs:
      events:
        guarantees:
          completeness:
            completeSnapshot: true
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness:
            completeSnapshot: true
          businessInvariants:
            - ref: specscore://spec/features/billing#ac:zero-events-billed
`
	propYAML := `spec: openflange.org/flow/v0.1
id: ref-drop-flow
mode: proposed
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          completeness:
            completeSnapshot: true
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness:
            completeSnapshot: true
`
	baseFlow, err := ParseFlowFile("base.flow.yaml", []byte(baseYAML))
	if err != nil {
		t.Fatal(err)
	}
	propFlow, err := ParseFlowFile("prop.flow.yaml", []byte(propYAML))
	if err != nil {
		t.Fatal(err)
	}
	diff := CompareFlows(baseFlow, propFlow)
	if !diff.RequiresHumanApproval || diff.Verdict == "benign" {
		t.Fatalf("expected RequiresHumanApproval=true and non-benign verdict, got approval=%v verdict=%q", diff.RequiresHumanApproval, diff.Verdict)
	}
	var specWarn, meaningWarn, invDropped bool
	for _, f := range diff.Findings {
		if f.Kind == ChangeSpecDrift && f.Severity == SeverityWarningAssumption {
			specWarn = true
		}
		if f.Kind == ChangeMeaningDrift && f.Severity == SeverityWarningAssumption {
			meaningWarn = true
		}
		if f.Kind == ChangeInvariantDropped && f.Severity == SeverityWarningAssumption {
			invDropped = true
		}
	}
	if !specWarn || !meaningWarn || !invDropped {
		t.Fatalf("expected specWarn=%v meaningWarn=%v invDropped=%v; findings=%+v", specWarn, meaningWarn, invDropped, diff.Findings)
	}
}

func TestCompat_NodeTransformContractEffectsConflict(t *testing.T) {
	yamlDoc := `spec: openflange.org/flow/v0.1
id: transform-conflict
mode: proposed
systems:
  producer:
    kind: pipe
    transforms:
      - id: drop-zero-optimization
        operation: filter
        outputs: [events]
        contractEffects:
          completeness:
            includeZeroValues: false
    outputs:
      events:
        guarantees:
          completeness:
            includeZeroValues: true
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness:
            includeZeroValues: true
`
	flow, err := ParseFlowFile("transform.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatal(err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if rep.Compatible || !hasFinding(rep, SeverityCriticalBreak, "contract_effects") {
		t.Fatalf("expected contract_effects critical break, got %+v", rep.Findings)
	}
	if !hasFinding(rep, SeverityCriticalBreak, "zero_value_handling") {
		t.Fatalf("expected propagated zero_value_handling break on consumer edge, got %+v", rep.Findings)
	}
}

func TestCompat_PortLevelMeaningsMismatchAndOneSidedUncertain(t *testing.T) {
	mismatchYAML := `spec: openflange.org/flow/v0.1
id: port-meaning-mismatch
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        meanings:
          - ref: https://meaninggraph.org/concepts/gross-revenue
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        meanings:
          - ref: https://meaninggraph.org/concepts/net-revenue
`
	mFlow, err := ParseFlowFile("mismatch.flow.yaml", []byte(mismatchYAML))
	if err != nil {
		t.Fatal(err)
	}
	mRep := AnalyzeFlowCompatibility(mFlow)
	if mRep.Compatible || !hasFinding(mRep, SeverityCriticalBreak, "semantic") {
		t.Fatalf("expected semantic critical break on port meaning mismatch, got %+v", mRep.Findings)
	}

	oneSidedYAML := `spec: openflange.org/flow/v0.1
id: port-meaning-onesided
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events: {}
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        meanings:
          - ref: https://meaninggraph.org/concepts/net-revenue
`
	oFlow, err := ParseFlowFile("onesided.flow.yaml", []byte(oneSidedYAML))
	if err != nil {
		t.Fatal(err)
	}
	oRep := AnalyzeFlowCompatibility(oFlow)
	if oRep.Compatible || oRep.Status != StatusUncertain || !hasFinding(oRep, SeverityUncertain, "semantic") {
		t.Fatalf("expected StatusUncertain + semantic finding for one-sided port meaning, got status=%q findings=%+v", oRep.Status, oRep.Findings)
	}
}

func TestCompat_StructuredSubfieldsAndOperationalClassification(t *testing.T) {
	yamlDoc := `spec: openflange.org/flow/v0.1
id: structured-subfields
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          ordering:
            ordered: true
            scope: partition
          units:
            fields:
              amount:
                unit: EUR
                scaleFactor: 100
          precision:
            decimalPlaces: 2
          operationalConstraints:
            classification: pii
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          ordering:
            ordered: true
            scope: global
          units:
            fields:
              amount:
                unit: EUR
                scaleFactor: 1000
          precision:
            decimalPlaces: 4
          operationalConstraints:
            classification: public
`
	flow, err := ParseFlowFile("subfields.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatal(err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if rep.Compatible || rep.CriticalBreaks != 4 {
		t.Fatalf("expected 4 critical breaks (ordering scope, scaleFactor, decimalPlaces, pii classification), got breaks=%d findings=%+v", rep.CriticalBreaks, rep.Findings)
	}
	if !hasFinding(rep, SeverityCriticalBreak, "ordering") ||
		!hasFinding(rep, SeverityCriticalBreak, "units") ||
		!hasFinding(rep, SeverityCriticalBreak, "precision") ||
		!hasFinding(rep, SeverityCriticalBreak, "operational_constraints") {
		t.Fatalf("missing expected subfield critical findings: %+v", rep.Findings)
	}
}

func TestCompat_UnknownContractKeyAndDimensionYieldUncertain(t *testing.T) {
	yamlDoc := `spec: openflange.org/flow/v0.1
id: unknown-keys
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          futureCustomDimension: strict
          extra:
            quantum_coherence: high
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          extra:
            quantum_coherence: ultra
`
	flow, err := ParseFlowFile("unknown.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatal(err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if rep.Compatible || rep.Status != StatusUncertain {
		t.Fatalf("expected StatusUncertain, got status=%q compatible=%v findings=%+v", rep.Status, rep.Compatible, rep.Findings)
	}
	if !hasFinding(rep, SeverityUncertain, "unknown_contract_key") || !hasFinding(rep, SeverityUncertain, "quantum_coherence") {
		t.Fatalf("expected uncertain findings for unknown contract key and unknown extra dimension, got %+v", rep.Findings)
	}
}

func TestCompat_ExternalNonMeaningGraphIRIsWithProfile(t *testing.T) {
	yamlDoc := `spec: openflange.org/flow/v0.1
id: external-iri-profile
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        meanings:
          - ref: https://spec.edmcouncil.org/fibo/ontology/FND/Accounting/CurrencyAmount/MonetaryAmount
            profile: fibo
          - ref: https://schema.org/MonetaryAmount
            field: feeAmount
            profile: schema-org
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        meanings:
          - ref: https://spec.edmcouncil.org/fibo/ontology/FND/Accounting/CurrencyAmount/MonetaryAmount
            profile: fibo
          - ref: https://schema.org/MonetaryAmount
            field: feeAmount
            profile: schema-org
`
	flow, err := ParseFlowFile("ext-iri.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatal(err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if !rep.Compatible || rep.Status != StatusCompatible {
		t.Fatalf("expected compatible with matching external IRIs+profile, got status=%q findings=%+v", rep.Status, rep.Findings)
	}
	if !strings.Contains(flow.Nodes["producer"].Outputs["events"].Meanings[0].Profile, "fibo") {
		t.Fatalf("expected profile 'fibo' preserved on SemanticRefItem, got %+v", flow.Nodes["producer"].Outputs["events"].Meanings)
	}
}

// D1: regulated must rank highest above pii/restricted/confidential/internal/public.
func TestCompat_RegulatedClassificationRankedHighest(t *testing.T) {
	failDoc := `spec: openflange.org/flow/v0.1
id: regulated-classification-break
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          operationalConstraints:
            classification: regulated
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          operationalConstraints:
            classification: confidential
`
	fFlow, err := ParseFlowFile("regulated-fail.flow.yaml", []byte(failDoc))
	if err != nil {
		t.Fatal(err)
	}
	fRep := AnalyzeFlowCompatibility(fFlow)
	if fRep.Compatible || !hasFinding(fRep, SeverityCriticalBreak, "operational_constraints") {
		t.Fatalf("expected critical operational_constraints break for regulated -> confidential, got %+v", fRep.Findings)
	}

	okDoc := `spec: openflange.org/flow/v0.1
id: regulated-classification-ok
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          operationalConstraints:
            classification: pii
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          operationalConstraints:
            classification: regulated
`
	oFlow, err := ParseFlowFile("regulated-ok.flow.yaml", []byte(okDoc))
	if err != nil {
		t.Fatal(err)
	}
	oRep := AnalyzeFlowCompatibility(oFlow)
	if !oRep.Compatible || oRep.Status != StatusCompatible {
		t.Fatalf("expected compatible for pii -> regulated, got status=%q findings=%+v", oRep.Status, oRep.Findings)
	}
}

// D2: contractTerms id must be recognized without triggering UnknownKeys / uncertain.
func TestCompat_ContractTermsIDDoesNotTriggerUncertain(t *testing.T) {
	yamlDoc := `spec: openflange.org/flow/v0.1
id: contract-terms-id
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          id: prod-guarantees
          completeness:
            includeZeroValues: true
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          id: cons-expectations
          completeness:
            includeZeroValues: true
flows:
  - id: edge-1
    from: producer.outputs.events
    to: consumer.inputs.events
    contractTerms:
      id: edge-terms
      completeness:
        includeZeroValues: true
`
	flow, err := ParseFlowFile("id.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatal(err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if !rep.Compatible || rep.Status != StatusCompatible || rep.UncertainFindings != 0 {
		t.Fatalf("expected compatible with 0 uncertain findings when contractTerms.id is present, got status=%q uncertain=%d findings=%+v",
			rep.Status, rep.UncertainFindings, rep.Findings)
	}
	if len(flow.Nodes["producer"].Outputs["events"].Guarantees.UnknownKeys) != 0 {
		t.Fatalf("expected no unknown keys, got %v", flow.Nodes["producer"].Outputs["events"].Guarantees.UnknownKeys)
	}
}

// D3 (Ask 1): edge guarantees cannot invent a guarantee omitted by producer port.
func TestCompat_EdgeCannotSupplyUndeclaredProducerGuarantee(t *testing.T) {
	yamlDoc := `spec: openflange.org/flow/v0.1
id: edge-undeclared-producer
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events: {}
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness:
            includeZeroValues: true
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
    guarantees:
      completeness:
        includeZeroValues: true
`
	flow, err := ParseFlowFile("edge-undeclared.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatal(err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if rep.Compatible {
		t.Fatalf("expected NOT compatible when producer omitted guarantee and edge tried to supply it, got %+v", rep)
	}
	if !hasFinding(rep, SeverityWarningAssumption, "edge_contract") {
		t.Fatalf("expected SeverityWarningAssumption on edge_contract, got %+v", rep.Findings)
	}
	if !hasFinding(rep, SeverityWarningAssumption, "zero_value_handling") {
		t.Fatalf("expected producer zero_value_handling guarantee to remain undeclared, got %+v", rep.Findings)
	}
}

// D4: CompareFlows must detect weakened consumer subfields and dropped consumer port meanings.
func TestCompat_CompareFlowsChecksSubfieldsAndPortMeanings(t *testing.T) {
	baseYAML := `spec: openflange.org/flow/v0.1
id: subfield-diff
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        meanings:
          - ref: https://meaninggraph.org/concepts/posted-tx
        guarantees:
          ordering:
            ordered: true
            scope: partition
          precision:
            decimalPlaces: 4
          operationalConstraints:
            classification: internal
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        meanings:
          - ref: https://meaninggraph.org/concepts/posted-tx
        expectations:
          ordering:
            ordered: true
            scope: partition
          precision:
            decimalPlaces: 4
          operationalConstraints:
            classification: confidential
`
	propYAML := `spec: openflange.org/flow/v0.1
id: subfield-diff
mode: proposed
systems:
  producer:
    kind: pipe
    outputs:
      events:
        meanings:
          - ref: https://meaninggraph.org/concepts/posted-tx
        guarantees:
          ordering:
            ordered: true
            scope: partition
          precision:
            decimalPlaces: 4
          operationalConstraints:
            classification: internal
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          ordering:
            ordered: true
            scope: window
          precision:
            decimalPlaces: 2
          operationalConstraints:
            classification: pii
`
	bFlow, err := ParseFlowFile("base.flow.yaml", []byte(baseYAML))
	if err != nil {
		t.Fatal(err)
	}
	pFlow, err := ParseFlowFile("prop.flow.yaml", []byte(propYAML))
	if err != nil {
		t.Fatal(err)
	}
	diff := CompareFlows(bFlow, pFlow)
	if !diff.HasBreakingDiff || !diff.RequiresHumanApproval || diff.Verdict != "breaking" {
		t.Fatalf("expected breaking + approval required, got %+v", diff)
	}
	wantDims := map[string]bool{
		"ordering_scope":          false,
		"precision":               false,
		"operational_constraints": false,
		"semantic":                false,
	}
	for _, f := range diff.Findings {
		if f.Severity == SeverityCriticalBreak {
			if _, ok := wantDims[f.Dimension]; ok {
				wantDims[f.Dimension] = true
			}
		}
	}
	for dim, seen := range wantDims {
		if !seen {
			t.Fatalf("expected weakened consumer diff finding for %q; findings=%+v", dim, diff.Findings)
		}
	}
}

// D5: Verify watermarkLagMs, partitionKey, monotonic, idempotent, rateLimit, and RFC scope ranks.
func TestCompat_RFC0005FreshnessOrderingErrorOperationalFields(t *testing.T) {
	yamlDoc := `spec: openflange.org/flow/v0.1
id: rfc0005-extended-fields
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          ordering:
            ordered: true
            scope: per-producer
            partitionKey: [accountId]
            monotonic: false
          freshness:
            timeBasis: event-time
            watermarkLagMs: 15000
          uniqueness:
            unique: true
            scope: window
          errorSemantics:
            mode: retry-then-dlq
            idempotent: false
          operationalConstraints:
            rateLimit: "500 req/s"
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          ordering:
            ordered: true
            scope: partition
            partitionKey: [tenantId]
            monotonic: true
          freshness:
            timeBasis: event-time
            watermarkLagMs: 5000
          uniqueness:
            unique: true
            scope: stream
          errorSemantics:
            mode: retry-then-dlq
            idempotent: true
          operationalConstraints:
            rateLimit: "1000 req/s"
`
	flow, err := ParseFlowFile("d5.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatal(err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if rep.Compatible || rep.Status != StatusIncompatible {
		t.Fatalf("expected StatusIncompatible, got status=%q findings=%+v", rep.Status, rep.Findings)
	}
	if !hasFinding(rep, SeverityCriticalBreak, "ordering") ||
		!hasFinding(rep, SeverityCriticalBreak, "freshness") ||
		!hasFinding(rep, SeverityCriticalBreak, "uniqueness") ||
		!hasFinding(rep, SeverityCriticalBreak, "error_semantics") ||
		!hasFinding(rep, SeverityUncertain, "operational_constraints") {
		t.Fatalf("expected breaks on ordering/freshness/uniqueness/error_semantics + uncertain on rateLimit; got %+v", rep.Findings)
	}
}
