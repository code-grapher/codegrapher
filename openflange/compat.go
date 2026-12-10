package openflange

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	meaning "github.com/meaninggraph/cli/pkg/meaning"
	"github.com/specscore/specscore-cli/pkg/sourceref"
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
	ChangeNewBreak            ProposedChangeKind = "new_semantic_break"
	ChangeGuaranteeWeakened   ProposedChangeKind = "guarantee_weakened"
	ChangeGuaranteeChanged    ProposedChangeKind = "guarantee_changed"
	ChangeGuaranteeRemoved    ProposedChangeKind = "guarantee_removed"
	ChangeExpectationWeakened ProposedChangeKind = "expectation_weakened"
	ChangeInvariantDropped    ProposedChangeKind = "invariant_dropped"
	ChangeAssumptionExposed   ProposedChangeKind = "assumption_exposed"
	ChangeNodeRemoved         ProposedChangeKind = "node_removed"
	ChangePathRemoved         ProposedChangeKind = "path_removed"
	ChangeMeaningDrift        ProposedChangeKind = "meaning_drift"
	ChangeSpecDrift           ProposedChangeKind = "spec_drift"
	ChangeBenign              ProposedChangeKind = "benign_change"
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
	BaselineFlowID        string                  `json:"baselineFlowId"`
	ProposedFlowID        string                  `json:"proposedFlowId"`
	Verdict               string                  `json:"verdict"`
	RequiresHumanApproval bool                    `json:"requiresHumanApproval"`
	HasBreakingDiff       bool                    `json:"hasBreakingDiff"`
	RemovedNodes          int                     `json:"removedNodes,omitempty"`
	RemovedEdges          int                     `json:"removedEdges,omitempty"`
	BaselineReport        *CompatibilityReport    `json:"baselineReport"`
	ProposedReport        *CompatibilityReport    `json:"proposedReport"`
	Findings              []ProposedChangeFinding `json:"findings"`
	BenignChanges         []ProposedChangeFinding `json:"benignChanges,omitempty"`
	Disclaimer            string                  `json:"disclaimer"`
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
		expectations := mergeContracts(consNode.Expectations, consPort.Expectations)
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

		var edgeFindings []CompatibilityFinding
		var transformFindings []CompatibilityFinding
		guarantees, transformFindings = composeTransformEffects(edgeLabel, edge.FromNode, edge.FromPort, edge.ToNode, edge.ToPort, prodProv, consProv, edgeProv, prodNode, guarantees)
		edgeFindings = append(edgeFindings, transformFindings...)

		var edgeGuaranteeConflicts []CompatibilityFinding
		guarantees, edgeGuaranteeConflicts = mergeAdditiveEdgeContract(edgeLabel, edge.FromNode, edge.FromPort, edge.ToNode, edge.ToPort, prodProv, consProv, edgeProv, "guarantees", guarantees, edge.Guarantees, len(edgeFindings))
		edgeFindings = append(edgeFindings, edgeGuaranteeConflicts...)

		var edgeExpectationConflicts []CompatibilityFinding
		expectations, edgeExpectationConflicts = mergeAdditiveEdgeContract(edgeLabel, edge.FromNode, edge.FromPort, edge.ToNode, edge.ToPort, prodProv, consProv, edgeProv, "expectations", expectations, edge.Expectations, len(edgeFindings))
		edgeFindings = append(edgeFindings, edgeExpectationConflicts...)

		renamedConsToProd := matchRenamedFieldsByMeaning(prodPort, consPort, guarantees, expectations)
		edgeFindings = append(edgeFindings, compareContractPair(edgeLabel, edge.FromNode, edge.FromPort, edge.ToNode, edge.ToPort, prodProv, consProv, edgeProv, guarantees, expectations, renamedConsToProd)...)
		edgeFindings = append(edgeFindings, compareFieldMeanings(edgeLabel, edge.FromNode, edge.FromPort, edge.ToNode, edge.ToPort, prodProv, consProv, edgeProv, prodPort, consPort, guarantees, expectations, renamedConsToProd, len(edgeFindings))...)
		for i, uk := range edge.UnknownKeys {
			edgeFindings = append(edgeFindings, CompatibilityFinding{
				ID:                 fmt.Sprintf("%s:unknown_edge_key.%s#%d", edgeLabel, uk, len(edgeFindings)+i+1),
				Severity:           SeverityUncertain,
				Edge:               edgeLabel,
				ProducerNode:       edge.FromNode,
				ProducerPort:       edge.FromPort,
				ConsumerNode:       edge.ToNode,
				ConsumerPort:       edge.ToPort,
				Dimension:          "unknown_edge_key",
				ProducerValue:      uk,
				Provenance:         edgeProv,
				ProducerProvenance: prodProv,
				ConsumerProvenance: consProv,
				Message:            fmt.Sprintf("unrecognized flow edge key %q on %s cannot be verified statically", uk, edgeLabel),
			})
		}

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
		diff.RequiresHumanApproval = true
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
		if diff.HasBreakingDiff {
			diff.Verdict = "breaking"
		} else {
			diff.Verdict = "needs-review"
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
		switch f.Severity {
		case SeverityCriticalBreak:
			diff.HasBreakingDiff = true
		case SeverityUncertain:
			diff.RequiresHumanApproval = true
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
			compareDroppedPortMeanings(nodeID, portName, "outputs", bp, pp, bg, pg, SeverityWarningAssumption, false, diff)
		}

		inPorts := unionSortedKeys(bn.Inputs, pn.Inputs)
		for _, portName := range inPorts {
			bp := bn.Inputs[portName]
			pp := pn.Inputs[portName]
			be := mergeContracts(bn.Expectations, bp.Expectations)
			pe := mergeContracts(pn.Expectations, pp.Expectations)
			compareConsumerExpectationDiffs(nodeID, portName, bp, pp, be, pe, diff)
		}

		// Check MeaningGraph and SpecsCore reference drift on nodes (dropped refs require human approval).
		canonBaseMeanings := canonicalizeMeaningList(bn.MeaningRefs)
		canonPropMeanings := canonicalizeMeaningList(pn.MeaningRefs)
		if !stringSlicesEqual(canonBaseMeanings, canonPropMeanings) {
			dropped := missingRefs(canonBaseMeanings, canonPropMeanings)
			sev := SeverityInfo
			msg := fmt.Sprintf("node %q meaning references changed from [%s] to [%s]", nodeID, strings.Join(bn.MeaningRefs, ", "), strings.Join(pn.MeaningRefs, ", "))
			if len(dropped) > 0 {
				sev = SeverityWarningAssumption
				diff.RequiresHumanApproval = true
				msg = fmt.Sprintf("node %q dropped meaning references %v (requires human approval)", nodeID, dropped)
			}
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:          ChangeMeaningDrift,
				Severity:      sev,
				Node:          nodeID,
				Dimension:     "meaning_refs",
				BaselineValue: strings.Join(bn.MeaningRefs, ","),
				ProposedValue: strings.Join(pn.MeaningRefs, ","),
				Provenance:    ProvenanceProposed,
				Message:       msg,
			})
		}
		if !stringSlicesEqual(bn.SpecRefs, pn.SpecRefs) {
			dropped := missingRefs(bn.SpecRefs, pn.SpecRefs)
			sev := SeverityInfo
			msg := fmt.Sprintf("node %q SpecsCore references changed from [%s] to [%s]", nodeID, strings.Join(bn.SpecRefs, ", "), strings.Join(pn.SpecRefs, ", "))
			if len(dropped) > 0 {
				sev = SeverityWarningAssumption
				diff.RequiresHumanApproval = true
				msg = fmt.Sprintf("node %q dropped SpecsCore references %v (requires human approval)", nodeID, dropped)
			}
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:          ChangeSpecDrift,
				Severity:      sev,
				Node:          nodeID,
				Dimension:     "spec_refs",
				BaselineValue: strings.Join(bn.SpecRefs, ","),
				ProposedValue: strings.Join(pn.SpecRefs, ","),
				Provenance:    ProvenanceProposed,
				Message:       msg,
			})
		}
	}

	if propRep.CriticalBreaks > baseRep.CriticalBreaks {
		diff.HasBreakingDiff = true
	}
	if propRep.UncertainFindings > 0 {
		diff.RequiresHumanApproval = true
	}
	switch {
	case diff.HasBreakingDiff:
		diff.Verdict = "breaking"
	case diff.RequiresHumanApproval || propRep.UncertainFindings > 0 || propRep.UndeclaredAssumptions > 0:
		diff.Verdict = "needs-review"
	default:
		diff.Verdict = "benign"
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

// CanonicalMeaningRef returns the canonical form of a meaning:// or external
// concept IRI, normalizing scheme/host case, trailing slashes, and
// meaning://{host}/{org}/{repo}/{concept}?ref=... forms via sourceref.
// If raw carries a symbolic ?ref=HEAD, an error is returned.
func CanonicalMeaningRef(raw string) (string, error) {
	canon, _, _, err := parseMeaningIdentity(raw)
	return canon, err
}

func parseMeaningIdentity(raw string) (canonical, identity, pin string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", nil
	}
	if symbolicHEADQueryRe.MatchString(s) {
		return "", "", "", fmt.Errorf("symbolic ?ref=HEAD is not allowed in %q; pin an immutable commit", raw)
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "meaning://") {
		s = "meaning://" + s[len("meaning://"):]
		if t, perr := sourceref.ParseMeaningTarget(strings.TrimSuffix(s, "/")); perr == nil {
			t.Host = strings.ToLower(t.Host)
			canon := t.Canonical()
			tNoRef := *t
			tNoRef.Ref = ""
			return canon, tNoRef.Canonical(), t.Ref, nil
		}
		if cr, ok := meaning.ParseConceptRef(s); ok {
			base := strings.TrimSuffix(s, "/")
			if q := strings.IndexByte(base, '?'); q >= 0 {
				base = base[:q]
			}
			return strings.TrimSuffix(s, "/"), base, cr.Pin, nil
		}
		// Fallback for legacy 2/3-segment meaning://org/concept forms.
		body := strings.TrimPrefix(s, "meaning://")
		if q := strings.IndexByte(body, '?'); q >= 0 {
			query := body[q+1:]
			body = strings.TrimSuffix(body[:q], "/")
			if after, ok := strings.CutPrefix(query, "ref="); ok {
				pin = strings.TrimSpace(after)
				if strings.EqualFold(pin, "HEAD") {
					return "", "", "", fmt.Errorf("symbolic ?ref=HEAD is not allowed in %q", raw)
				}
				return "meaning://" + body + "?ref=" + pin, "meaning://" + body, pin, nil
			}
		}
		norm := "meaning://" + strings.TrimSuffix(body, "/")
		return norm, norm, "", nil
	}
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		if u, uerr := url.Parse(s); uerr == nil && u.Scheme != "" && u.Host != "" {
			u.Scheme = strings.ToLower(u.Scheme)
			u.Host = strings.ToLower(u.Host)
			u.Path = strings.TrimSuffix(u.Path, "/")
			pin = u.Query().Get("ref")
			if strings.EqualFold(strings.TrimSpace(pin), "HEAD") {
				return "", "", "", fmt.Errorf("symbolic ?ref=HEAD is not allowed in %q", raw)
			}
			canon := u.String()
			uNoRef := *u
			q := uNoRef.Query()
			q.Del("ref")
			uNoRef.RawQuery = q.Encode()
			return canon, uNoRef.String(), pin, nil
		}
	}
	norm := strings.TrimSuffix(s, "/")
	return norm, norm, "", nil
}

func canonicalizeMeaningList(refs []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(refs))
	for _, r := range refs {
		canon, _, _, err := parseMeaningIdentity(r)
		if err != nil {
			canon = strings.TrimSpace(r)
		}
		if canon == "" {
			continue
		}
		if _, ok := seen[canon]; !ok {
			seen[canon] = struct{}{}
			out = append(out, canon)
		}
	}
	sort.Strings(out)
	return out
}

func meaningRefSatisfied(expected string, provided []string) bool {
	expCanon, expID, expPin, expErr := parseMeaningIdentity(expected)
	if expErr != nil {
		return false
	}
	for _, p := range provided {
		pCanon, pID, pPin, pErr := parseMeaningIdentity(p)
		if pErr != nil {
			continue
		}
		if pCanon == expCanon {
			return true
		}
		if expID != "" && pID == expID {
			if expPin == "" || pPin == "" || expPin == pPin {
				return true
			}
		}
	}
	return false
}

func hasMissingMeaning(expected, provided []string) bool {
	for _, e := range expected {
		if !meaningRefSatisfied(e, provided) {
			return true
		}
	}
	return false
}

func collectFieldMeaningsMap(port FlowPort, contract SemanticContract) map[string][]string {
	out := map[string][]string{}
	for f, refs := range port.FieldMeanings {
		out[f] = append(out[f], canonicalizeMeaningList(refs)...)
	}
	for f, fc := range contract.Fields {
		if len(fc.Meaning) > 0 {
			out[f] = append(out[f], canonicalizeMeaningList(fc.Meaning)...)
		}
	}
	for f, refs := range out {
		out[f] = appendUniqueStrings(refs)
	}
	return out
}

// matchRenamedFieldsByMeaning pairs consumer fields with renamed producer fields
// when they lack an exact-name match on the producer and unambiguously share a
// canonical meaning:// URI.
func matchRenamedFieldsByMeaning(prodPort, consPort FlowPort, guarantees, expectations SemanticContract) map[string]string {
	prodMeanings := collectFieldMeaningsMap(prodPort, guarantees)
	consMeanings := collectFieldMeaningsMap(consPort, expectations)
	if len(prodMeanings) == 0 || len(consMeanings) == 0 {
		return nil
	}

	byIdentity := map[string][]string{}
	for pField, refs := range prodMeanings {
		if _, sameNameOnCons := consMeanings[pField]; sameNameOnCons {
			continue
		}
		if _, sameExpOnCons := expectations.Fields[pField]; sameExpOnCons {
			continue
		}
		for _, r := range refs {
			_, id, _, err := parseMeaningIdentity(r)
			if err != nil || id == "" {
				continue
			}
			byIdentity[id] = appendUniqueRef(byIdentity[id], pField)
		}
	}

	consToProd := map[string]string{}
	consNames := make([]string, 0, len(consMeanings))
	for cField := range consMeanings {
		consNames = append(consNames, cField)
	}
	sort.Strings(consNames)

	for _, cField := range consNames {
		if _, exactMeaning := prodMeanings[cField]; exactMeaning {
			continue
		}
		if _, exactGuarantee := guarantees.Fields[cField]; exactGuarantee {
			continue
		}
		var matches []string
		for _, r := range consMeanings[cField] {
			_, id, _, err := parseMeaningIdentity(r)
			if err != nil || id == "" {
				continue
			}
			for _, pf := range byIdentity[id] {
				matches = appendUniqueRef(matches, pf)
			}
		}
		if len(matches) == 1 {
			consToProd[cField] = matches[0]
		}
	}
	return consToProd
}

func compareFieldMeanings(
	edgeLabel, prodNode, prodPortName, consNode, consPortName string,
	prodProv, consProv, edgeProv string,
	prodPort, consPort FlowPort,
	guarantees, expectations SemanticContract,
	renamedConsToProd map[string]string,
	seqOffset int,
) []CompatibilityFinding {
	var out []CompatibilityFinding
	seq := seqOffset
	nextID := func(scope string) string {
		seq++
		return fmt.Sprintf("%s:meaning.%s#%d", edgeLabel, scope, seq)
	}

	// Port-level semantic meanings (without field scoping).
	pPortMeanings := canonicalizeMeaningList(prodPort.PortMeanings)
	cPortMeanings := canonicalizeMeaningList(consPort.PortMeanings)
	switch {
	case len(pPortMeanings) > 0 && len(cPortMeanings) == 0:
		out = append(out, CompatibilityFinding{
			ID:                 nextID("port"),
			Severity:           SeverityUncertain,
			Edge:               edgeLabel,
			ProducerNode:       prodNode,
			ProducerPort:       prodPortName,
			ConsumerNode:       consNode,
			ConsumerPort:       consPortName,
			Dimension:          "semantic",
			ProducerValue:      strings.Join(pPortMeanings, ","),
			Provenance:         edgeProv,
			ProducerProvenance: prodProv,
			ConsumerProvenance: consProv,
			Message:            fmt.Sprintf("one-sided port semantic meaning on %s: producer binds %v, consumer port declares no semantic meaning", edgeLabel, pPortMeanings),
		})
	case len(cPortMeanings) > 0 && len(pPortMeanings) == 0:
		out = append(out, CompatibilityFinding{
			ID:                 nextID("port"),
			Severity:           SeverityUncertain,
			Edge:               edgeLabel,
			ProducerNode:       prodNode,
			ProducerPort:       prodPortName,
			ConsumerNode:       consNode,
			ConsumerPort:       consPortName,
			Dimension:          "semantic",
			ConsumerExpected:   strings.Join(cPortMeanings, ","),
			Provenance:         edgeProv,
			ProducerProvenance: prodProv,
			ConsumerProvenance: consProv,
			Message:            fmt.Sprintf("one-sided port semantic meaning on %s: consumer expects %v, producer port declares no semantic meaning", edgeLabel, cPortMeanings),
		})
	case len(cPortMeanings) > 0 && len(pPortMeanings) > 0:
		if hasMissingMeaning(cPortMeanings, pPortMeanings) {
			out = append(out, CompatibilityFinding{
				ID:                 nextID("port"),
				Severity:           SeverityCriticalBreak,
				Edge:               edgeLabel,
				ProducerNode:       prodNode,
				ProducerPort:       prodPortName,
				ConsumerNode:       consNode,
				ConsumerPort:       consPortName,
				Dimension:          "semantic",
				ProducerValue:      strings.Join(pPortMeanings, ","),
				ConsumerExpected:   strings.Join(cPortMeanings, ","),
				Provenance:         edgeProv,
				ProducerProvenance: prodProv,
				ConsumerProvenance: consProv,
				Message:            fmt.Sprintf("port semantic meaning mismatch on %s: producer binds %v, consumer expects %v", edgeLabel, pPortMeanings, cPortMeanings),
			})
		}
	}

	prodFields := collectFieldMeaningsMap(prodPort, guarantees)
	consFields := collectFieldMeaningsMap(consPort, expectations)

	matchedProd := make(map[string]bool, len(renamedConsToProd))
	for _, pField := range renamedConsToProd {
		matchedProd[pField] = true
	}

	fNames := unionSortedKeys(prodFields, consFields)
	for _, fn := range fNames {
		cRefs := consFields[fn]
		pRefs := prodFields[fn]
		if len(pRefs) == 0 {
			if pAlias, ok := renamedConsToProd[fn]; ok {
				pRefs = prodFields[pAlias]
			}
		}
		if len(cRefs) == 0 && matchedProd[fn] {
			continue
		}
		switch {
		case len(cRefs) > 0 && len(pRefs) == 0:
			out = append(out, CompatibilityFinding{
				ID:                 nextID(fn),
				Severity:           SeverityUncertain,
				Edge:               edgeLabel,
				ProducerNode:       prodNode,
				ProducerPort:       prodPortName,
				ConsumerNode:       consNode,
				ConsumerPort:       consPortName,
				Dimension:          "semantic",
				Field:              fn,
				ConsumerExpected:   strings.Join(cRefs, ","),
				Provenance:         edgeProv,
				ProducerProvenance: prodProv,
				ConsumerProvenance: consProv,
				Message:            fmt.Sprintf("one-sided field semantic meaning on %s field %q: consumer expects %v, producer has no semantic binding", edgeLabel, fn, cRefs),
			})
		case len(pRefs) > 0 && len(cRefs) == 0:
			out = append(out, CompatibilityFinding{
				ID:                 nextID(fn),
				Severity:           SeverityUncertain,
				Edge:               edgeLabel,
				ProducerNode:       prodNode,
				ProducerPort:       prodPortName,
				ConsumerNode:       consNode,
				ConsumerPort:       consPortName,
				Dimension:          "semantic",
				Field:              fn,
				ProducerValue:      strings.Join(pRefs, ","),
				Provenance:         edgeProv,
				ProducerProvenance: prodProv,
				ConsumerProvenance: consProv,
				Message:            fmt.Sprintf("one-sided field semantic meaning on %s field %q: producer binds %v, consumer declares no semantic binding", edgeLabel, fn, pRefs),
			})
		case len(cRefs) > 0 && len(pRefs) > 0 && hasMissingMeaning(cRefs, pRefs):
			out = append(out, CompatibilityFinding{
				ID:                 nextID(fn),
				Severity:           SeverityCriticalBreak,
				Edge:               edgeLabel,
				ProducerNode:       prodNode,
				ProducerPort:       prodPortName,
				ConsumerNode:       consNode,
				ConsumerPort:       consPortName,
				Dimension:          "semantic",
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
			diff.RequiresHumanApproval = true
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
			diff.RequiresHumanApproval = true
		} else {
			// Changed between incompatible values on a port whose consumers didn't specify expectation.
			diff.RequiresHumanApproval = true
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
	renamedConsToProd map[string]string,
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
	resolveProducerField := func(consField string) (FieldContract, string) {
		if pg, ok := guarantees.Fields[consField]; ok {
			return pg, guarantees.Defaults[consField]
		}
		if alias, ok := renamedConsToProd[consField]; ok {
			return guarantees.Fields[alias], firstNonEmpty(guarantees.Defaults[consField], guarantees.Defaults[alias])
		}
		return FieldContract{}, guarantees.Defaults[consField]
	}
	fieldNames := make([]string, 0, len(expectations.Fields))
	for fn := range expectations.Fields {
		fieldNames = append(fieldNames, fn)
	}
	sort.Strings(fieldNames)
	for _, fn := range fieldNames {
		ce := expectations.Fields[fn]
		pg, pDefault := resolveProducerField(fn)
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
			{"defaults", firstNonEmpty(pg.Default, pDefault), ce.Default},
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

	// 6. Structured RFC 0005 sub-field checks (ordering.scope/partitionKey/monotonic,
	// units.scaleFactor/currencyField, precision.decimalPlaces, freshness.watermarkLagMs,
	// errorSemantics.idempotent, operationalConstraints.classification/rateLimit,
	// timing SLA/timeout, uniqueness scope/key).
	if expectations.OrderingScope != "" && !strings.EqualFold(expectations.OrderingScope, "unordered") {
		if guarantees.OrderingScope == "" {
			if f := checkDimension(nextID("ordering_scope", ""), edgeLabel, prodNode, prodPort, consNode, consPort, prodProv, consProv, edgeProv, "ordering_scope", "", "", expectations.OrderingScope, false); f != nil {
				findings = append(findings, *f)
			}
		} else {
			pRank := orderingScopeRank(guarantees.OrderingScope)
			cRank := orderingScopeRank(expectations.OrderingScope)
			switch {
			case pRank < 0 || cRank < 0:
				findings = append(findings, CompatibilityFinding{
					ID: nextID("ordering_scope", ""), Severity: SeverityUncertain, Edge: edgeLabel,
					ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
					Dimension: "ordering", ProducerValue: guarantees.OrderingScope, ConsumerExpected: expectations.OrderingScope,
					Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
					Message: fmt.Sprintf("unrecognized ordering scope on %s: producer %q vs consumer %q", edgeLabel, guarantees.OrderingScope, expectations.OrderingScope),
				})
			case pRank < cRank:
				findings = append(findings, CompatibilityFinding{
					ID: nextID("ordering_scope", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
					ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
					Dimension: "ordering", ProducerValue: guarantees.OrderingScope, ConsumerExpected: expectations.OrderingScope,
					Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
					Message: fmt.Sprintf("ordering scope mismatch on %s: producer %q is weaker than consumer expected %q", edgeLabel, guarantees.OrderingScope, expectations.OrderingScope),
				})
			}
		}
	}
	if len(expectations.OrderingPartitionKey) > 0 {
		switch {
		case len(guarantees.OrderingPartitionKey) == 0:
			findings = append(findings, CompatibilityFinding{
				ID: nextID("ordering_partition_key", ""), Severity: SeverityWarningAssumption, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "ordering", ConsumerExpected: strings.Join(expectations.OrderingPartitionKey, ","),
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("undeclared ordering partitionKey on %s: consumer expects %v, producer made no guarantee", edgeLabel, expectations.OrderingPartitionKey),
			})
		case !slices.Equal(guarantees.OrderingPartitionKey, expectations.OrderingPartitionKey):
			findings = append(findings, CompatibilityFinding{
				ID: nextID("ordering_partition_key", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "ordering", ProducerValue: strings.Join(guarantees.OrderingPartitionKey, ","), ConsumerExpected: strings.Join(expectations.OrderingPartitionKey, ","),
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("ordering partitionKey mismatch on %s: producer %v vs consumer %v", edgeLabel, guarantees.OrderingPartitionKey, expectations.OrderingPartitionKey),
			})
		}
	}
	if expectations.OrderingMonotonic != nil && *expectations.OrderingMonotonic {
		switch {
		case guarantees.OrderingMonotonic == nil:
			findings = append(findings, CompatibilityFinding{
				ID: nextID("ordering_monotonic", ""), Severity: SeverityWarningAssumption, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "ordering", ConsumerExpected: "monotonic=true",
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("undeclared ordering.monotonic guarantee on %s: consumer expects monotonic=true", edgeLabel),
			})
		case !*guarantees.OrderingMonotonic:
			findings = append(findings, CompatibilityFinding{
				ID: nextID("ordering_monotonic", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "ordering", ProducerValue: "monotonic=false", ConsumerExpected: "monotonic=true",
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("ordering monotonicity mismatch on %s: producer guarantees monotonic=false, consumer expects monotonic=true", edgeLabel),
			})
		}
	}

	if expectations.UnitsScaleFactor != nil && guarantees.UnitsScaleFactor != nil && *guarantees.UnitsScaleFactor != *expectations.UnitsScaleFactor {
		findings = append(findings, CompatibilityFinding{
			ID: nextID("units_scale", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
			ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
			Dimension: "units", ProducerValue: fmt.Sprintf("scaleFactor=%g", *guarantees.UnitsScaleFactor), ConsumerExpected: fmt.Sprintf("scaleFactor=%g", *expectations.UnitsScaleFactor),
			Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
			Message: fmt.Sprintf("unit scaleFactor mismatch on %s: producer %g, consumer expects %g", edgeLabel, *guarantees.UnitsScaleFactor, *expectations.UnitsScaleFactor),
		})
	}
	if expectations.UnitsCurrencyField != "" && guarantees.UnitsCurrencyField != "" && !strings.EqualFold(guarantees.UnitsCurrencyField, expectations.UnitsCurrencyField) {
		findings = append(findings, CompatibilityFinding{
			ID: nextID("units_currency_field", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
			ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
			Dimension: "units", ProducerValue: guarantees.UnitsCurrencyField, ConsumerExpected: expectations.UnitsCurrencyField,
			Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
			Message: fmt.Sprintf("currencyField mismatch on %s: producer %q, consumer expects %q", edgeLabel, guarantees.UnitsCurrencyField, expectations.UnitsCurrencyField),
		})
	}
	for _, fn := range fieldNames {
		ce := expectations.Fields[fn]
		pg, _ := resolveProducerField(fn)
		if ce.ScaleFactor != nil && pg.ScaleFactor != nil && *pg.ScaleFactor != *ce.ScaleFactor {
			findings = append(findings, CompatibilityFinding{
				ID: nextID("units_scale", fn), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "units", Field: fn, ProducerValue: fmt.Sprintf("scaleFactor=%g", *pg.ScaleFactor), ConsumerExpected: fmt.Sprintf("scaleFactor=%g", *ce.ScaleFactor),
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("field %q unit scaleFactor mismatch on %s: producer %g, consumer expects %g", fn, edgeLabel, *pg.ScaleFactor, *ce.ScaleFactor),
			})
		}
		if ce.CurrencyField != "" && pg.CurrencyField != "" && !strings.EqualFold(pg.CurrencyField, ce.CurrencyField) {
			findings = append(findings, CompatibilityFinding{
				ID: nextID("units_currency_field", fn), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "units", Field: fn, ProducerValue: pg.CurrencyField, ConsumerExpected: ce.CurrencyField,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("field %q currencyField mismatch on %s: producer %q, consumer expects %q", fn, edgeLabel, pg.CurrencyField, ce.CurrencyField),
			})
		}
		if ce.DecimalPlaces != nil && pg.DecimalPlaces != nil && *pg.DecimalPlaces < *ce.DecimalPlaces {
			findings = append(findings, CompatibilityFinding{
				ID: nextID("precision_decimals", fn), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "precision", Field: fn, ProducerValue: fmt.Sprintf("decimalPlaces=%d", *pg.DecimalPlaces), ConsumerExpected: fmt.Sprintf("decimalPlaces=%d", *ce.DecimalPlaces),
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("field %q precision decimalPlaces mismatch on %s: producer %d < consumer %d", fn, edgeLabel, *pg.DecimalPlaces, *ce.DecimalPlaces),
			})
		}
	}

	if expectations.PrecisionDecimalPlaces != nil && guarantees.PrecisionDecimalPlaces != nil && *guarantees.PrecisionDecimalPlaces < *expectations.PrecisionDecimalPlaces {
		findings = append(findings, CompatibilityFinding{
			ID: nextID("precision_decimals", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
			ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
			Dimension: "precision", ProducerValue: fmt.Sprintf("decimalPlaces=%d", *guarantees.PrecisionDecimalPlaces), ConsumerExpected: fmt.Sprintf("decimalPlaces=%d", *expectations.PrecisionDecimalPlaces),
			Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
			Message: fmt.Sprintf("precision decimalPlaces mismatch on %s: producer %d < consumer expected %d", edgeLabel, *guarantees.PrecisionDecimalPlaces, *expectations.PrecisionDecimalPlaces),
		})
	}

	if expectations.OperationalClassification != "" {
		switch {
		case guarantees.OperationalClassification == "":
			findings = append(findings, CompatibilityFinding{
				ID: nextID("operational_classification", ""), Severity: SeverityWarningAssumption, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "operational_constraints", ConsumerExpected: expectations.OperationalClassification,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("undeclared operational classification on %s: consumer expects <= %q, producer made no declaration", edgeLabel, expectations.OperationalClassification),
			})
		case classificationRank(guarantees.OperationalClassification) > classificationRank(expectations.OperationalClassification):
			findings = append(findings, CompatibilityFinding{
				ID: nextID("operational_classification", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "operational_constraints", ProducerValue: guarantees.OperationalClassification, ConsumerExpected: expectations.OperationalClassification,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("operational classification mismatch on %s: producer emits %q exceeding consumer limit %q", edgeLabel, guarantees.OperationalClassification, expectations.OperationalClassification),
			})
		}
	}
	if expectations.RateLimit != "" {
		switch {
		case guarantees.RateLimit == "":
			findings = append(findings, CompatibilityFinding{
				ID: nextID("rate_limit", ""), Severity: SeverityWarningAssumption, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "operational_constraints", ConsumerExpected: expectations.RateLimit,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("undeclared rateLimit on %s: consumer expects %q", edgeLabel, expectations.RateLimit),
			})
		case !strings.EqualFold(strings.TrimSpace(guarantees.RateLimit), strings.TrimSpace(expectations.RateLimit)):
			findings = append(findings, CompatibilityFinding{
				ID: nextID("rate_limit", ""), Severity: SeverityUncertain, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "operational_constraints", ProducerValue: guarantees.RateLimit, ConsumerExpected: expectations.RateLimit,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("rateLimit expressions differ on %s (%q vs %q); cannot verify rate equivalence statically", edgeLabel, guarantees.RateLimit, expectations.RateLimit),
			})
		}
	}
	if expectations.FreshnessWatermarkMs != nil {
		switch {
		case guarantees.FreshnessWatermarkMs == nil:
			findings = append(findings, CompatibilityFinding{
				ID: nextID("freshness_watermark", ""), Severity: SeverityWarningAssumption, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "freshness", ConsumerExpected: fmt.Sprintf("watermarkLagMs=%d", *expectations.FreshnessWatermarkMs),
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("undeclared freshness watermarkLagMs on %s: consumer expects <= %dms", edgeLabel, *expectations.FreshnessWatermarkMs),
			})
		case *guarantees.FreshnessWatermarkMs > *expectations.FreshnessWatermarkMs:
			findings = append(findings, CompatibilityFinding{
				ID: nextID("freshness_watermark", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "freshness", ProducerValue: fmt.Sprintf("watermarkLagMs=%d", *guarantees.FreshnessWatermarkMs), ConsumerExpected: fmt.Sprintf("watermarkLagMs=%d", *expectations.FreshnessWatermarkMs),
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("freshness watermarkLagMs %dms exceeds consumer maximum %dms on %s", *guarantees.FreshnessWatermarkMs, *expectations.FreshnessWatermarkMs, edgeLabel),
			})
		}
	}
	if expectations.ErrorIdempotent != nil && *expectations.ErrorIdempotent {
		switch {
		case guarantees.ErrorIdempotent == nil:
			findings = append(findings, CompatibilityFinding{
				ID: nextID("error_idempotent", ""), Severity: SeverityWarningAssumption, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "error_semantics", ConsumerExpected: "idempotent=true",
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("undeclared errorSemantics.idempotent on %s: consumer expects idempotent=true", edgeLabel),
			})
		case !*guarantees.ErrorIdempotent:
			findings = append(findings, CompatibilityFinding{
				ID: nextID("error_idempotent", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "error_semantics", ProducerValue: "idempotent=false", ConsumerExpected: "idempotent=true",
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("errorSemantics idempotent mismatch on %s: producer guarantees false, consumer expects true", edgeLabel),
			})
		}
	}

	if guarantees.TimingMaxLatencyMs != nil {
		if expectations.TimingTimeoutMs != nil && *guarantees.TimingMaxLatencyMs > *expectations.TimingTimeoutMs {
			findings = append(findings, CompatibilityFinding{
				ID: nextID("timing_timeout", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "timing", ProducerValue: fmt.Sprintf("maxLatencyMs=%g", *guarantees.TimingMaxLatencyMs), ConsumerExpected: fmt.Sprintf("timeoutMs=%g", *expectations.TimingTimeoutMs),
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("timing latency %gms exceeds consumer timeout %gms on %s", *guarantees.TimingMaxLatencyMs, *expectations.TimingTimeoutMs, edgeLabel),
			})
		}
		if expectations.TimingSLALatencyMs != nil && *guarantees.TimingMaxLatencyMs > *expectations.TimingSLALatencyMs {
			findings = append(findings, CompatibilityFinding{
				ID: nextID("timing_sla", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "timing", ProducerValue: fmt.Sprintf("maxLatencyMs=%g", *guarantees.TimingMaxLatencyMs), ConsumerExpected: fmt.Sprintf("slaLatencyMs=%g", *expectations.TimingSLALatencyMs),
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("timing latency %gms exceeds consumer SLA %gms on %s", *guarantees.TimingMaxLatencyMs, *expectations.TimingSLALatencyMs, edgeLabel),
			})
		}
	}

	if expectations.UniquenessScope != "" {
		switch {
		case guarantees.UniquenessScope == "":
			findings = append(findings, CompatibilityFinding{
				ID: nextID("uniqueness_scope", ""), Severity: SeverityWarningAssumption, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "uniqueness", ConsumerExpected: expectations.UniquenessScope,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("undeclared uniqueness scope on %s: consumer expects %q, producer made no declaration", edgeLabel, expectations.UniquenessScope),
			})
		case uniquenessScopeRank(guarantees.UniquenessScope) < 0 || uniquenessScopeRank(expectations.UniquenessScope) < 0:
			findings = append(findings, CompatibilityFinding{
				ID: nextID("uniqueness_scope", ""), Severity: SeverityUncertain, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "uniqueness", ProducerValue: guarantees.UniquenessScope, ConsumerExpected: expectations.UniquenessScope,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("unrecognized uniqueness scope on %s: producer %q vs consumer %q", edgeLabel, guarantees.UniquenessScope, expectations.UniquenessScope),
			})
		case uniquenessScopeRank(guarantees.UniquenessScope) < uniquenessScopeRank(expectations.UniquenessScope):
			findings = append(findings, CompatibilityFinding{
				ID: nextID("uniqueness_scope", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "uniqueness", ProducerValue: guarantees.UniquenessScope, ConsumerExpected: expectations.UniquenessScope,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("uniqueness scope mismatch on %s: producer %q weaker than consumer %q", edgeLabel, guarantees.UniquenessScope, expectations.UniquenessScope),
			})
		}
	}
	if expectations.IdempotencyKey != "" && guarantees.IdempotencyKey != "" && expectations.IdempotencyKey != guarantees.IdempotencyKey {
		findings = append(findings, CompatibilityFinding{
			ID: nextID("idempotency_key", ""), Severity: SeverityCriticalBreak, Edge: edgeLabel,
			ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
			Dimension: "uniqueness", ProducerValue: guarantees.IdempotencyKey, ConsumerExpected: expectations.IdempotencyKey,
			Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
			Message: fmt.Sprintf("idempotencyKey mismatch on %s: producer %q vs consumer %q", edgeLabel, guarantees.IdempotencyKey, expectations.IdempotencyKey),
		})
	}

	// 7. Business invariants declared on consumer expectations vs producer guarantees.
	for _, inv := range expectations.BusinessInvariants {
		key := invariantKey(inv)
		if key == "" {
			continue
		}
		if !hasBusinessInvariant(guarantees.BusinessInvariants, key) {
			sev := SeverityWarningAssumption
			if len(guarantees.BusinessInvariants) > 0 {
				sev = SeverityCriticalBreak
			}
			findings = append(findings, CompatibilityFinding{
				ID: nextID("business_invariant", key), Severity: sev, Edge: edgeLabel,
				ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
				Dimension: "business_invariants", ConsumerExpected: key,
				Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
				Message: fmt.Sprintf("consumer expects business invariant %q not guaranteed by producer on %s", key, edgeLabel),
			})
		}
	}

	// 8. Unknown contract keys on guarantees or expectations must yield uncertain rather than silent green.
	for _, uk := range guarantees.UnknownKeys {
		findings = append(findings, CompatibilityFinding{
			ID: nextID("unknown_key", uk), Severity: SeverityUncertain, Edge: edgeLabel,
			ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
			Dimension: "unknown_contract_key", ProducerValue: uk,
			Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
			Message: fmt.Sprintf("unrecognized guarantee contract key %q on %s cannot be verified statically", uk, edgeLabel),
		})
	}
	for _, uk := range expectations.UnknownKeys {
		findings = append(findings, CompatibilityFinding{
			ID: nextID("unknown_key", uk), Severity: SeverityUncertain, Edge: edgeLabel,
			ProducerNode: prodNode, ProducerPort: prodPort, ConsumerNode: consNode, ConsumerPort: consPort,
			Dimension: "unknown_contract_key", ConsumerExpected: uk,
			Provenance: edgeProv, ProducerProvenance: prodProv, ConsumerProvenance: consProv,
			Message: fmt.Sprintf("unrecognized expectation contract key %q on %s cannot be verified statically", uk, edgeLabel),
		})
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

	case "zero_value_handling", "units", "timing", "error_semantics", "interpretation", "defaults":
		return false, false, "contract value mismatch"

	default:
		return false, true, fmt.Sprintf("unknown contract dimension %q cannot be verified statically", dim)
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

func composeTransformEffects(
	edgeLabel, prodNode, prodPort, consNode, consPort string,
	prodProv, consProv, edgeProv string,
	node FlowNode,
	baseGuarantees SemanticContract,
) (SemanticContract, []CompatibilityFinding) {
	effective := mergeContracts(SemanticContract{}, baseGuarantees)
	var findings []CompatibilityFinding
	seq := 0
	for _, tr := range node.Transforms {
		if len(tr.Outputs) > 0 && !slices.Contains(tr.Outputs, prodPort) {
			continue
		}
		if tr.ContractEffects == nil {
			continue
		}
		dims := []string{
			"cardinality", "completeness", "zero_value_handling", "ordering",
			"units", "rounding", "timing", "freshness", "uniqueness", "error_semantics", "interpretation",
		}
		for _, dim := range dims {
			effVal := contractDimValue(*tr.ContractEffects, dim)
			if effVal == "" {
				continue
			}
			baseVal := contractDimValue(effective, dim)
			if baseVal != "" && canonicalValue(dim, effVal) != canonicalValue(dim, baseVal) && !isStrongerOrEqual(dim, effVal, baseVal) {
				seq++
				findings = append(findings, CompatibilityFinding{
					ID:                 fmt.Sprintf("%s:contract_effects.%s#%d", edgeLabel, dim, seq),
					Severity:           SeverityCriticalBreak,
					Edge:               edgeLabel,
					ProducerNode:       prodNode,
					ProducerPort:       prodPort,
					ConsumerNode:       consNode,
					ConsumerPort:       consPort,
					Dimension:          "contract_effects",
					ProducerValue:      effVal,
					ConsumerExpected:   baseVal,
					Provenance:         edgeProv,
					ProducerProvenance: prodProv,
					ConsumerProvenance: consProv,
					Message:            fmt.Sprintf("transform %q (%s) contractEffects sets %s=%q contradicting port guarantee %q", tr.ID, tr.Operation, dim, effVal, baseVal),
				})
			}
		}
		effective = mergeContracts(effective, *tr.ContractEffects)
	}
	return effective, findings
}

func edgeScalarStrongerOrEqual(dim, edgeVal, portVal string) bool {
	switch dim {
	case "ordering_scope":
		er := orderingScopeRank(edgeVal)
		pr := orderingScopeRank(portVal)
		return er >= 0 && pr >= 0 && er >= pr
	case "uniqueness_scope":
		er := uniquenessScopeRank(edgeVal)
		pr := uniquenessScopeRank(portVal)
		return er >= 0 && pr >= 0 && er >= pr
	case "operational_constraints":
		return classificationRank(edgeVal) <= classificationRank(portVal)
	case "units_currency_field", "rate_limit", "uniqueness_idempotency_key":
		return strings.EqualFold(strings.TrimSpace(edgeVal), strings.TrimSpace(portVal))
	default:
		return isStrongerOrEqual(dim, edgeVal, portVal)
	}
}

func mergeAdditiveEdgeContract(
	edgeLabel, prodNode, prodPort, consNode, consPort string,
	prodProv, consProv, edgeProv, role string,
	portContract, edgeContract SemanticContract,
	seqOffset int,
) (SemanticContract, []CompatibilityFinding) {
	out := mergeContracts(SemanticContract{}, portContract)
	var findings []CompatibilityFinding
	seq := seqOffset
	isProducerGuarantee := role == "guarantees"

	emit := func(sev Severity, suffix, prodVal, expVal, msg string) {
		seq++
		findings = append(findings, CompatibilityFinding{
			ID:                 fmt.Sprintf("%s:edge_contract.%s#%d", edgeLabel, suffix, seq),
			Severity:           sev,
			Edge:               edgeLabel,
			ProducerNode:       prodNode,
			ProducerPort:       prodPort,
			ConsumerNode:       consNode,
			ConsumerPort:       consPort,
			Dimension:          "edge_contract",
			ProducerValue:      prodVal,
			ConsumerExpected:   expVal,
			Provenance:         edgeProv,
			ProducerProvenance: prodProv,
			ConsumerProvenance: consProv,
			Message:            msg,
		})
	}

	checkScalar := func(dim, portVal, edgeVal string, assign func(string)) {
		if edgeVal == "" {
			return
		}
		if isProducerGuarantee {
			if portVal == "" {
				emit(SeverityWarningAssumption, dim, "", edgeVal,
					fmt.Sprintf("edge guarantees.%s=%q declared for undeclared producer guarantee on %s; producer guarantee remains undeclared and needs review", dim, edgeVal, edgeLabel))
				return
			}
			if canonicalValue(dim, portVal) != canonicalValue(dim, edgeVal) {
				emit(SeverityCriticalBreak, dim, portVal, edgeVal,
					fmt.Sprintf("edge guarantees.%s=%q contradicts producer port guarantee %q (incompatible per RFC 0005 additive-only rule)", dim, edgeVal, portVal))
			}
			return
		}
		if portVal == "" {
			assign(edgeVal)
			return
		}
		if canonicalValue(dim, portVal) != canonicalValue(dim, edgeVal) {
			if edgeScalarStrongerOrEqual(dim, edgeVal, portVal) {
				assign(edgeVal)
				return
			}
			emit(SeverityCriticalBreak, dim, portVal, edgeVal,
				fmt.Sprintf("edge %s.%s=%q contradicts or weakens consumer port expectation %q (incompatible per RFC 0005 additive-only rule)", role, dim, edgeVal, portVal))
		}
	}

	checkScalar("cardinality", out.Cardinality, edgeContract.Cardinality, func(v string) { out.Cardinality = v })
	checkScalar("completeness", out.Completeness, edgeContract.Completeness, func(v string) { out.Completeness = v })
	checkScalar("zero_value_handling", out.ZeroValueHandling, edgeContract.ZeroValueHandling, func(v string) { out.ZeroValueHandling = v })
	checkScalar("ordering", out.Ordering, edgeContract.Ordering, func(v string) { out.Ordering = v })
	checkScalar("units", out.Units, edgeContract.Units, func(v string) { out.Units = v })
	checkScalar("rounding", out.Rounding, edgeContract.Rounding, func(v string) { out.Rounding = v })
	checkScalar("timing", out.Timing, edgeContract.Timing, func(v string) { out.Timing = v })
	checkScalar("freshness", out.Freshness, edgeContract.Freshness, func(v string) { out.Freshness = v })
	checkScalar("uniqueness", out.Uniqueness, edgeContract.Uniqueness, func(v string) { out.Uniqueness = v })
	checkScalar("error_semantics", out.ErrorSemantics, edgeContract.ErrorSemantics, func(v string) { out.ErrorSemantics = v })
	checkScalar("interpretation", out.Interpretation, edgeContract.Interpretation, func(v string) { out.Interpretation = v })
	checkScalar("ordering_scope", out.OrderingScope, edgeContract.OrderingScope, func(v string) { out.OrderingScope = v })
	checkScalar("uniqueness_scope", out.UniquenessScope, edgeContract.UniquenessScope, func(v string) { out.UniquenessScope = v })
	checkScalar("operational_constraints", out.OperationalClassification, edgeContract.OperationalClassification, func(v string) { out.OperationalClassification = v })
	checkScalar("units_currency_field", out.UnitsCurrencyField, edgeContract.UnitsCurrencyField, func(v string) { out.UnitsCurrencyField = v })
	checkScalar("rate_limit", out.RateLimit, edgeContract.RateLimit, func(v string) { out.RateLimit = v })
	checkScalar("uniqueness_idempotency_key", out.IdempotencyKey, edgeContract.IdempotencyKey, func(v string) { out.IdempotencyKey = v })

	checkLatencyUpperBound := func(dim string, portPtr **float64, edgePtr *float64) {
		if edgePtr == nil {
			return
		}
		ev := *edgePtr
		switch {
		case isProducerGuarantee && *portPtr == nil:
			emit(SeverityWarningAssumption, dim, "", fmt.Sprintf("%g", ev),
				fmt.Sprintf("edge guarantees.%s=%g declared for undeclared producer guarantee", dim, ev))
		case *portPtr == nil:
			v := ev
			*portPtr = &v
		case isProducerGuarantee && **portPtr != ev:
			emit(SeverityCriticalBreak, dim, fmt.Sprintf("%g", **portPtr), fmt.Sprintf("%g", ev),
				fmt.Sprintf("edge guarantees.%s=%g contradicts producer %g (incompatible)", dim, ev, **portPtr))
		case !isProducerGuarantee && ev > **portPtr:
			emit(SeverityCriticalBreak, dim, fmt.Sprintf("%g", **portPtr), fmt.Sprintf("%g", ev),
				fmt.Sprintf("edge %s.%s=%g relaxes consumer expectation %g (incompatible)", role, dim, ev, **portPtr))
		case !isProducerGuarantee && ev < **portPtr:
			v := ev
			*portPtr = &v
		}
	}
	checkLatencyUpperBound("timing_maxLatencyMs", &out.TimingMaxLatencyMs, edgeContract.TimingMaxLatencyMs)
	checkLatencyUpperBound("timing_slaLatencyMs", &out.TimingSLALatencyMs, edgeContract.TimingSLALatencyMs)
	checkLatencyUpperBound("timing_timeoutMs", &out.TimingTimeoutMs, edgeContract.TimingTimeoutMs)

	if edgeContract.UnitsScaleFactor != nil {
		ev := *edgeContract.UnitsScaleFactor
		switch {
		case isProducerGuarantee && out.UnitsScaleFactor == nil:
			emit(SeverityWarningAssumption, "units_scaleFactor", "", fmt.Sprintf("%g", ev),
				fmt.Sprintf("edge guarantees.units.scaleFactor=%g declared for undeclared producer guarantee", ev))
		case out.UnitsScaleFactor == nil:
			out.UnitsScaleFactor = &ev
		case *out.UnitsScaleFactor != ev:
			emit(SeverityCriticalBreak, "units_scaleFactor", fmt.Sprintf("%g", *out.UnitsScaleFactor), fmt.Sprintf("%g", ev),
				fmt.Sprintf("edge %s.units.scaleFactor=%g conflicts with port %g (incompatible)", role, ev, *out.UnitsScaleFactor))
		}
	}
	if edgeContract.PrecisionDecimalPlaces != nil {
		ev := *edgeContract.PrecisionDecimalPlaces
		switch {
		case isProducerGuarantee && out.PrecisionDecimalPlaces == nil:
			emit(SeverityWarningAssumption, "precision_decimalPlaces", "", fmt.Sprintf("%d", ev),
				fmt.Sprintf("edge guarantees.precision.decimalPlaces=%d declared for undeclared producer guarantee", ev))
		case out.PrecisionDecimalPlaces == nil:
			out.PrecisionDecimalPlaces = &ev
		case isProducerGuarantee && *out.PrecisionDecimalPlaces != ev:
			emit(SeverityCriticalBreak, "precision_decimalPlaces", fmt.Sprintf("%d", *out.PrecisionDecimalPlaces), fmt.Sprintf("%d", ev),
				fmt.Sprintf("edge guarantees.precision.decimalPlaces=%d contradicts producer %d (incompatible)", ev, *out.PrecisionDecimalPlaces))
		case !isProducerGuarantee && ev < *out.PrecisionDecimalPlaces:
			emit(SeverityCriticalBreak, "precision_decimalPlaces", fmt.Sprintf("%d", *out.PrecisionDecimalPlaces), fmt.Sprintf("%d", ev),
				fmt.Sprintf("edge %s.precision.decimalPlaces=%d weakens consumer expectation %d (incompatible)", role, ev, *out.PrecisionDecimalPlaces))
		case !isProducerGuarantee && ev > *out.PrecisionDecimalPlaces:
			out.PrecisionDecimalPlaces = &ev
		}
	}
	if edgeContract.FreshnessWatermarkMs != nil {
		ev := *edgeContract.FreshnessWatermarkMs
		switch {
		case isProducerGuarantee && out.FreshnessWatermarkMs == nil:
			emit(SeverityWarningAssumption, "freshness_watermarkLagMs", "", fmt.Sprintf("%d", ev),
				fmt.Sprintf("edge guarantees.freshness.watermarkLagMs=%d declared for undeclared producer guarantee", ev))
		case out.FreshnessWatermarkMs == nil:
			out.FreshnessWatermarkMs = &ev
		case isProducerGuarantee && *out.FreshnessWatermarkMs != ev:
			emit(SeverityCriticalBreak, "freshness_watermarkLagMs", fmt.Sprintf("%d", *out.FreshnessWatermarkMs), fmt.Sprintf("%d", ev),
				fmt.Sprintf("edge guarantees.freshness.watermarkLagMs=%d contradicts producer %d (incompatible)", ev, *out.FreshnessWatermarkMs))
		case !isProducerGuarantee && ev > *out.FreshnessWatermarkMs:
			emit(SeverityCriticalBreak, "freshness_watermarkLagMs", fmt.Sprintf("%d", *out.FreshnessWatermarkMs), fmt.Sprintf("%d", ev),
				fmt.Sprintf("edge %s.freshness.watermarkLagMs=%d relaxes consumer expectation %d (incompatible)", role, ev, *out.FreshnessWatermarkMs))
		case !isProducerGuarantee && ev < *out.FreshnessWatermarkMs:
			out.FreshnessWatermarkMs = &ev
		}
	}
	if edgeContract.OrderingMonotonic != nil {
		ev := *edgeContract.OrderingMonotonic
		switch {
		case isProducerGuarantee && out.OrderingMonotonic == nil:
			emit(SeverityWarningAssumption, "ordering_monotonic", "", fmt.Sprintf("%v", ev),
				fmt.Sprintf("edge guarantees.ordering.monotonic=%v declared for undeclared producer guarantee", ev))
		case out.OrderingMonotonic == nil:
			out.OrderingMonotonic = &ev
		case *out.OrderingMonotonic != ev && (isProducerGuarantee || (*out.OrderingMonotonic && !ev)):
			emit(SeverityCriticalBreak, "ordering_monotonic", fmt.Sprintf("%v", *out.OrderingMonotonic), fmt.Sprintf("%v", ev),
				fmt.Sprintf("edge %s.ordering.monotonic=%v conflicts with port %v (incompatible)", role, ev, *out.OrderingMonotonic))
		case !isProducerGuarantee && !*out.OrderingMonotonic && ev:
			out.OrderingMonotonic = &ev
		}
	}
	if edgeContract.ErrorIdempotent != nil {
		ev := *edgeContract.ErrorIdempotent
		switch {
		case isProducerGuarantee && out.ErrorIdempotent == nil:
			emit(SeverityWarningAssumption, "errorSemantics_idempotent", "", fmt.Sprintf("%v", ev),
				fmt.Sprintf("edge guarantees.errorSemantics.idempotent=%v declared for undeclared producer guarantee", ev))
		case out.ErrorIdempotent == nil:
			out.ErrorIdempotent = &ev
		case *out.ErrorIdempotent != ev && (isProducerGuarantee || (*out.ErrorIdempotent && !ev)):
			emit(SeverityCriticalBreak, "errorSemantics_idempotent", fmt.Sprintf("%v", *out.ErrorIdempotent), fmt.Sprintf("%v", ev),
				fmt.Sprintf("edge %s.errorSemantics.idempotent=%v conflicts with port %v (incompatible)", role, ev, *out.ErrorIdempotent))
		case !isProducerGuarantee && !*out.ErrorIdempotent && ev:
			out.ErrorIdempotent = &ev
		}
	}
	if len(edgeContract.OrderingPartitionKey) > 0 {
		switch {
		case isProducerGuarantee && len(out.OrderingPartitionKey) == 0:
			emit(SeverityWarningAssumption, "ordering_partitionKey", "", strings.Join(edgeContract.OrderingPartitionKey, ","),
				fmt.Sprintf("edge guarantees.ordering.partitionKey=%v declared for undeclared producer guarantee", edgeContract.OrderingPartitionKey))
		case len(out.OrderingPartitionKey) == 0:
			out.OrderingPartitionKey = append([]string(nil), edgeContract.OrderingPartitionKey...)
		case !slices.Equal(out.OrderingPartitionKey, edgeContract.OrderingPartitionKey):
			emit(SeverityCriticalBreak, "ordering_partitionKey", strings.Join(out.OrderingPartitionKey, ","), strings.Join(edgeContract.OrderingPartitionKey, ","),
				fmt.Sprintf("edge %s.ordering.partitionKey=%v conflicts with port %v (incompatible)", role, edgeContract.OrderingPartitionKey, out.OrderingPartitionKey))
		}
	}
	for k, v := range edgeContract.Defaults {
		if isProducerGuarantee {
			if existing, exists := out.Defaults[k]; !exists {
				emit(SeverityWarningAssumption, "defaults."+k, "", v,
					fmt.Sprintf("edge guarantees.defaults.%s=%q declared for undeclared producer default", k, v))
			} else if existing != v {
				emit(SeverityCriticalBreak, "defaults."+k, existing, v,
					fmt.Sprintf("edge guarantees.defaults.%s=%q contradicts producer %q (incompatible)", k, v, existing))
			}
			continue
		}
		if out.Defaults == nil {
			out.Defaults = map[string]string{}
		}
		if existing, exists := out.Defaults[k]; !exists {
			out.Defaults[k] = v
		} else if existing != v {
			emit(SeverityCriticalBreak, "defaults."+k, existing, v,
				fmt.Sprintf("edge %s.defaults.%s=%q contradicts consumer expectation %q (incompatible)", role, k, v, existing))
		}
	}
	for fn, fc := range edgeContract.Fields {
		if isProducerGuarantee {
			existing, exists := out.Fields[fn]
			if !exists {
				emit(SeverityWarningAssumption, "fields."+fn, "", fn,
					fmt.Sprintf("edge guarantees.fields.%s declared for undeclared producer field contract", fn))
				continue
			}
			checkFieldEdgeDiff := func(sub, pval, eval string) {
				if eval == "" {
					return
				}
				if pval == "" {
					emit(SeverityWarningAssumption, "fields."+fn+"."+sub, "", eval,
						fmt.Sprintf("edge guarantees.fields.%s.%s=%q declared for undeclared producer field contract", fn, sub, eval))
				} else if canonicalValue(sub, pval) != canonicalValue(sub, eval) {
					emit(SeverityCriticalBreak, "fields."+fn+"."+sub, pval, eval,
						fmt.Sprintf("edge guarantees.fields.%s.%s=%q contradicts producer %q (incompatible)", fn, sub, eval, pval))
				}
			}
			checkFieldEdgeDiff("units", existing.Units, fc.Units)
			checkFieldEdgeDiff("rounding", existing.Rounding, fc.Rounding)
			checkFieldEdgeDiff("zero_value_handling", existing.ZeroValueHandling, fc.ZeroValueHandling)
			continue
		}
		if out.Fields == nil {
			out.Fields = map[string]FieldContract{}
		}
		if existing, exists := out.Fields[fn]; !exists {
			out.Fields[fn] = cloneFieldContract(fc)
		} else {
			if existing.Units == "" {
				existing.Units = fc.Units
			} else if fc.Units != "" && canonicalValue("units", existing.Units) != canonicalValue("units", fc.Units) {
				emit(SeverityCriticalBreak, "fields."+fn+".units", existing.Units, fc.Units,
					fmt.Sprintf("edge %s.fields.%s.units=%q conflicts with port %q (incompatible)", role, fn, fc.Units, existing.Units))
			}
			if existing.Rounding == "" {
				existing.Rounding = fc.Rounding
			} else if fc.Rounding != "" && canonicalValue("rounding", existing.Rounding) != canonicalValue("rounding", fc.Rounding) && !isStrongerOrEqual("rounding", fc.Rounding, existing.Rounding) {
				emit(SeverityCriticalBreak, "fields."+fn+".rounding", existing.Rounding, fc.Rounding,
					fmt.Sprintf("edge %s.fields.%s.rounding=%q weakens port %q (incompatible)", role, fn, fc.Rounding, existing.Rounding))
			}
			if existing.ZeroValueHandling == "" {
				existing.ZeroValueHandling = fc.ZeroValueHandling
			} else if fc.ZeroValueHandling != "" && canonicalValue("zero_value_handling", existing.ZeroValueHandling) != canonicalValue("zero_value_handling", fc.ZeroValueHandling) {
				emit(SeverityCriticalBreak, "fields."+fn+".zero_value_handling", existing.ZeroValueHandling, fc.ZeroValueHandling,
					fmt.Sprintf("edge %s.fields.%s zero_value_handling=%q conflicts with port %q (incompatible)", role, fn, fc.ZeroValueHandling, existing.ZeroValueHandling))
			}
			out.Fields[fn] = existing
		}
	}
	for _, inv := range edgeContract.BusinessInvariants {
		key := invariantKey(inv)
		if key == "" {
			continue
		}
		if isProducerGuarantee {
			if !hasBusinessInvariant(out.BusinessInvariants, key) {
				emit(SeverityWarningAssumption, "businessInvariants", "", key,
					fmt.Sprintf("edge guarantees.businessInvariants %q declared for undeclared producer invariant", key))
			}
			continue
		}
		if !hasBusinessInvariant(out.BusinessInvariants, key) {
			out.BusinessInvariants = append(out.BusinessInvariants, inv)
		}
	}
	if !isProducerGuarantee {
		out.Assumptions = append(out.Assumptions, edgeContract.Assumptions...)
	}
	for _, uk := range edgeContract.UnknownKeys {
		out.UnknownKeys = appendUniqueRef(out.UnknownKeys, uk)
	}
	return out, findings
}

func compareDroppedPortMeanings(nodeID, portName, dir string, bp, pp FlowPort, bc, pc SemanticContract, sev Severity, breaking bool, diff *FlowDiffReport) {
	basePort := canonicalizeMeaningList(bp.PortMeanings)
	propPort := canonicalizeMeaningList(pp.PortMeanings)
	if dropped := missingRefs(basePort, propPort); len(dropped) > 0 {
		if breaking {
			diff.HasBreakingDiff = true
		}
		diff.RequiresHumanApproval = true
		diff.Findings = append(diff.Findings, ProposedChangeFinding{
			Kind: ChangeMeaningDrift, Severity: sev, Node: nodeID, Port: portName,
			Dimension: "semantic", BaselineValue: strings.Join(basePort, ","), ProposedValue: strings.Join(propPort, ","),
			Provenance: ProvenanceProposed,
			Message:    fmt.Sprintf("%s.%s.%s dropped port semantic meanings %v (requires human approval)", nodeID, dir, portName, dropped),
		})
	}
	baseFields := collectFieldMeaningsMap(bp, bc)
	propFields := collectFieldMeaningsMap(pp, pc)
	fieldNames := make([]string, 0, len(baseFields))
	for fn := range baseFields {
		fieldNames = append(fieldNames, fn)
	}
	sort.Strings(fieldNames)
	for _, fn := range fieldNames {
		if dropped := missingRefs(baseFields[fn], propFields[fn]); len(dropped) > 0 {
			if breaking {
				diff.HasBreakingDiff = true
			}
			diff.RequiresHumanApproval = true
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind: ChangeMeaningDrift, Severity: sev, Node: nodeID, Port: portName,
				Dimension: "semantic", Field: fn, BaselineValue: strings.Join(baseFields[fn], ","), ProposedValue: strings.Join(propFields[fn], ","),
				Provenance: ProvenanceProposed,
				Message:    fmt.Sprintf("%s.%s.%s field %q dropped semantic meanings %v (requires human approval)", nodeID, dir, portName, fn, dropped),
			})
		}
	}
}

func addWeakenedExpectationFinding(nodeID, portName, dim, field, bval, pval string, diff *FlowDiffReport) {
	diff.HasBreakingDiff = true
	diff.RequiresHumanApproval = true
	diff.Findings = append(diff.Findings, ProposedChangeFinding{
		Kind:          ChangeExpectationWeakened,
		Severity:      SeverityCriticalBreak,
		Node:          nodeID,
		Port:          portName,
		Dimension:     dim,
		Field:         field,
		BaselineValue: bval,
		ProposedValue: pval,
		Provenance:    ProvenanceProposed,
		Message:       fmt.Sprintf("%s.inputs.%s weakened or removed expectation %s (%q -> %q; requires human approval)", nodeID, portName, dim, bval, pval),
	})
}

func compareConsumerExpectationDiffs(nodeID, portName string, bp, pp FlowPort, be, pe SemanticContract, diff *FlowDiffReport) {
	dims := []string{
		"cardinality", "completeness", "zero_value_handling", "ordering",
		"units", "rounding", "timing", "freshness", "uniqueness", "error_semantics", "interpretation",
	}
	for _, dim := range dims {
		bval := contractDimValue(be, dim)
		pval := contractDimValue(pe, dim)
		if bval == "" {
			continue
		}
		if pval == "" || !isStrongerOrEqual(dim, pval, bval) {
			addWeakenedExpectationFinding(nodeID, portName, dim, "", bval, pval, diff)
		}
	}

	if be.OrderingScope != "" && !strings.EqualFold(be.OrderingScope, "unordered") {
		if pe.OrderingScope == "" || orderingScopeRank(pe.OrderingScope) < orderingScopeRank(be.OrderingScope) {
			addWeakenedExpectationFinding(nodeID, portName, "ordering_scope", "", be.OrderingScope, pe.OrderingScope, diff)
		}
	}
	if be.UniquenessScope != "" {
		if pe.UniquenessScope == "" || uniquenessScopeRank(pe.UniquenessScope) < uniquenessScopeRank(be.UniquenessScope) {
			addWeakenedExpectationFinding(nodeID, portName, "uniqueness_scope", "", be.UniquenessScope, pe.UniquenessScope, diff)
		}
	}
	if be.UnitsScaleFactor != nil {
		bval := fmt.Sprintf("scaleFactor=%g", *be.UnitsScaleFactor)
		if pe.UnitsScaleFactor == nil {
			addWeakenedExpectationFinding(nodeID, portName, "units", "", bval, "", diff)
		} else if *pe.UnitsScaleFactor != *be.UnitsScaleFactor {
			addWeakenedExpectationFinding(nodeID, portName, "units", "", bval, fmt.Sprintf("scaleFactor=%g", *pe.UnitsScaleFactor), diff)
		}
	}
	if be.UnitsCurrencyField != "" && !strings.EqualFold(be.UnitsCurrencyField, pe.UnitsCurrencyField) {
		addWeakenedExpectationFinding(nodeID, portName, "units", "", be.UnitsCurrencyField, pe.UnitsCurrencyField, diff)
	}
	if be.PrecisionDecimalPlaces != nil {
		bval := fmt.Sprintf("decimalPlaces=%d", *be.PrecisionDecimalPlaces)
		if pe.PrecisionDecimalPlaces == nil {
			addWeakenedExpectationFinding(nodeID, portName, "precision", "", bval, "", diff)
		} else if *pe.PrecisionDecimalPlaces < *be.PrecisionDecimalPlaces {
			addWeakenedExpectationFinding(nodeID, portName, "precision", "", bval, fmt.Sprintf("decimalPlaces=%d", *pe.PrecisionDecimalPlaces), diff)
		}
	}
	if be.OperationalClassification != "" {
		if pe.OperationalClassification == "" || classificationRank(pe.OperationalClassification) > classificationRank(be.OperationalClassification) {
			addWeakenedExpectationFinding(nodeID, portName, "operational_constraints", "", be.OperationalClassification, pe.OperationalClassification, diff)
		}
	}
	if be.FreshnessWatermarkMs != nil {
		bval := fmt.Sprintf("watermarkLagMs=%d", *be.FreshnessWatermarkMs)
		if pe.FreshnessWatermarkMs == nil {
			addWeakenedExpectationFinding(nodeID, portName, "freshness", "", bval, "", diff)
		} else if *pe.FreshnessWatermarkMs > *be.FreshnessWatermarkMs {
			addWeakenedExpectationFinding(nodeID, portName, "freshness", "", bval, fmt.Sprintf("watermarkLagMs=%d", *pe.FreshnessWatermarkMs), diff)
		}
	}
	if len(be.OrderingPartitionKey) > 0 && !slices.Equal(be.OrderingPartitionKey, pe.OrderingPartitionKey) {
		addWeakenedExpectationFinding(nodeID, portName, "ordering", "", strings.Join(be.OrderingPartitionKey, ","), strings.Join(pe.OrderingPartitionKey, ","), diff)
	}
	if be.OrderingMonotonic != nil && *be.OrderingMonotonic && (pe.OrderingMonotonic == nil || !*pe.OrderingMonotonic) {
		pval := ""
		if pe.OrderingMonotonic != nil {
			pval = fmt.Sprintf("%v", *pe.OrderingMonotonic)
		}
		addWeakenedExpectationFinding(nodeID, portName, "ordering", "", "monotonic=true", pval, diff)
	}
	if be.ErrorIdempotent != nil && *be.ErrorIdempotent && (pe.ErrorIdempotent == nil || !*pe.ErrorIdempotent) {
		pval := ""
		if pe.ErrorIdempotent != nil {
			pval = fmt.Sprintf("%v", *pe.ErrorIdempotent)
		}
		addWeakenedExpectationFinding(nodeID, portName, "error_semantics", "", "idempotent=true", pval, diff)
	}

	fieldNames := make([]string, 0, len(be.Fields))
	for fn := range be.Fields {
		fieldNames = append(fieldNames, fn)
	}
	sort.Strings(fieldNames)
	for _, fn := range fieldNames {
		bf := be.Fields[fn]
		pf := pe.Fields[fn]
		fdims := []struct{ dim, bv, pv string }{
			{"units", bf.Units, pf.Units},
			{"rounding", bf.Rounding, pf.Rounding},
			{"zero_value_handling", bf.ZeroValueHandling, pf.ZeroValueHandling},
			{"ordering", bf.Ordering, pf.Ordering},
			{"completeness", bf.Completeness, pf.Completeness},
			{"timing", bf.Timing, pf.Timing},
			{"defaults", bf.Default, pf.Default},
		}
		for _, fd := range fdims {
			if fd.bv == "" {
				continue
			}
			if fd.pv == "" || !isStrongerOrEqual(fd.dim, fd.pv, fd.bv) {
				addWeakenedExpectationFinding(nodeID, portName, fd.dim, fn, fd.bv, fd.pv, diff)
			}
		}
		if bf.ScaleFactor != nil {
			bv := fmt.Sprintf("scaleFactor=%g", *bf.ScaleFactor)
			if pf.ScaleFactor == nil || *pf.ScaleFactor != *bf.ScaleFactor {
				pv := ""
				if pf.ScaleFactor != nil {
					pv = fmt.Sprintf("scaleFactor=%g", *pf.ScaleFactor)
				}
				addWeakenedExpectationFinding(nodeID, portName, "units", fn, bv, pv, diff)
			}
		}
		if bf.CurrencyField != "" && !strings.EqualFold(bf.CurrencyField, pf.CurrencyField) {
			addWeakenedExpectationFinding(nodeID, portName, "units", fn, bf.CurrencyField, pf.CurrencyField, diff)
		}
		if bf.DecimalPlaces != nil {
			bv := fmt.Sprintf("decimalPlaces=%d", *bf.DecimalPlaces)
			if pf.DecimalPlaces == nil || *pf.DecimalPlaces < *bf.DecimalPlaces {
				pv := ""
				if pf.DecimalPlaces != nil {
					pv = fmt.Sprintf("decimalPlaces=%d", *pf.DecimalPlaces)
				}
				addWeakenedExpectationFinding(nodeID, portName, "precision", fn, bv, pv, diff)
			}
		}
		if bf.Nullable != nil && !*bf.Nullable && (pf.Nullable == nil || *pf.Nullable) {
			pv := ""
			if pf.Nullable != nil {
				pv = fmt.Sprintf("nullable=%v", *pf.Nullable)
			}
			addWeakenedExpectationFinding(nodeID, portName, "nullable", fn, "nullable=false", pv, diff)
		}
	}

	compareDroppedPortMeanings(nodeID, portName, "inputs", bp, pp, be, pe, SeverityCriticalBreak, true, diff)

	for _, bi := range be.BusinessInvariants {
		key := invariantKey(bi)
		if key == "" {
			continue
		}
		if !hasBusinessInvariant(pe.BusinessInvariants, key) {
			diff.RequiresHumanApproval = true
			diff.Findings = append(diff.Findings, ProposedChangeFinding{
				Kind:          ChangeInvariantDropped,
				Severity:      SeverityWarningAssumption,
				Node:          nodeID,
				Port:          portName,
				Dimension:     "business_invariants",
				BaselineValue: key,
				Provenance:    ProvenanceProposed,
				Message:       fmt.Sprintf("%s.inputs.%s dropped business invariant %q (requires human approval)", nodeID, portName, key),
			})
		}
	}
}

func missingRefs(base, proposed []string) []string {
	propSet := make(map[string]struct{}, len(proposed))
	for _, p := range proposed {
		propSet[p] = struct{}{}
	}
	var dropped []string
	for _, b := range base {
		if _, ok := propSet[b]; !ok {
			dropped = append(dropped, b)
		}
	}
	return dropped
}

func appendUniqueStrings(vals []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(vals))
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func orderingScopeRank(scope string) int {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "global":
		return 4
	case "partition", "per_partition", "per-partition", "per_key", "per-key":
		return 3
	case "per-producer", "per_producer":
		return 2
	case "window", "per_window", "per-window":
		return 1
	case "unordered", "none":
		return 0
	default:
		return -1
	}
}

func uniquenessScopeRank(scope string) int {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "global":
		return 4
	case "stream":
		return 3
	case "partition", "per_partition", "per-partition":
		return 2
	case "window", "per_window", "per-window", "batch":
		return 1
	default:
		return -1
	}
}

func classificationRank(cls string) int {
	switch strings.ToLower(strings.TrimSpace(cls)) {
	case "regulated":
		return 4
	case "pii", "restricted":
		return 3
	case "confidential":
		return 2
	case "internal":
		return 1
	case "public":
		return 0
	default:
		return 1
	}
}

func invariantKey(inv BusinessInvariantRef) string {
	return firstNonEmpty(inv.Ref, inv.ID, inv.SpecRef, inv.Statement)
}

func hasBusinessInvariant(list []BusinessInvariantRef, key string) bool {
	for _, item := range list {
		if invariantKey(item) == key {
			return true
		}
	}
	return false
}
