package openflange

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// StaticAnalysisDisclaimer makes explicit that static contract analysis never
// substitutes for behavioral execution checks (such as Rehearsal).
const StaticAnalysisDisclaimer = "Static structural compatibility analysis inspects declared, discovered, and proposed metadata only and is NOT proof of runtime or semantic correctness. Dynamic execution (e.g. Rehearsal) is required to validate actual stream behavior."

// Severity classifies the impact of a contract compatibility finding.
type Severity string

const (
	SeverityCriticalBreak     Severity = "critical_semantic_break"
	SeverityWarningAssumption Severity = "warning_undeclared_assumption"
	SeverityUncertain         Severity = "uncertain_compatibility"
	SeverityInfo              Severity = "info"
)

// Compatibility status constants (3-valued static compatibility outcome).
const (
	StatusCompatible   = "compatible"
	StatusIncompatible = "incompatible"
	StatusUncertain    = "uncertain"
)

// CompatibilityFinding describes one detected mismatch or undeclared assumption
// across a producer output port and a consumer input port.
type CompatibilityFinding struct {
	ID                 string   `json:"id"`
	Severity           Severity `json:"severity"`
	Edge               string   `json:"edge"`
	ProducerNode       string   `json:"producerNode"`
	ProducerPort       string   `json:"producerPort"`
	ConsumerNode       string   `json:"consumerNode"`
	ConsumerPort       string   `json:"consumerPort"`
	Dimension          string   `json:"dimension"`
	Field              string   `json:"field,omitempty"`
	ProducerValue      string   `json:"producerValue,omitempty"`
	ConsumerExpected   string   `json:"consumerExpected"`
	Provenance         string   `json:"provenance"`
	ProducerProvenance string   `json:"producerProvenance,omitempty"`
	ConsumerProvenance string   `json:"consumerProvenance,omitempty"`
	Message            string   `json:"message"`
}

// CompatibilityReport summarizes static contract compatibility across a flow.
type CompatibilityReport struct {
	FlowID                string                 `json:"flowId"`
	Provenance            string                 `json:"provenance"`
	Status                string                 `json:"status"` // "compatible" | "incompatible" | "uncertain"
	EdgesDeclared         int                    `json:"edgesDeclared"`
	EdgesAnalyzed         int                    `json:"edgesAnalyzed"`
	CompatibleEdges       int                    `json:"compatibleEdges"`
	MissingEndpoints      int                    `json:"missingEndpoints"`
	CriticalBreaks        int                    `json:"criticalBreaks"`
	UndeclaredAssumptions int                    `json:"undeclaredAssumptions"`
	UncertainFindings     int                    `json:"uncertainFindings"`
	Compatible            bool                   `json:"compatible"`
	Findings              []CompatibilityFinding `json:"findings"`
	Disclaimer            string                 `json:"disclaimer"`
}

// ProposedChangeKind categorizes semantic changes detected between baseline
// and proposed flows.
type ProposedChangeKind string

const (
	ChangeNewBreak          ProposedChangeKind = "new_semantic_break"
	ChangeGuaranteeWeakened ProposedChangeKind = "guarantee_weakened"
	ChangeGuaranteeChanged  ProposedChangeKind = "guarantee_changed"
	ChangeGuaranteeRemoved  ProposedChangeKind = "guarantee_removed"
	ChangeAssumptionExposed ProposedChangeKind = "assumption_exposed"
	ChangeNodeRemoved       ProposedChangeKind = "node_removed"
	ChangePathRemoved       ProposedChangeKind = "path_removed"
	ChangeMeaningDrift      ProposedChangeKind = "meaning_drift"
	ChangeSpecDrift         ProposedChangeKind = "spec_drift"
	ChangeBenign            ProposedChangeKind = "benign_change"
)

// ProposedChangeFinding describes a single semantic delta between baseline and
// proposed flows.
type ProposedChangeFinding struct {
	Kind          ProposedChangeKind `json:"kind"`
	Severity      Severity           `json:"severity"`
	Node          string             `json:"node,omitempty"`
	Port          string             `json:"port,omitempty"`
	Edge          string             `json:"edge,omitempty"`
	Dimension     string             `json:"dimension"`
	Field         string             `json:"field,omitempty"`
	BaselineValue string             `json:"baselineValue,omitempty"`
	ProposedValue string             `json:"proposedValue,omitempty"`
	Provenance    string             `json:"provenance"`
	Message       string             `json:"message"`
}

// FlowDiffReport compares a baseline flow against a proposed flow.
type FlowDiffReport struct {
	BaselineFlowID  string                  `json:"baselineFlowId"`
	ProposedFlowID  string                  `json:"proposedFlowId"`
	HasBreakingDiff bool                    `json:"hasBreakingDiff"`
	RemovedNodes    int                     `json:"removedNodes,omitempty"`
	RemovedEdges    int                     `json:"removedEdges,omitempty"`
	BaselineReport  *CompatibilityReport    `json:"baselineReport"`
	ProposedReport  *CompatibilityReport    `json:"proposedReport"`
	Findings        []ProposedChangeFinding `json:"findings"`
	BenignChanges   []ProposedChangeFinding `json:"benignChanges,omitempty"`
	Disclaimer      string                  `json:"disclaimer"`
}

// AnalyzeFlowCompatibility deterministically compares producer guarantees against
// consumer expectations across every connected edge in flow.
func AnalyzeFlowCompatibility(flow *FlowDocument) *CompatibilityReport {
	if flow == nil {
		return &CompatibilityReport{
			Status:            StatusUncertain,
			Compatible:        false,
			UncertainFindings: 1,
			Findings: []CompatibilityFinding{
				{
					ID:         "flow:nil#1",
					Severity:   SeverityUncertain,
					Dimension:  "flow",
					Provenance: ProvenanceDiscovered,
					Message:    "nil flow document cannot be analyzed statically",
				},
			},
			Disclaimer: StaticAnalysisDisclaimer,
		}
	}

	report := &CompatibilityReport{
		FlowID:        flow.ID,
		Provenance:    normalizeProvenance(flow.Provenance),
		EdgesDeclared: len(flow.ResolvedEdges),
		Status:        StatusCompatible,
		Compatible:    true,
		Findings:      []CompatibilityFinding{},
		Disclaimer:    StaticAnalysisDisclaimer,
	}

	for _, edge := range flow.ResolvedEdges {
		edgeLabel := fmt.Sprintf("%s.outputs.%s -> %s.inputs.%s", edge.FromNode, edge.FromPort, edge.ToNode, edge.ToPort)
		prodNode, hasProd := flow.Nodes[edge.FromNode]
		consNode, hasCons := flow.Nodes[edge.ToNode]
		if !hasProd || !hasCons {
			report.MissingEndpoints++
			report.UncertainFindings++
			var missing []string
			if !hasProd {
				missing = append(missing, "producer node "+edge.FromNode)
			}
			if !hasCons {
				missing = append(missing, "consumer node "+edge.ToNode)
			}
			report.Findings = append(report.Findings, CompatibilityFinding{
				ID:           edgeLabel + ":endpoint#missing",
				Severity:     SeverityUncertain,
				Edge:         edgeLabel,
				ProducerNode: edge.FromNode,
				ProducerPort: edge.FromPort,
				ConsumerNode: edge.ToNode,
				ConsumerPort: edge.ToPort,
				Dimension:    "endpoint",
				Provenance:   normalizeProvenance(edge.Provenance),
				Message:      fmt.Sprintf("edge %s references missing %s; compatibility is uncertain", edgeLabel, strings.Join(missing, " and ")),
			})
			continue
		}

		prodPort, hasProdPort := prodNode.Outputs[edge.FromPort]
		if !hasProdPort && len(prodNode.Outputs) > 0 {
			report.MissingEndpoints++
			report.UncertainFindings++
			report.Findings = append(report.Findings, CompatibilityFinding{
				ID:           edgeLabel + ":producer_port#missing",
				Severity:     SeverityUncertain,
				Edge:         edgeLabel,
				ProducerNode: edge.FromNode,
				ProducerPort: edge.FromPort,
				ConsumerNode: edge.ToNode,
				ConsumerPort: edge.ToPort,
				Dimension:    "endpoint",
				Provenance:   normalizeProvenance(edge.Provenance),
				Message:      fmt.Sprintf("edge %s references undeclared output port %s.outputs.%s; compatibility is uncertain", edgeLabel, edge.FromNode, edge.FromPort),
			})
			continue
		}
		consPort, hasConsPort := consNode.Inputs[edge.ToPort]
		if !hasConsPort && len(consNode.Inputs) > 0 {
			report.MissingEndpoints++
			report.UncertainFindings++
			report.Findings = append(report.Findings, CompatibilityFinding{
				ID:           edgeLabel + ":consumer_port#missing",
				Severity:     SeverityUncertain,
				Edge:         edgeLabel,
				ProducerNode: edge.FromNode,
				ProducerPort: edge.FromPort,
				ConsumerNode: edge.ToNode,
				ConsumerPort: edge.ToPort,
				Dimension:    "endpoint",
				Provenance:   normalizeProvenance(edge.Provenance),
				Message:      fmt.Sprintf("edge %s references undeclared input port %s.inputs.%s; compatibility is uncertain", edgeLabel, edge.ToNode, edge.ToPort),
			})
			continue
		}

		report.EdgesAnalyzed++

		guarantees := mergeContracts(prodNode.Guarantees, prodPort.Guarantees)
		guarantees = mergeContracts(guarantees, edge.Guarantees)
		expectations := mergeContracts(consNode.Expectations, consPort.Expectations)
		expectations = mergeContracts(expectations, edge.Expectations)
		// Include port-level and edge-level assumptions in expectations.
		if len(consPort.Assumptions) > 0 {
			expectations.Assumptions = append(expectations.Assumptions, consPort.Assumptions...)
		}
		for _, da := range edge.Assumptions {
			if strings.EqualFold(da.Status, "refuted") || strings.EqualFold(da.Status, "promoted") {
				continue
			}
			docFalse := false
			dim := strings.TrimSpace(da.XDimension)
			if dim == "" {
				dim = "discovered_assumption"
			}
			exp := strings.TrimSpace(da.XExpected)
			if exp == "" {
				exp = da.Description
			}
			expectations.Assumptions = append(expectations.Assumptions, ConsumerAssumption{
				Dimension:   dim,
				Field:       strings.TrimSpace(da.XField),
				Expected:    exp,
				Documented:  &docFalse,
				Description: da.Description,
				Provenance:  ProvenanceDiscovered,
			})
		}

		prodProv := effectiveProvenance(guarantees.Provenance, prodPort.Provenance, prodNode.Provenance, flow.Provenance)
		consProv := effectiveProvenance(expectations.Provenance, consPort.Provenance, consNode.Provenance, flow.Provenance)
		edgeProv := combineProvenance(prodProv, consProv, edge.Provenance)

		edgeFindings := compareContractPair(edgeLabel, edge.FromNode, edge.FromPort, edge.ToNode, edge.ToPort, prodProv, consProv, edgeProv, guarantees, expectations)
		edgeFindings = append(edgeFindings, compareFieldMeanings(edgeLabel, edge.FromNode, edge.FromPort, edge.ToNode, edge.ToPort, prodProv, consProv, edgeProv, prodPort, consPort, guarantees, expectations, len(edgeFindings))...)

		if len(edgeFindings) == 0 {
			report.CompatibleEdges++
			continue
		}
		edgeClean := true
		for _, f := range edgeFindings {
			switch f.Severity {
			case SeverityCriticalBreak:
				report.CriticalBreaks++
				edgeClean = false
			case SeverityWarningAssumption:
				report.UndeclaredAssumptions++
				edgeClean = false
			case SeverityUncertain:
				report.UncertainFindings++
				edgeClean = false
			}
			report.Findings = append(report.Findings, f)
		}
		if edgeClean {
			report.CompatibleEdges++
		}
	}

	switch {
	case report.CriticalBreaks > 0:
		report.Status = StatusIncompatible
	case report.UndeclaredAssumptions > 0 || report.UncertainFindings > 0 || report.MissingEndpoints > 0 || (report.EdgesDeclared > 0 && report.EdgesAnalyzed == 0):
		report.Status = StatusUncertain
	default:
		report.Status = StatusCompatible
	}
	report.Compatible = report.Status == StatusCompatible
	return report
}

// CompareFlows computes semantic contract diffs between baseline and proposed flows.
func CompareFlows(baseline, proposed *FlowDocument) *FlowDiffReport {
	baseRep := AnalyzeFlowCompatibility(baseline)
	propRep := AnalyzeFlowCompatibility(proposed)

	diff := &FlowDiffReport{
		BaselineFlowID: safeFlowID(baseline),
		ProposedFlowID: safeFlowID(proposed),
		BaselineReport: baseRep,
		ProposedReport: propRep,
		Findings:       []ProposedChangeFinding{},
		Disclaimer:     StaticAnalysisDisclaimer,
	}

	if baseline == nil || proposed == nil {
		for _, f := range propRep.Findings {
			kind := ChangeNewBreak
			if f.Severity == SeverityWarningAssumption {
				kind = ChangeAssumptionExposed
			}
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:          kind,
				Severity:      f.Severity,
				Edge:          f.Edge,
				Dimension:     f.Dimension,
				Field:         f.Field,
				ProposedValue: f.ProducerValue,
				Provenance:    ProvenanceProposed,
				Message:       f.Message,
			})
			if f.Severity == SeverityCriticalBreak {
				diff.HasBreakingDiff = true
			}
		}
		return diff
	}

	baseKeys := map[string]CompatibilityFinding{}
	for _, f := range baseRep.Findings {
		baseKeys[findingKey(f)] = f
	}

	// Surface newly introduced compatibility breaks, exposed assumptions, or uncertain findings.
	for _, f := range propRep.Findings {
		prev, existed := baseKeys[findingKey(f)]
		if existed && prev.Severity == f.Severity && prev.ProducerValue == f.ProducerValue && prev.ConsumerExpected == f.ConsumerExpected {
			continue
		}
		kind := ChangeNewBreak
		switch f.Severity {
		case SeverityWarningAssumption:
			kind = ChangeAssumptionExposed
		case SeverityUncertain:
			kind = ChangeNewBreak
		}
		diff.Findings = append(diff.Findings, ProposedChangeFinding{
			Kind:          kind,
			Severity:      f.Severity,
			Edge:          f.Edge,
			Dimension:     f.Dimension,
			Field:         f.Field,
			BaselineValue: prev.ProducerValue,
			ProposedValue: f.ProducerValue,
			Provenance:    ProvenanceProposed,
			Message:       f.Message,
		})
		if f.Severity == SeverityCriticalBreak {
			diff.HasBreakingDiff = true
		}
	}

	// Detect deleted baseline nodes and removed/severed edges.
	propEdgeSet := make(map[string]bool, len(proposed.ResolvedEdges))
	propAdj := make(map[string][]string)
	for _, pe := range proposed.ResolvedEdges {
		propEdgeSet[pe.FromNode+"."+pe.FromPort+"->"+pe.ToNode+"."+pe.ToPort] = true
		propAdj[pe.FromNode] = append(propAdj[pe.FromNode], pe.ToNode)
	}
	for _, be := range baseline.ResolvedEdges {
		k := be.FromNode + "." + be.FromPort + "->" + be.ToNode + "." + be.ToPort
		if propEdgeSet[k] {
			continue
		}
		edgeLabel := fmt.Sprintf("%s.outputs.%s -> %s.inputs.%s", be.FromNode, be.FromPort, be.ToNode, be.ToPort)
		if nodesReachable(propAdj, be.FromNode, be.ToNode) {
			// Rerouted through an intermediate stage; compatibility of the new path is checked via propRep.
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:       ChangePathRemoved,
				Severity:   SeverityInfo,
				Edge:       edgeLabel,
				Dimension:  "topology",
				Provenance: ProvenanceProposed,
				Message:    fmt.Sprintf("direct edge %s replaced by multi-hop path", edgeLabel),
			})
			continue
		}
		diff.RemovedEdges++
		diff.HasBreakingDiff = true
		diff.Findings = append(diff.Findings, ProposedChangeFinding{
			Kind:       ChangePathRemoved,
			Severity:   SeverityCriticalBreak,
			Edge:       edgeLabel,
			Dimension:  "topology",
			Provenance: ProvenanceProposed,
			Message:    fmt.Sprintf("baseline flow edge %s removed without an active path in proposed flow", edgeLabel),
		})
	}

	// Compare node/port guarantee changes even where expectations aren't explicit.
	nodeIDs := unionSortedKeys(baseline.Nodes, proposed.Nodes)
	for _, nodeID := range nodeIDs {
		bn, hasBase := baseline.Nodes[nodeID]
		pn, hasProp := proposed.Nodes[nodeID]
		if hasBase && !hasProp {
			diff.RemovedNodes++
			diff.HasBreakingDiff = true
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:       ChangeNodeRemoved,
				Severity:   SeverityCriticalBreak,
				Node:       nodeID,
				Dimension:  "topology",
				Provenance: ProvenanceProposed,
				Message:    fmt.Sprintf("baseline node %q removed in proposed flow", nodeID),
			})
			continue
		}
		if !hasBase {
			continue
		}
		outPorts := unionSortedKeys(bn.Outputs, pn.Outputs)
		for _, portName := range outPorts {
			bp := bn.Outputs[portName]
			pp := pn.Outputs[portName]
			bg := mergeContracts(bn.Guarantees, bp.Guarantees)
			pg := mergeContracts(pn.Guarantees, pp.Guarantees)
			compareProducerGuaranteeDiffs(nodeID, portName, bg, pg, proposed, diff)
		}

		// Check MeaningGraph and SpecsCore reference drift on nodes.
		if !stringSlicesEqual(bn.MeaningRefs, pn.MeaningRefs) {
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:          ChangeMeaningDrift,
				Severity:      SeverityInfo,
				Node:          nodeID,
				Dimension:     "meaning_refs",
				BaselineValue: strings.Join(bn.MeaningRefs, ","),
				ProposedValue: strings.Join(pn.MeaningRefs, ","),
				Provenance:    ProvenanceProposed,
				Message:       fmt.Sprintf("node %q meaning references changed from [%s] to [%s]", nodeID, strings.Join(bn.MeaningRefs, ", "), strings.Join(pn.MeaningRefs, ", ")),
			})
		}
		if !stringSlicesEqual(bn.SpecRefs, pn.SpecRefs) {
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:          ChangeSpecDrift,
				Severity:      SeverityInfo,
				Node:          nodeID,
				Dimension:     "spec_refs",
				BaselineValue: strings.Join(bn.SpecRefs, ","),
				ProposedValue: strings.Join(pn.SpecRefs, ","),
				Provenance:    ProvenanceProposed,
				Message:       fmt.Sprintf("node %q SpecsCore references changed from [%s] to [%s]", nodeID, strings.Join(bn.SpecRefs, ", "), strings.Join(pn.SpecRefs, ", ")),
			})
		}
	}

	if propRep.CriticalBreaks > baseRep.CriticalBreaks {
		diff.HasBreakingDiff = true
	}
	return diff
}

func nodesReachable(adj map[string][]string, src, dst string) bool {
	if src == "" || dst == "" {
		return false
	}
	seen := map[string]bool{src: true}
	q := []string{src}
	for len(q) > 0 {
		curr := q[0]
		q = q[1:]
		for _, nxt := range adj[curr] {
			if nxt == dst {
				return true
			}
			if !seen[nxt] {
				seen[nxt] = true
				q = append(q, nxt)
			}
		}
	}
	return false
}

func compareFieldMeanings(
	edgeLabel, prodNode, prodPortName, consNode, consPortName string,
	prodProv, consProv, edgeProv string,
	prodPort, consPort FlowPort,
	guarantees, expectations SemanticContract,
	seqOffset int,
) []CompatibilityFinding {
	var out []CompatibilityFinding
	seq := seqOffset
	nextID := func(field string) string {
		seq++
		return fmt.Sprintf("%s:meaning.%s#%d", edgeLabel, field, seq)
	}
	prodFields := map[string][]string{}
	for f, refs := range prodPort.FieldMeanings {
		prodFields[f] = append(prodFields[f], refs...)
	}
	for f, fc := range guarantees.Fields {
		if len(fc.Meaning) > 0 {
			prodFields[f] = append(prodFields[f], fc.Meaning...)
		}
	}
	consFields := map[string][]string{}
	for f, refs := range consPort.FieldMeanings {
		consFields[f] = append(consFields[f], refs...)
	}
	for f, fc := range expectations.Fields {
		if len(fc.Meaning) > 0 {
			consFields[f] = append(consFields[f], fc.Meaning...)
		}
	}
	fNames := make([]string, 0, len(consFields))
	for f := range consFields {
		fNames = append(fNames, f)
	}
	sort.Strings(fNames)
	for _, fn := range fNames {
		cRefs := consFields[fn]
		pRefs := prodFields[fn]
		if len(cRefs) == 0 || len(pRefs) == 0 {
			continue
		}
		pSet := map[string]bool{}
		for _, r := range pRefs {
			pSet[r] = true
		}
		missing := false
		for _, cr := range cRefs {
			if !pSet[cr] {
				missing = true
				break
			}
		}
		if missing {
			out = append(out, CompatibilityFinding{
				ID:                 nextID(fn),
				Severity:           SeverityCriticalBreak,
				Edge:               edgeLabel,
				ProducerNode:       prodNode,
				ProducerPort:       prodPortName,
				ConsumerNode:       consNode,
				ConsumerPort:       consPortName,
				Dimension:          "interpretation",
				Field:              fn,
				ProducerValue:      strings.Join(pRefs, ","),
				ConsumerExpected:   strings.Join(cRefs, ","),
				Provenance:         edgeProv,
				ProducerProvenance: prodProv,
				ConsumerProvenance: consProv,
				Message:            fmt.Sprintf("semantic meaning mismatch on %s field %q: producer binds %v, consumer expects %v", edgeLabel, fn, pRefs, cRefs),
			})
		}
	}
	return out
}

func compareProducerGuaranteeDiffs(nodeID, portName string, bg, pg SemanticContract, proposed *FlowDocument, diff *FlowDiffReport) {
	dims := []struct {
		name string
		bval string
		pval string
	}{
		{"cardinality", bg.Cardinality, pg.Cardinality},
		{"completeness", bg.Completeness, pg.Completeness},
		{"zero_value_handling", bg.ZeroValueHandling, pg.ZeroValueHandling},
		{"ordering", bg.Ordering, pg.Ordering},
		{"units", bg.Units, pg.Units},
		{"rounding", bg.Rounding, pg.Rounding},
		{"timing", bg.Timing, pg.Timing},
		{"freshness", bg.Freshness, pg.Freshness},
		{"uniqueness", bg.Uniqueness, pg.Uniqueness},
		{"error_semantics", bg.ErrorSemantics, pg.ErrorSemantics},
		{"interpretation", bg.Interpretation, pg.Interpretation},
	}

	for _, d := range dims {
		if canonicalValue(d.name, d.bval) == canonicalValue(d.name, d.pval) {
			continue
		}
		if d.bval != "" && d.pval == "" {
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:          ChangeGuaranteeRemoved,
				Severity:      SeverityWarningAssumption,
				Node:          nodeID,
				Port:          portName,
				Dimension:     d.name,
				BaselineValue: d.bval,
				ProposedValue: "",
				Provenance:    ProvenanceProposed,
				Message:       fmt.Sprintf("%s.outputs.%s removed guarantee %s=%q", nodeID, portName, d.name, d.bval),
			})
			continue
		}
		// Check whether the new value still satisfies all connected consumers.
		allConsumersSatisfied := true
		for _, e := range proposed.ResolvedEdges {
			if e.FromNode == nodeID && e.FromPort == portName {
				cons := proposed.Nodes[e.ToNode]
				inPort := cons.Inputs[e.ToPort]
				exp := mergeContracts(cons.Expectations, inPort.Expectations)
				expVal := contractDimValue(exp, d.name)
				if expVal != "" {
					if ok, _ := dimensionSatisfied(d.name, d.pval, expVal); !ok {
						allConsumersSatisfied = false
					}
				}
			}
		}
		if d.bval != "" && isStrongerOrEqual(d.name, d.pval, d.bval) && allConsumersSatisfied {
			diff.BenignChanges = append(diff.BenignChanges, ProposedChangeFinding{
				Kind:          ChangeBenign,
				Severity:      SeverityInfo,
				Node:          nodeID,
				Port:          portName,
				Dimension:     d.name,
				BaselineValue: d.bval,
				ProposedValue: d.pval,
				Provenance:    ProvenanceProposed,
				Message:       fmt.Sprintf("%s.outputs.%s strengthened or preserved %s (%q -> %q) without breaking downstream consumers", nodeID, portName, d.name, d.bval, d.pval),
			})
		} else if d.bval == "" && d.pval != "" && allConsumersSatisfied {
			diff.BenignChanges = append(diff.BenignChanges, ProposedChangeFinding{
				Kind:          ChangeBenign,
				Severity:      SeverityInfo,
				Node:          nodeID,
				Port:          portName,
				Dimension:     d.name,
				BaselineValue: "",
				ProposedValue: d.pval,
				Provenance:    ProvenanceProposed,
				Message:       fmt.Sprintf("%s.outputs.%s added guarantee %s=%q", nodeID, portName, d.name, d.pval),
			})
		} else if !allConsumersSatisfied {
			diff.HasBreakingDiff = true
		} else {
			// Changed between incompatible values on a port whose consumers didn't specify expectation.
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:          ChangeGuaranteeChanged,
				Severity:      SeverityWarningAssumption,
				Node:          nodeID,
				Port:          portName,
				Dimension:     d.name,
				BaselineValue: d.bval,
				ProposedValue: d.pval,
				Provenance:    ProvenanceProposed,
				Message:       fmt.Sprintf("%s.outputs.%s changed guarantee %s from %q to %q", nodeID, portName, d.name, d.bval, d.pval),
			})
		}
	}
}

func compareContractPair(
	edgeLabel, prodNode, prodPort, consNode, consPort string,
	prodProv, consProv, edgeProv string,
	guarantees, expectations SemanticContract,
) []CompatibilityFinding {
	var findings []CompatibilityFinding
	seq := 0
	nextID := func(dim, field string) string {
		seq++
		if field != "" {
			return fmt.Sprintf("%s:%s.%s#%d", edgeLabel, dim, field, seq)
		}
		return fmt.Sprintf("%s:%s#%d", edgeLabel, dim, seq)
	}

	// 1. Port/node-level core dimensions.
	dims := []struct {
		name     string
		prodVal  string
		consWant string
	}{
		{"cardinality", guarantees.Cardinality, expectations.Cardinality},
		{"completeness", guarantees.Completeness, expectations.Completeness},
		{"zero_value_handling", guarantees.ZeroValueHandling, expectations.ZeroValueHandling},
		{"ordering", guarantees.Ordering, expectations.Ordering},
		{"units", guarantees.Units, expectations.Units},
		{"rounding", guarantees.Rounding, expectations.Rounding},
		{"timing", guarantees.Timing, expectations.Timing},
		{"freshness", guarantees.Freshness, expectations.Freshness},
		{"uniqueness", guarantees.Uniqueness, expectations.Uniqueness},
		{"error_semantics", guarantees.ErrorSemantics, expectations.ErrorSemantics},
		{"interpretation", guarantees.Interpretation, expectations.Interpretation},
	}

	for _, d := range dims {
		if d.consWant == "" {
			continue
		}
		if f := checkDimension(nextID(d.name, ""), edgeLabel, prodNode, prodPort, consNode, consPort, prodProv, consProv, edgeProv, d.name, "", d.prodVal, d.consWant, false); f != nil {
			findings = append(findings, *f)
		}
	}

	// 2. Defaults map.
	defaultKeys := make([]string, 0, len(expectations.Defaults))
	for k := range expectations.Defaults {
		defaultKeys = append(defaultKeys, k)
	}
	sort.Strings(defaultKeys)
	for _, k := range defaultKeys {
		want := expectations.Defaults[k]
		if want == "" {
			continue
		}
		got := guarantees.Defaults[k]
		if f := checkDimension(nextID("defaults", k), edgeLabel, prodNode, prodPort, consNode, consPort, prodProv, consProv, edgeProv, "defaults", k, got, want, false); f != nil {
			findings = append(findings, *f)
		}
	}

	// 3. Per-field contract checks.
	fieldNames := make([]string, 0, len(expectations.Fields))
	for fn := range expectations.Fields {
		fieldNames = append(fieldNames, fn)
	}
	sort.Strings(fieldNames)
	for _, fn := range fieldNames {
		ce := expectations.Fields[fn]
		pg := guarantees.Fields[fn]
		fieldDims := []struct {
			dim  string
			got  string
			want string
		}{
			{"units", firstNonEmpty(pg.Units, guarantees.Units), ce.Units},
			{"rounding", firstNonEmpty(pg.Rounding, guarantees.Rounding), ce.Rounding},
			{"interpretation", firstNonEmpty(pg.Interpretation, guarantees.Interpretation), ce.Interpretation},
			{"zero_value_handling", firstNonEmpty(pg.ZeroValueHandling, guarantees.ZeroValueHandling), ce.ZeroValueHandling},
			{"ordering", firstNonEmpty(pg.Ordering, guarantees.Ordering), ce.Ordering},
			{"completeness", firstNonEmpty(pg.Completeness, guarantees.Completeness), ce.Completeness},
			{"timing", firstNonEmpty(pg.Timing, guarantees.Timing), ce.Timing},
			{"defaults", firstNonEmpty(pg.Default, guarantees.Defaults[fn]), ce.Default},
		}
		for _, fd := range fieldDims {
			if fd.want == "" {
				continue
			}
			if f := checkDimension(nextID(fd.dim, fn), edgeLabel, prodNode, prodPort, consNode, consPort, prodProv, consProv, edgeProv, fd.dim, fn, fd.got, fd.want, false); f != nil {
				findings = append(findings, *f)
			}
		}
		if ce.Nullable != nil {
			wantNull := fmt.Sprintf("%v", *ce.Nullable)
			gotNull := ""
			if pg.Nullable != nil {
				gotNull = fmt.Sprintf("%v", *pg.Nullable)
			}
			if gotNull == "" {
				findings = append(findings, CompatibilityFinding{
					ID:                 nextID("nullable", fn),
					Severity:           SeverityWarningAssumption,
					Edge:               edgeLabel,
					ProducerNode:       prodNode,
					ProducerPort:       prodPort,
					ConsumerNode:       consNode,
					ConsumerPort:       consPort,
					Dimension:          "nullable",
					Field:              fn,
					ConsumerExpected:   wantNull,
					Provenance:         edgeProv,
					ProducerProvenance: prodProv,
					ConsumerProvenance: consProv,
					Message:            fmt.Sprintf("consumer %s.%s expects field %q nullable=%s but producer %s.%s made no guarantee", consNode, consPort, fn, wantNull, prodNode, prodPort),
				})
			} else if *pg.Nullable && !*ce.Nullable {
				findings = append(findings, CompatibilityFinding{
					ID:                 nextID("nullable", fn),
					Severity:           SeverityCriticalBreak,
					Edge:               edgeLabel,
					ProducerNode:       prodNode,
					ProducerPort:       prodPort,
					ConsumerNode:       consNode,
					ConsumerPort:       consPort,
					Dimension:          "nullable",
					Field:              fn,
					ProducerValue:      gotNull,
					ConsumerExpected:   wantNull,
					Provenance:         edgeProv,
					ProducerProvenance: prodProv,
					ConsumerProvenance: consProv,
					Message:            fmt.Sprintf("field %q nullable mismatch on %s: producer guarantees %s, consumer expects %s", fn, edgeLabel, gotNull, wantNull),
				})
			}
		}
	}

	// 4. Explicit / discovered consumer assumptions.
	for _, a := range expectations.Assumptions {
		if a.Expected == "" {
			continue
		}
		got := resolveProducerValueForAssumption(guarantees, a.Dimension, a.Field)
		undocumented := a.Documented != nil && !*a.Documented
		ap := edgeProv
		if a.Provenance != "" {
			ap = combineProvenance(prodProv, normalizeProvenance(a.Provenance), "")
		}
		if f := checkDimension(nextID(a.Dimension, a.Field), edgeLabel, prodNode, prodPort, consNode, consPort, prodProv, consProv, ap, a.Dimension, a.Field, got, a.Expected, undocumented); f != nil {
			if a.Description != "" {
				f.Message += " (" + a.Description + ")"
			}
			findings = append(findings, *f)
		}
	}

	// 5. Extra custom dimensions.
	extraKeys := make([]string, 0, len(expectations.Extra))
	for k := range expectations.Extra {
		extraKeys = append(extraKeys, k)
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		want := expectations.Extra[k]
		if want == "" {
			continue
		}
		got := guarantees.Extra[k]
		if f := checkDimension(nextID("extra", k), edgeLabel, prodNode, prodPort, consNode, consPort, prodProv, consProv, edgeProv, k, "", got, want, false); f != nil {
			findings = append(findings, *f)
		}
	}

	return findings
}

func checkDimension(
	id, edgeLabel, prodNode, prodPort, consNode, consPort string,
	prodProv, consProv, edgeProv string,
	dim, field, prodVal, consWant string,
	forceUndeclaredWarning bool,
) *CompatibilityFinding {
	if strings.TrimSpace(prodVal) == "" {
		return &CompatibilityFinding{
			ID:                 id,
			Severity:           SeverityWarningAssumption,
			Edge:               edgeLabel,
			ProducerNode:       prodNode,
			ProducerPort:       prodPort,
			ConsumerNode:       consNode,
			ConsumerPort:       consPort,
			Dimension:          dim,
			Field:              field,
			ConsumerExpected:   consWant,
			Provenance:         edgeProv,
			ProducerProvenance: prodProv,
			ConsumerProvenance: consProv,
			Message:            formatUndeclaredMsg(edgeLabel, dim, field, consWant),
		}
	}

	ok, uncertain, reason := evalDimension(dim, prodVal, consWant)
	if uncertain {
		return &CompatibilityFinding{
			ID:                 id,
			Severity:           SeverityUncertain,
			Edge:               edgeLabel,
			ProducerNode:       prodNode,
			ProducerPort:       prodPort,
			ConsumerNode:       consNode,
			ConsumerPort:       consPort,
			Dimension:          dim,
			Field:              field,
			ProducerValue:      prodVal,
			ConsumerExpected:   consWant,
			Provenance:         edgeProv,
			ProducerProvenance: prodProv,
			ConsumerProvenance: consProv,
			Message:            fmt.Sprintf("uncertain %s compatibility on %s: producer %q vs consumer %q (%s)", dim, edgeLabel, prodVal, consWant, reason),
		}
	}
	if !ok {
		return &CompatibilityFinding{
			ID:                 id,
			Severity:           SeverityCriticalBreak,
			Edge:               edgeLabel,
			ProducerNode:       prodNode,
			ProducerPort:       prodPort,
			ConsumerNode:       consNode,
			ConsumerPort:       consPort,
			Dimension:          dim,
			Field:              field,
			ProducerValue:      prodVal,
			ConsumerExpected:   consWant,
			Provenance:         edgeProv,
			ProducerProvenance: prodProv,
			ConsumerProvenance: consProv,
			Message:            formatBreakMsg(edgeLabel, dim, field, prodVal, consWant, reason),
		}
	}

	if forceUndeclaredWarning {
		return &CompatibilityFinding{
			ID:                 id,
			Severity:           SeverityWarningAssumption,
			Edge:               edgeLabel,
			ProducerNode:       prodNode,
			ProducerPort:       prodPort,
			ConsumerNode:       consNode,
			ConsumerPort:       consPort,
			Dimension:          dim,
			Field:              field,
			ProducerValue:      prodVal,
			ConsumerExpected:   consWant,
			Provenance:         edgeProv,
			ProducerProvenance: prodProv,
			ConsumerProvenance: consProv,
			Message:            fmt.Sprintf("undocumented consumer assumption on %s (%s=%q)", edgeLabel, dim, consWant),
		}
	}

	return nil
}

func formatUndeclaredMsg(edgeLabel, dim, field, consWant string) string {
	target := dim
	if field != "" {
		target = dim + "[" + field + "]"
	}
	return fmt.Sprintf("undeclared producer guarantee on %s: consumer expects %s=%q, producer made no guarantee", edgeLabel, target, consWant)
}

func formatBreakMsg(edgeLabel, dim, field, prodVal, consWant, reason string) string {
	target := dim
	if field != "" {
		target = dim + "[" + field + "]"
	}
	msg := fmt.Sprintf("semantic contract break on %s for %s: producer guarantees %q, consumer expects %q", edgeLabel, target, prodVal, consWant)
	if reason != "" {
		msg += " (" + reason + ")"
	}
	return msg
}

func dimensionSatisfied(dim, prodRaw, consRaw string) (bool, string) {
	ok, uncertain, reason := evalDimension(dim, prodRaw, consRaw)
	if uncertain {
		return false, reason
	}
	return ok, reason
}

func evalDimension(dim, prodRaw, consRaw string) (ok bool, uncertain bool, reason string) {
	p := canonicalValue(dim, prodRaw)
	c := canonicalValue(dim, consRaw)
	if c == "" || c == "any" {
		return true, false, ""
	}
	if p == c {
		return true, false, ""
	}

	switch dim {
	case "cardinality":
		// one-to-one / exact satisfies any; anything else cannot satisfy one-to-one.
		if p == "one-to-one" && (c == "any" || c == "zero-or-one" || c == "one-to-many") {
			return true, false, ""
		}
		return false, false, "cardinality guarantee weaker than consumer requirement"

	case "completeness":
		if p == "complete" && (c == "partial" || c == "partial_window" || c == "best_effort") {
			return true, false, ""
		}
		return false, false, "completeness guarantee does not cover consumer requirement"

	case "ordering":
		if c == "unordered" {
			return true, false, ""
		}
		// event_time_asc satisfies generic asc; processing_time_asc does not.
		if p == "event_time_asc" && c == "asc" {
			return true, false, ""
		}
		if p == "event_time_desc" && c == "desc" {
			return true, false, ""
		}
		return false, false, "stream ordering mismatch"

	case "uniqueness":
		if (p == "unique" || p == "exactly_once") && (c == "at_least_once" || c == "duplicates_possible") {
			return true, false, ""
		}
		if strings.HasPrefix(p, "unique_by:") && c == "unique" {
			return true, false, ""
		}
		return false, false, "uniqueness guarantee weaker than consumer requirement"

	case "freshness":
		pLag, pOk := parseFreshnessLag(p)
		cLag, cOk := parseFreshnessLag(c)
		if pOk && cOk {
			if pLag <= cLag {
				return true, false, ""
			}
			return false, false, fmt.Sprintf("producer lag %s exceeds consumer max lag %s", pLag, cLag)
		}
		if (p == "realtime" || p == "streaming") && (c == "realtime" || c == "streaming") {
			if p == c || p == "realtime" {
				return true, false, ""
			}
		}
		if (p == "streaming" || p == "realtime") && cOk {
			return false, true, "unquantified streaming/realtime freshness cannot be proved against numeric consumer max lag statically"
		}
		return false, false, "freshness mismatch"

	case "rounding":
		if p == "exact" {
			return true, false, ""
		}
		return false, false, "rounding mode mismatch"

	default:
		return false, false, "contract value mismatch"
	}
}

func isStrongerOrEqual(dim, proposedRaw, baselineRaw string) bool {
	ok, _ := dimensionSatisfied(dim, proposedRaw, baselineRaw)
	return ok
}

func canonicalValue(dim, raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return ""
	}
	v = strings.ReplaceAll(v, "-", "_")
	v = strings.ReplaceAll(v, "'", "")

	switch dim {
	case "cardinality":
		switch v {
		case "one_to_one", "exact", "1:1":
			return "one-to-one"
		case "zero_or_one", "0..1", "optional":
			return "zero-or-one"
		case "one_to_many", "1:n":
			return "one-to-many"
		}
	case "completeness":
		switch v {
		case "complete", "finalized", "full", "all_records":
			return "complete"
		case "partial_window", "partial", "incomplete", "window_partial":
			return "partial_window"
		}
	case "zero_value_handling":
		switch v {
		case "preserve", "emit_zero", "include_zero", "keep_zero", "emit":
			return "preserve"
		case "drop_zero", "skip_zero", "omit_zero", "filter_zero", "drop", "skip":
			return "drop_zero"
		}
	case "ordering":
		switch v {
		case "asc", "ascending":
			return "asc"
		case "desc", "descending":
			return "desc"
		case "unordered", "none":
			return "unordered"
		}
	case "units":
		switch v {
		case "ms", "millisecond", "milliseconds":
			return "milliseconds"
		case "s", "sec", "second", "seconds":
			return "seconds"
		case "cent", "cents", "minor_cents":
			return "cents"
		case "eur_cent", "eur_cents":
			return "eur_cents"
		case "usd_cent", "usd_cents":
			return "usd_cents"
		case "gbp_cent", "gbp_cents":
			return "gbp_cents"
		case "eur", "euro", "euros":
			return "eur"
		case "usd", "dollar", "dollars":
			return "usd"
		}
	case "rounding":
		switch v {
		case "half_up", "round_half_up":
			return "half_up"
		case "half_even", "bankers", "banker_s", "round_half_even":
			return "half_even"
		case "truncate", "trunc":
			return "truncate"
		}
	case "uniqueness":
		switch v {
		case "deduplicated", "unique", "no_duplicates":
			return "unique"
		}
	case "error_semantics":
		switch v {
		case "dlq", "dead_letter", "dead_letter_queue", "dead_letter_port":
			return "dead_letter"
		case "drop_invalid", "skip_and_log":
			return "drop_invalid"
		}
	}
	return v
}

func parseFreshnessLag(v string) (time.Duration, bool) {
	switch v {
	case "hourly":
		return time.Hour, true
	case "daily":
		return 24 * time.Hour, true
	}
	if after, ok := strings.CutPrefix(v, "max_lag:"); ok {
		d, err := time.ParseDuration(strings.TrimSpace(after))
		if err == nil {
			return d, true
		}
	}
	return 0, false
}

func resolveProducerValueForAssumption(g SemanticContract, dim, field string) string {
	d := canonicalDimName(dim)
	if field != "" {
		if fc, ok := g.Fields[field]; ok {
			switch d {
			case "units":
				if fc.Units != "" {
					return fc.Units
				}
			case "rounding":
				if fc.Rounding != "" {
					return fc.Rounding
				}
			case "interpretation":
				if fc.Interpretation != "" {
					return fc.Interpretation
				}
			case "zero_value_handling":
				if fc.ZeroValueHandling != "" {
					return fc.ZeroValueHandling
				}
			case "ordering":
				if fc.Ordering != "" {
					return fc.Ordering
				}
			case "completeness":
				if fc.Completeness != "" {
					return fc.Completeness
				}
			case "timing":
				if fc.Timing != "" {
					return fc.Timing
				}
			case "defaults":
				if fc.Default != "" {
					return fc.Default
				}
			}
		}
		if d == "defaults" && g.Defaults[field] != "" {
			return g.Defaults[field]
		}
	}
	if v := contractDimValue(g, d); v != "" {
		return v
	}
	return g.Extra[dim]
}

func canonicalDimName(dim string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(dim)), "-", "_")
}

func contractDimValue(c SemanticContract, dim string) string {
	switch canonicalDimName(dim) {
	case "cardinality":
		return c.Cardinality
	case "completeness":
		return c.Completeness
	case "zero_value_handling":
		return c.ZeroValueHandling
	case "ordering":
		return c.Ordering
	case "units":
		return c.Units
	case "rounding":
		return c.Rounding
	case "timing":
		return c.Timing
	case "freshness":
		return c.Freshness
	case "uniqueness":
		return c.Uniqueness
	case "error_semantics":
		return c.ErrorSemantics
	case "interpretation":
		return c.Interpretation
	}
	return ""
}

func effectiveProvenance(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return normalizeProvenance(v)
		}
	}
	return ProvenanceDeclared
}

func combineProvenance(vals ...string) string {
	hasDiscovered := false
	hasObserved := false
	for _, v := range vals {
		switch strings.TrimSpace(v) {
		case ProvenanceProposed:
			return ProvenanceProposed
		case ProvenanceDiscovered:
			hasDiscovered = true
		case ProvenanceObserved:
			hasObserved = true
		}
	}
	if hasDiscovered {
		return ProvenanceDiscovered
	}
	if hasObserved {
		return ProvenanceObserved
	}
	return ProvenanceDeclared
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func safeFlowID(f *FlowDocument) string {
	if f == nil {
		return ""
	}
	return f.ID
}

func findingKey(f CompatibilityFinding) string {
	return f.Edge + "|" + f.Dimension + "|" + f.Field
}

func unionSortedKeys[V any](a, b map[string]V) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var out []string
	for k := range a {
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
