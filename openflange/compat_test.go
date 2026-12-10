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
        expectations:
          completeness:
            includeZeroValues: true
            completeSnapshot: true
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
`
	propYAML := `spec: openflange.org/flow/v0.1
id: fee-flow
mode: proposed
baseline:
  id: fee-flow
  path: ./base.flow.yaml
provenance:
  source: pull-request
  method: flow-diff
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
        expectations:
          completeness:
            completeSnapshot: false
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
    outputs:
      events:
        meanings:
          - ref: meaning://finance/billable-event
        guarantees:
          completeness:
            completeSnapshot: true
  consumer:
    kind: pipe
    inputs:
      events:
        expectations:
          completeness:
            completeSnapshot: true
          businessInvariants:
            - id: zero-events-billed
              ref: specscore://spec/features/billing#ac:zero-events-billed
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
`
	propYAML := `spec: openflange.org/flow/v0.1
id: ref-drop-flow
mode: proposed
baseline:
  id: ref-drop-flow
  path: ./base.flow.yaml
provenance:
  source: pull-request
  method: flow-diff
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
        expectations:
          completeness:
            completeSnapshot: true
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
baseline:
  id: transform-conflict-base
  path: ./base.flow.yaml
provenance:
  source: pull-request
  method: flow-diff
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
        expectations:
          completeness:
            includeZeroValues: true
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
        meanings:
          - ref: https://meaninggraph.org/concepts/net-revenue
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
        meanings:
          - ref: https://meaninggraph.org/concepts/net-revenue
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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

// Intentional negative schema fixture: tests unknown custom keys yielding SeverityUncertain.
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
        expectations:
          extra:
            quantum_coherence: ultra
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
        meanings:
          - ref: https://spec.edmcouncil.org/fibo/ontology/FND/Accounting/CurrencyAmount/MonetaryAmount
            profile: fibo
          - ref: https://schema.org/MonetaryAmount
            field: feeAmount
            profile: schema-org
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
        expectations:
          operationalConstraints:
            classification: confidential
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
        expectations:
          operationalConstraints:
            classification: regulated
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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

// D2: contractTerms id on port guarantees/expectations and edge expectations must not trigger UnknownKeys / uncertain.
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
        expectations:
          id: cons-expectations
          completeness:
            includeZeroValues: true
flows:
  - id: edge-1
    from: producer.outputs.events
    to: consumer.inputs.events
    expectations:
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
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
`
	propYAML := `spec: openflange.org/flow/v0.1
id: subfield-diff
mode: proposed
baseline:
  id: subfield-diff
  path: ./base.flow.yaml
provenance:
  source: pull-request
  method: flow-diff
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
        expectations:
          ordering:
            ordered: true
            scope: window
          precision:
            decimalPlaces: 2
          operationalConstraints:
            classification: pii
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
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

// D3 edge subfields: verify timing.slaLatencyMs, timing.timeoutMs, and uniqueness.idempotencyKey on edges.
func TestCompat_EdgeSubfieldsSLATimeoutAndIdempotencyKey(t *testing.T) {
	slaYAML := `spec: openflange.org/flow/v0.1
id: edge-sla-break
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
    expectations:
      timing:
        slaLatencyMs: 100
`
	slaFlow, err := ParseFlowFile("sla.flow.yaml", []byte(slaYAML))
	if err != nil {
		t.Fatal(err)
	}
	slaRep := AnalyzeFlowCompatibility(slaFlow)
	if slaRep.Compatible || !hasFinding(slaRep, SeverityCriticalBreak, "timing") {
		t.Fatalf("expected timing critical break when edge slaLatencyMs=100 < producer maxLatencyMs=5000, got %+v", slaRep.Findings)
	}

	timeoutYAML := `spec: openflange.org/flow/v0.1
id: edge-timeout-break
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
    expectations:
      timing:
        timeoutMs: 100
`
	timeoutFlow, err := ParseFlowFile("timeout.flow.yaml", []byte(timeoutYAML))
	if err != nil {
		t.Fatal(err)
	}
	timeoutRep := AnalyzeFlowCompatibility(timeoutFlow)
	if timeoutRep.Compatible || !hasFinding(timeoutRep, SeverityCriticalBreak, "timing") {
		t.Fatalf("expected timing critical break when edge timeoutMs=100 < producer maxLatencyMs=5000, got %+v", timeoutRep.Findings)
	}

	idemExpYAML := `spec: openflange.org/flow/v0.1
id: edge-idem-expectation-break
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          uniqueness:
            idempotencyKey: event_id
  consumer:
    kind: pipe
    inputs:
      events: {}
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
    expectations:
      uniqueness:
        idempotencyKey: txn_id
`
	idemExpFlow, err := ParseFlowFile("idem-exp.flow.yaml", []byte(idemExpYAML))
	if err != nil {
		t.Fatal(err)
	}
	idemExpRep := AnalyzeFlowCompatibility(idemExpFlow)
	if idemExpRep.Compatible || !hasFinding(idemExpRep, SeverityCriticalBreak, "uniqueness") {
		t.Fatalf("expected uniqueness critical break on mismatched edge idempotencyKey expectation, got %+v", idemExpRep.Findings)
	}

	idemGuarYAML := `spec: openflange.org/flow/v0.1
id: edge-idem-guarantee-conflict
mode: declared
systems:
  producer:
    kind: pipe
    outputs:
      events:
        guarantees:
          uniqueness:
            idempotencyKey: event_id
  consumer:
    kind: pipe
    inputs:
      events: {}
flows:
  - id: p-to-c
    from: producer.outputs.events
    to: consumer.inputs.events
    guarantees:
      uniqueness:
        idempotencyKey: txn_id
`
	idemGuarFlow, err := ParseFlowFile("idem-guar.flow.yaml", []byte(idemGuarYAML))
	if err != nil {
		t.Fatal(err)
	}
	idemGuarRep := AnalyzeFlowCompatibility(idemGuarFlow)
	if idemGuarRep.Compatible || !hasFinding(idemGuarRep, SeverityCriticalBreak, "edge_contract") {
		t.Fatalf("expected edge_contract critical break when edge guarantee contradicts producer idempotencyKey, got %+v", idemGuarRep.Findings)
	}
}

// N2 (intentional schema-negative fixtures): unknown keys on a flow edge (e.g. legacy contractTerms or typo expectation)
// must produce StatusUncertain rather than silent compatible.
func TestCompat_FlowEdgeUnknownKeysYieldUncertain(t *testing.T) {
	legacyContractTermsYAML := `spec: openflange.org/flow/v0.1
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
`
	ctFlow, err := ParseFlowFile("edge-unknown-ct.flow.yaml", []byte(legacyContractTermsYAML))
	if err != nil {
		t.Fatal(err)
	}
	ctRep := AnalyzeFlowCompatibility(ctFlow)
	if ctRep.Compatible || ctRep.Status != StatusUncertain || !hasFinding(ctRep, SeverityUncertain, "unknown_edge_key") {
		t.Fatalf("expected StatusUncertain with unknown_edge_key finding for flows[].contractTerms, got status=%q compatible=%v findings=%+v",
			ctRep.Status, ctRep.Compatible, ctRep.Findings)
	}

	typoExpectationYAML := `spec: openflange.org/flow/v0.1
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
`
	typoFlow, err := ParseFlowFile("edge-unknown-typo.flow.yaml", []byte(typoExpectationYAML))
	if err != nil {
		t.Fatal(err)
	}
	typoRep := AnalyzeFlowCompatibility(typoFlow)
	if typoRep.Compatible || typoRep.Status != StatusUncertain || !hasFinding(typoRep, SeverityUncertain, "unknown_edge_key") {
		t.Fatalf("expected StatusUncertain with unknown_edge_key finding for flows[].expectation typo, got status=%q compatible=%v findings=%+v",
			typoRep.Status, typoRep.Compatible, typoRep.Findings)
	}
}

func TestCompat_MeaningCanonicalizationDistinctAndRenamedFields(t *testing.T) {
	// 1. CanonicalMeaningRef normalizes scheme/host/trailing slash and rejects ?ref=HEAD.
	got, err := CanonicalMeaningRef("meaning://GITHUB.COM/Acme/Semantics/posted-tx?ref=abc123")
	if err != nil {
		t.Fatalf("CanonicalMeaningRef: %v", err)
	}
	if got != "meaning://github.com/Acme/Semantics/posted-tx?ref=abc123" {
		t.Fatalf("CanonicalMeaningRef = %q", got)
	}
	if _, err := CanonicalMeaningRef("meaning://github.com/acme/sem/posted-tx?ref=HEAD"); err == nil {
		t.Fatal("expected error for ?ref=HEAD")
	}

	// 2. Structurally identical fields (`amount`, units=cents) with distinct meanings -> CriticalBreak.
	distinctYAML := `spec: openflange.org/flow/v0.1
id: distinct-meanings-same-field
mode: declared
systems:
  prod:
    kind: pipe
    outputs:
      ev:
        meanings:
          - ref: meaning://github.com/acme/fin/gross-amount
            field: amount
        guarantees:
          units:
            fields:
              amount: cents
  cons:
    kind: pipe
    inputs:
      ev:
        meanings:
          - ref: meaning://github.com/acme/fin/net-amount
            field: amount
        expectations:
          units:
            fields:
              amount: cents
flows:
  - id: p-to-c
    from: prod.outputs.ev
    to: cons.inputs.ev
`
	distinctFlow, err := ParseFlowFile("distinct.flow.yaml", []byte(distinctYAML))
	if err != nil {
		t.Fatal(err)
	}
	distinctRep := AnalyzeFlowCompatibility(distinctFlow)
	if distinctRep.Compatible || !hasFinding(distinctRep, SeverityCriticalBreak, "semantic") {
		t.Fatalf("expected semantic critical break for structurally identical field with distinct meanings, got %+v", distinctRep.Findings)
	}

	// 3. Renamed fields (`gross_cents` -> `orderTotal`) with shared canonical meaning:// URI:
	//    matching units -> compatible; mismatched units -> critical units break (not false one-sided semantic!).
	renamedOKYAML := `spec: openflange.org/flow/v0.1
id: renamed-fields-shared-meaning-ok
mode: declared
systems:
  prod:
    kind: pipe
    outputs:
      ev:
        meanings:
          - ref: meaning://github.com/acme/fin/order-total?ref=abc123
            field: gross_cents
        guarantees:
          units:
            fields:
              gross_cents: cents
  cons:
    kind: pipe
    inputs:
      ev:
        meanings:
          - ref: meaning://GITHUB.COM/acme/fin/order-total
            field: orderTotal
        expectations:
          units:
            fields:
              orderTotal: cents
flows:
  - id: p-to-c
    from: prod.outputs.ev
    to: cons.inputs.ev
`
	renamedOK, err := ParseFlowFile("renamed-ok.flow.yaml", []byte(renamedOKYAML))
	if err != nil {
		t.Fatal(err)
	}
	renamedOKRep := AnalyzeFlowCompatibility(renamedOK)
	if !renamedOKRep.Compatible || renamedOKRep.Status != StatusCompatible || len(renamedOKRep.Findings) != 0 {
		t.Fatalf("expected compatible with 0 findings for renamed fields sharing canonical meaning, got status=%q findings=%+v",
			renamedOKRep.Status, renamedOKRep.Findings)
	}

	renamedBreakYAML := strings.Replace(renamedOKYAML, "orderTotal: cents", "orderTotal: usd", 1)
	renamedBreak, err := ParseFlowFile("renamed-break.flow.yaml", []byte(renamedBreakYAML))
	if err != nil {
		t.Fatal(err)
	}
	renamedBreakRep := AnalyzeFlowCompatibility(renamedBreak)
	if renamedBreakRep.Compatible || !hasFinding(renamedBreakRep, SeverityCriticalBreak, "units") {
		t.Fatalf("expected units critical break across renamed fields sharing meaning, got %+v", renamedBreakRep.Findings)
	}
	if hasFinding(renamedBreakRep, SeverityUncertain, "semantic") {
		t.Fatalf("did not expect false one-sided semantic warning for meaning-aligned renamed fields, got %+v", renamedBreakRep.Findings)
	}
}
