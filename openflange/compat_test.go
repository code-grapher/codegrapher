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
      completeness: complete
      zero_value_handling: preserve
    expectations:
      completeness: partial_window
      zero_value_handling: drop_zero
`
	flow, err := ParseFlowFile("edge-override.flow.yaml", []byte(yamlDoc))
	if err != nil {
		t.Fatalf("ParseFlowFile: %v", err)
	}
	rep := AnalyzeFlowCompatibility(flow)
	if rep.Compatible || rep.Status != StatusIncompatible || rep.CriticalBreaks < 2 {
		t.Fatalf("expected incompatible with >=2 critical breaks, got status=%q compatible=%v breaks=%d findings=%+v",
			rep.Status, rep.Compatible, rep.CriticalBreaks, rep.Findings)
	}
	if !hasFinding(rep, SeverityUncertain, "edge_contract") {
		t.Fatalf("expected SeverityUncertain edge_contract finding when edge tries to override port terms; got %+v", rep.Findings)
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
          completeness: complete
          zero_value_handling: preserve
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness: complete
          zero_value_handling: preserve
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
          completeness: complete
          zero_value_handling: preserve
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness: partial_window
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
          completeness: complete
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness: complete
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
          completeness: complete
  consumer:
    kind: pipe
    inputs:
      events:
        from: producer.outputs.events
        expectations:
          completeness: complete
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
            scope: per_partition
          units:
            unit: minor_currency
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
            unit: minor_currency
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
