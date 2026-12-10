package extract

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/openflange"
	"github.com/specscore/specscore-cli/pkg/sourceref"
)

const openFlangeProvenance = "openflange"

// extractOpenFlange parses an OPENFLANGE.md manifest, pipeline.yaml, or
// descriptive flow.yaml and emits deterministic OpenFlange nodes, edges, and
// unresolved semantic/spec references.
func (e *extractor) extractOpenFlange(content []byte) {
	doc, err := openflange.ParseFile(e.filePath, content)
	if err != nil {
		e.errors = append(e.errors, model.ExtractionError{
			Message:  err.Error(),
			FilePath: e.filePath,
			Severity: "warning",
			Code:     "openflange_parse_error",
		})
		return
	}

	now := time.Now().UnixMilli()
	fileID := model.FileNodeID(e.filePath)

	if doc.Kind == openflange.DocKindPipe && doc.Pipe != nil {
		e.extractOpenFlangePipeManifest(fileID, doc, now)
		return
	}
	if doc.Flow != nil {
		e.extractOpenFlangeFlow(fileID, doc, doc.Flow, now)
	}
}

func (e *extractor) extractOpenFlangePipeManifest(fileID string, doc *openflange.Document, now int64) {
	p := doc.Pipe
	pipeID := model.GenerateNodeID(e.filePath, model.KindFlowPipe, p.ID, max(1, p.Line))
	meta := map[string]any{
		"spec":            p.Spec,
		"version":         p.Version,
		"scope":           p.Scope,
		"cardinality":     p.Cardinality,
		"deterministic":   p.Deterministic,
		"provenance":      doc.Provenance,
		"attributionLink": doc.HasAttributionLink,
	}
	if len(doc.Flow.MeaningRefs) > 0 {
		meta["meaningRefs"] = doc.Flow.MeaningRefs
	}
	if len(doc.Flow.SpecRefs) > 0 {
		meta["specRefs"] = doc.Flow.SpecRefs
	}
	if len(p.Implementation) > 0 {
		meta["implementation"] = p.Implementation
	}
	if len(p.Pins) > 0 {
		meta["pins"] = p.Pins
	}
	if len(p.Meanings.Pins) > 0 {
		meta["meaningPins"] = p.Meanings.Pins
	}
	if len(p.Specs.Pins) > 0 {
		meta["specPins"] = p.Specs.Pins
	}
	if p.Verification != nil {
		meta["verification"] = p.Verification
	}
	if p.ChangePropagation != nil {
		meta["changePropagation"] = p.ChangePropagation
	}

	sig := p.Spec
	if p.Version != "" {
		sig += " (" + p.Version + ")"
	}
	e.nodes = append(e.nodes, model.Node{
		ID:            pipeID,
		Kind:          model.KindFlowPipe,
		Name:          p.ID,
		QualifiedName: p.ID,
		FilePath:      e.filePath,
		Language:      e.lang,
		StartLine:     max(1, p.Line),
		EndLine:       max(1, p.Line),
		Docstring:     p.Description,
		Signature:     sig,
		Metadata:      meta,
		UpdatedAt:     now,
	})
	e.edges = append(e.edges, model.Edge{
		Source:     fileID,
		Target:     pipeID,
		Kind:       model.EdgeContains,
		Line:       max(1, p.Line),
		Provenance: openFlangeProvenance,
	})

	e.emitSemanticRefs(pipeID, max(1, p.Line), doc.Flow.MeaningRefs, doc.Flow.SpecRefs)
	e.emitContractNode(pipeID, p.ID, "pipe", max(1, p.Line), doc.Provenance, p.Guarantees, p.Expectations, now)
	e.emitPorts(pipeID, p.ID, p.Inputs, "input", doc.Provenance, now)
	e.emitPorts(pipeID, p.ID, p.Outputs, "output", doc.Provenance, now)
}

func (e *extractor) extractOpenFlangeFlow(fileID string, doc *openflange.Document, flow *openflange.FlowDocument, now int64) {
	flowID := model.GenerateNodeID(e.filePath, model.KindFlow, flow.ID, max(1, flow.Line))
	compat := openflange.AnalyzeFlowCompatibility(flow)

	flowMeta := map[string]any{
		"spec":                  flow.Spec,
		"version":               flow.Version,
		"provenance":            flow.Provenance,
		"edgesAnalyzed":         compat.EdgesAnalyzed,
		"compatible":            compat.Compatible,
		"criticalBreaks":        compat.CriticalBreaks,
		"undeclaredAssumptions": compat.UndeclaredAssumptions,
	}
	if len(flow.MeaningRefs) > 0 {
		flowMeta["meaningRefs"] = flow.MeaningRefs
	}
	if len(flow.SpecRefs) > 0 {
		flowMeta["specRefs"] = flow.SpecRefs
	}
	if len(flow.ModelSpecRefs) > 0 {
		flowMeta["modelSpecRefs"] = flow.ModelSpecRefs
	}
	if len(flow.Pins) > 0 {
		flowMeta["pins"] = flow.Pins
	}
	if len(flow.Meanings.Pins) > 0 {
		flowMeta["meaningPins"] = flow.Meanings.Pins
	}
	if len(flow.Specs.Pins) > 0 {
		flowMeta["specPins"] = flow.Specs.Pins
	}
	if flow.Baseline != nil {
		flowMeta["baseline"] = flow.Baseline
	}
	if flow.Verification != nil {
		flowMeta["verification"] = flow.Verification
	}
	if flow.ChangePropagation != nil {
		flowMeta["changePropagation"] = flow.ChangePropagation
	}
	var flowEdgeIDs []string
	for _, fe := range flow.ResolvedEdges {
		if fe.ID != "" && !slices.Contains(flowEdgeIDs, fe.ID) {
			flowEdgeIDs = append(flowEdgeIDs, fe.ID)
		}
	}
	if len(flowEdgeIDs) > 0 {
		sort.Strings(flowEdgeIDs)
		flowMeta["flowEdgeIDs"] = flowEdgeIDs
	}

	e.nodes = append(e.nodes, model.Node{
		ID:            flowID,
		Kind:          model.KindFlow,
		Name:          flow.ID,
		QualifiedName: flow.ID,
		FilePath:      e.filePath,
		Language:      e.lang,
		StartLine:     max(1, flow.Line),
		EndLine:       max(1, flow.Line),
		Docstring:     flow.Description,
		Signature:     flow.Spec,
		Metadata:      flowMeta,
		UpdatedAt:     now,
	})
	e.edges = append(e.edges, model.Edge{
		Source:     fileID,
		Target:     flowID,
		Kind:       model.EdgeContains,
		Line:       max(1, flow.Line),
		Provenance: openFlangeProvenance,
	})
	e.emitSemanticRefs(flowID, max(1, flow.Line), flow.MeaningRefs, flow.SpecRefs)

	// Track port IDs by "<nodeID>.<dir>.<port>" for resolved intra-flow edges.
	portIDs := map[string]string{}
	nodeIDs := make([]string, 0, len(flow.Nodes))
	for id := range flow.Nodes {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)

	for _, nKey := range nodeIDs {
		fn := flow.Nodes[nKey]
		line := max(1, fn.Line)
		qualPipe := flow.ID + "::" + nKey
		pipeNodeID := model.GenerateNodeID(e.filePath, model.KindFlowPipe, qualPipe, line)
		nMeta := map[string]any{
			"pipe":          fn.Pipe,
			"kind":          fn.Kind,
			"scope":         fn.Scope,
			"cardinality":   fn.Cardinality,
			"deterministic": fn.Deterministic,
			"provenance":    fn.Provenance,
		}
		if len(fn.MeaningRefs) > 0 {
			nMeta["meaningRefs"] = fn.MeaningRefs
		}
		if len(fn.SpecRefs) > 0 {
			nMeta["specRefs"] = fn.SpecRefs
		}
		e.nodes = append(e.nodes, model.Node{
			ID:            pipeNodeID,
			Kind:          model.KindFlowPipe,
			Name:          nKey,
			QualifiedName: qualPipe,
			FilePath:      e.filePath,
			Language:      e.lang,
			StartLine:     line,
			EndLine:       line,
			Docstring:     fn.Description,
			Signature:     fn.Pipe,
			Metadata:      nMeta,
			UpdatedAt:     now,
		})
		e.edges = append(e.edges, model.Edge{
			Source:     flowID,
			Target:     pipeNodeID,
			Kind:       model.EdgeContains,
			Line:       line,
			Provenance: openFlangeProvenance,
		})
		if fn.Pipe != "" {
			e.unresolvedRefs = append(e.unresolvedRefs, model.UnresolvedReference{
				FromNodeID:    pipeNodeID,
				ReferenceName: fn.Pipe,
				ReferenceKind: model.EdgeReferences,
				Line:          line,
				FilePath:      e.filePath,
				Language:      e.lang,
				Candidates:    []string{"openflange"},
			})
		}
		e.emitSemanticRefs(pipeNodeID, line, fn.MeaningRefs, fn.SpecRefs)
		e.emitContractNode(pipeNodeID, qualPipe, nKey, line, fn.Provenance, fn.Guarantees, fn.Expectations, now)

		for portName, pid := range e.emitPorts(pipeNodeID, qualPipe, fn.Inputs, "input", fn.Provenance, now) {
			portIDs[nKey+".inputs."+portName] = pid
		}
		for portName, pid := range e.emitPorts(pipeNodeID, qualPipe, fn.Outputs, "output", fn.Provenance, now) {
			portIDs[nKey+".outputs."+portName] = pid
		}
	}

	// Ensure any port referenced in ResolvedEdges exists as a KindFlowPort node
	// (e.g. pipeline.yaml referencing lowercase.outputs.text without repeating outputs).
	ensurePort := func(nodeID, dir, portName string, line int) string {
		key := nodeID + "." + dir + "." + portName
		if id, ok := portIDs[key]; ok {
			return id
		}
		fn, ok := flow.Nodes[nodeID]
		if !ok {
			return ""
		}
		qualPipe := flow.ID + "::" + nodeID
		pipeNodeID := model.GenerateNodeID(e.filePath, model.KindFlowPipe, qualPipe, max(1, fn.Line))
		qualPort := qualPipe + "." + dir + "." + portName
		pid := model.GenerateNodeID(e.filePath, model.KindFlowPort, qualPort, max(1, line))
		e.nodes = append(e.nodes, model.Node{
			ID:            pid,
			Kind:          model.KindFlowPort,
			Name:          portName,
			QualifiedName: qualPort,
			FilePath:      e.filePath,
			Language:      e.lang,
			StartLine:     max(1, line),
			EndLine:       max(1, line),
			Signature:     strings.TrimSuffix(dir, "s") + " inferred",
			Metadata: map[string]any{
				"direction":  strings.TrimSuffix(dir, "s"),
				"inferred":   true,
				"provenance": fn.Provenance,
			},
			UpdatedAt: now,
		})
		e.edges = append(e.edges, model.Edge{
			Source:     pipeNodeID,
			Target:     pid,
			Kind:       model.EdgeContains,
			Line:       max(1, line),
			Provenance: openFlangeProvenance,
		})
		edgeKind := model.EdgeProduces
		if dir == "inputs" {
			edgeKind = model.EdgeConsumes
		}
		e.edges = append(e.edges, model.Edge{
			Source:     pipeNodeID,
			Target:     pid,
			Kind:       edgeKind,
			Line:       max(1, line),
			Provenance: openFlangeProvenance,
		})
		portIDs[key] = pid
		return pid
	}

	for _, fe := range flow.ResolvedEdges {
		srcID := ensurePort(fe.FromNode, "outputs", fe.FromPort, fe.Line)
		dstID := ensurePort(fe.ToNode, "inputs", fe.ToPort, fe.Line)
		if srcID != "" && dstID != "" {
			e.edges = append(e.edges, model.Edge{
				Source:     srcID,
				Target:     dstID,
				Kind:       model.EdgeFlowsTo,
				Line:       max(1, fe.Line),
				Provenance: openFlangeProvenance,
				Metadata: map[string]any{
					"flowProvenance": fe.Provenance,
					"from":           fe.FromNode + "." + fe.FromPort,
					"to":             fe.ToNode + "." + fe.ToPort,
				},
			})
			continue
		}
		if srcID != "" {
			e.unresolvedRefs = append(e.unresolvedRefs, model.UnresolvedReference{
				FromNodeID:    srcID,
				ReferenceName: fe.ToNode + "." + fe.ToPort,
				ReferenceKind: model.EdgeFlowsTo,
				Line:          max(1, fe.Line),
				FilePath:      e.filePath,
				Language:      e.lang,
				Candidates:    []string{"openflange"},
			})
		}
	}
}

func (e *extractor) emitPorts(ownerID, ownerQual string, ports map[string]openflange.FlowPort, dir, defaultProv string, now int64) map[string]string {
	ids := make(map[string]string, len(ports))
	if len(ports) == 0 {
		return ids
	}
	names := make([]string, 0, len(ports))
	for name := range ports {
		names = append(names, name)
	}
	sort.Strings(names)

	dirPlural := dir + "s"
	for _, name := range names {
		p := ports[name]
		line := max(1, p.Line)
		qualPort := ownerQual + "." + dirPlural + "." + name
		portID := model.GenerateNodeID(e.filePath, model.KindFlowPort, qualPort, line)
		ids[name] = portID

		prov := p.Provenance
		if prov == "" {
			prov = defaultProv
		}
		meta := map[string]any{
			"direction":  dir,
			"kind":       p.Kind,
			"variadic":   p.Variadic,
			"provenance": prov,
		}
		if p.Required != nil {
			meta["required"] = *p.Required
		}
		if len(p.From) > 0 {
			meta["from"] = []string(p.From)
		}
		if len(p.Schema) > 0 {
			meta["schema"] = p.Schema
		}
		if len(p.MeaningRefs) > 0 {
			meta["meaningRefs"] = p.MeaningRefs
		}
		if len(p.SpecRefs) > 0 {
			meta["specRefs"] = p.SpecRefs
		}
		if p.ID != "" {
			meta["portID"] = p.ID
		}
		if p.SchemaRef != "" {
			meta["schemaRef"] = p.SchemaRef
		}
		if len(p.ModelSpecRefs) > 0 {
			meta["modelSpecRefs"] = p.ModelSpecRefs
		}
		if p.ChangePropagation != nil {
			meta["changePropagation"] = p.ChangePropagation
		}

		sig := dir
		if p.Kind != "" {
			sig += " " + p.Kind
		}
		e.nodes = append(e.nodes, model.Node{
			ID:            portID,
			Kind:          model.KindFlowPort,
			Name:          name,
			QualifiedName: qualPort,
			FilePath:      e.filePath,
			Language:      e.lang,
			StartLine:     line,
			EndLine:       line,
			Docstring:     p.Description,
			Signature:     sig,
			Metadata:      meta,
			UpdatedAt:     now,
		})
		e.edges = append(e.edges, model.Edge{
			Source:     ownerID,
			Target:     portID,
			Kind:       model.EdgeContains,
			Line:       line,
			Provenance: openFlangeProvenance,
		})
		relKind := model.EdgeProduces
		if dir == "input" {
			relKind = model.EdgeConsumes
		}
		e.edges = append(e.edges, model.Edge{
			Source:     ownerID,
			Target:     portID,
			Kind:       relKind,
			Line:       line,
			Provenance: openFlangeProvenance,
		})

		e.emitSemanticRefs(portID, line, p.MeaningRefs, p.SpecRefs)
		e.emitContractNode(portID, qualPort, name, line, prov, p.Guarantees, p.Expectations, now)
	}
	return ids
}

func collectContractClauseIDs(c openflange.SemanticContract) []string {
	var ids []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(ids, s) {
			ids = append(ids, s)
		}
	}
	add(c.ID)
	var dimKeys []string
	for k := range c.DimensionIDs {
		dimKeys = append(dimKeys, k)
	}
	sort.Strings(dimKeys)
	for _, k := range dimKeys {
		add(c.DimensionIDs[k])
	}
	for _, bi := range c.BusinessInvariants {
		add(bi.ID)
	}
	return ids
}

func (e *extractor) emitContractNode(ownerID, ownerQual, label string, line int, prov string, guarantees, expectations openflange.SemanticContract, now int64) {
	if guarantees.HasData() {
		qual := ownerQual + "::guarantees"
		cid := model.GenerateNodeID(e.filePath, model.KindFlowContract, qual, line)
		meta := map[string]any{
			"role":       "guarantees",
			"provenance": prov,
			"contract":   guarantees,
		}
		if guarantees.ID != "" {
			meta["contractID"] = guarantees.ID
		}
		if clauseIDs := collectContractClauseIDs(guarantees); len(clauseIDs) > 0 {
			meta["clauseIDs"] = clauseIDs
		}
		e.nodes = append(e.nodes, model.Node{
			ID:            cid,
			Kind:          model.KindFlowContract,
			Name:          label + ":guarantees",
			QualifiedName: qual,
			FilePath:      e.filePath,
			Language:      e.lang,
			StartLine:     line,
			EndLine:       line,
			Signature:     "guarantees",
			Metadata:      meta,
			UpdatedAt:     now,
		})
		e.edges = append(e.edges,
			model.Edge{Source: ownerID, Target: cid, Kind: model.EdgeContains, Line: line, Provenance: openFlangeProvenance},
			model.Edge{Source: ownerID, Target: cid, Kind: model.EdgeGuarantees, Line: line, Provenance: openFlangeProvenance},
		)
	}
	if expectations.HasData() {
		qual := ownerQual + "::expectations"
		cid := model.GenerateNodeID(e.filePath, model.KindFlowContract, qual, line)
		meta := map[string]any{
			"role":       "expectations",
			"provenance": prov,
			"contract":   expectations,
		}
		if expectations.ID != "" {
			meta["contractID"] = expectations.ID
		}
		if clauseIDs := collectContractClauseIDs(expectations); len(clauseIDs) > 0 {
			meta["clauseIDs"] = clauseIDs
		}
		e.nodes = append(e.nodes, model.Node{
			ID:            cid,
			Kind:          model.KindFlowContract,
			Name:          label + ":expectations",
			QualifiedName: qual,
			FilePath:      e.filePath,
			Language:      e.lang,
			StartLine:     line,
			EndLine:       line,
			Signature:     "expectations",
			Metadata:      meta,
			UpdatedAt:     now,
		})
		e.edges = append(e.edges,
			model.Edge{Source: ownerID, Target: cid, Kind: model.EdgeContains, Line: line, Provenance: openFlangeProvenance},
			model.Edge{Source: ownerID, Target: cid, Kind: model.EdgeExpects, Line: line, Provenance: openFlangeProvenance},
		)
	}
}

func (e *extractor) emitSemanticRefs(fromNodeID string, line int, meaningRefs, specRefs []string) {
	for _, ref := range meaningRefs {
		e.unresolvedRefs = append(e.unresolvedRefs, model.UnresolvedReference{
			FromNodeID:    fromNodeID,
			ReferenceName: ref,
			ReferenceKind: model.EdgeReferencesMeaning,
			Line:          line,
			FilePath:      e.filePath,
			Language:      e.lang,
			Candidates:    []string{"openflange"},
		})
	}
	for _, ref := range specRefs {
		e.unresolvedRefs = append(e.unresolvedRefs, model.UnresolvedReference{
			FromNodeID:    fromNodeID,
			ReferenceName: ref,
			ReferenceKind: model.EdgeReferencesSpec,
			Line:          line,
			FilePath:      e.filePath,
			Language:      e.lang,
			Candidates:    []string{"openflange"},
		})
	}
}

var (
	openFlangeDirectiveRe = regexp.MustCompile(`\bopenflange:(produces|consumes|transforms|implements)\s+([^\s,;)"'` + "`" + `]+)`)
)

func shouldScanOpenFlangeDirectives(lang model.Language) bool {
	if lang == model.LangUnknown || lang == model.LangOpenFlange || lang == model.LangSpecsCore ||
		lang == model.LangGoMod || lang == model.LangPackageJSON || lang == model.LangSQLite ||
		IsFileLevelOnly(lang) {
		return false
	}
	return true
}

// OpenFlangeCommentDirective represents a scanned source comment directive.
type OpenFlangeCommentDirective struct {
	Relation string
	Target   string
	EdgeKind model.EdgeKind
	Line     int
	Column   int
}

// ScanOpenFlangeDirectives extracts openflange:(produces|consumes|transforms|implements)
// directives found inside source comments.
func ScanOpenFlangeDirectives(content string) []OpenFlangeCommentDirective {
	dirs, _ := ScanOpenFlangeDirectivesWithErrors(content)
	return dirs
}

// ScanOpenFlangeDirectivesWithErrors extracts openflange directives and reports
// validation/parsing errors such as symbolic ?ref=HEAD targets.
func ScanOpenFlangeDirectivesWithErrors(content string) ([]OpenFlangeCommentDirective, []model.ExtractionError) {
	if !strings.Contains(content, "openflange:") {
		return nil, nil
	}
	var out []OpenFlangeCommentDirective
	var errs []model.ExtractionError
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	inBlock := false
	for idx, raw := range lines {
		lineNo := idx + 1
		commentText, col, nextBlock := extractCommentSegment(raw, inBlock)
		inBlock = nextBlock
		if commentText == "" {
			continue
		}
		matches := openFlangeDirectiveRe.FindAllStringSubmatchIndex(commentText, -1)
		for _, m := range matches {
			rel := commentText[m[2]:m[3]]
			target := strings.TrimRight(strings.TrimSpace(commentText[m[4]:m[5]]), ".,;:")
			if target == "" {
				continue
			}
			if strings.HasPrefix(strings.ToLower(target), "openflange:") {
				parsed, err := sourceref.ParseOpenFlangeTarget(target)
				if err == nil {
					err = sourceref.ValidateOpenFlangeRelationTarget(sourceref.OpenFlangeRelation(rel), parsed)
				}
				if err != nil {
					errs = append(errs, model.ExtractionError{
						Message:  err.Error(),
						Line:     lineNo,
						Column:   col + m[0],
						Severity: "warning",
						Code:     "openflange_directive_error",
					})
					continue
				}
				target = parsed.Canonical()
			} else if strings.Contains(strings.ToLower(target), "?ref=head") {
				errs = append(errs, model.ExtractionError{
					Message:  fmt.Sprintf("symbolic ?ref=HEAD is not allowed in %q", target),
					Line:     lineNo,
					Column:   col + m[0],
					Severity: "warning",
					Code:     "openflange_directive_error",
				})
				continue
			}
			out = append(out, OpenFlangeCommentDirective{
				Relation: rel,
				Target:   target,
				EdgeKind: OpenFlangeDirectiveEdgeKind(rel),
				Line:     lineNo,
				Column:   col + m[0],
			})
		}
	}
	return out, errs
}

func extractCommentSegment(line string, inBlock bool) (segment string, col int, nextInBlock bool) {
	if inBlock {
		if end := strings.Index(line, "*/"); end >= 0 {
			return line[:end], 0, false
		}
		return line, 0, true
	}
	var quote byte
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' && quote != '`' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '`', '\'':
			quote = ch
		case '#':
			// Only treat '#' as a line comment outside strings (e.g. Python/Shell/YAML),
			// ignoring C preprocessor directives like '#include'.
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[i+1:], i + 1, false
			}
		case '-':
			if i+1 < len(line) && line[i+1] == '-' {
				return line[i+2:], i + 2, false
			}
		case '/':
			if i+1 < len(line) && line[i+1] == '/' {
				return line[i+2:], i + 2, false
			}
			if i+1 < len(line) && line[i+1] == '*' {
				rest := line[i+2:]
				if end := strings.Index(rest, "*/"); end >= 0 {
					return rest[:end], i + 2, false
				}
				return rest, i + 2, true
			}
		}
	}
	return "", 0, false
}

// OpenFlangeDirectiveEdgeKind maps an openflange comment relationship verb to a graph edge kind.
func OpenFlangeDirectiveEdgeKind(rel string) model.EdgeKind {
	switch rel {
	case "produces":
		return model.EdgeProduces
	case "consumes":
		return model.EdgeConsumes
	case "transforms":
		return model.EdgeFlowsTo
	case "implements":
		return model.EdgeImplements
	default:
		return model.EdgeReferences
	}
}

func (e *extractor) scanOpenFlangeDirectives() {
	directives, errs := ScanOpenFlangeDirectivesWithErrors(e.content)
	for _, err := range errs {
		err.FilePath = e.filePath
		e.errors = append(e.errors, err)
	}
	if len(directives) == 0 {
		return
	}
	for _, d := range directives {
		ownerID := e.nearestSymbolForDirective(d.Line)
		if ownerID == "" {
			continue
		}
		e.unresolvedRefs = append(e.unresolvedRefs, model.UnresolvedReference{
			FromNodeID:    ownerID,
			ReferenceName: d.Target,
			ReferenceKind: d.EdgeKind,
			Line:          d.Line,
			Column:        d.Column,
			FilePath:      e.filePath,
			Language:      e.lang,
			Candidates:    []string{"openflange"},
		})
	}
}

func (e *extractor) nearestSymbolForDirective(lineNo int) string {
	bestID := ""
	bestSpan := int(^uint(0) >> 1)
	for _, n := range e.nodes {
		if n.Kind == model.KindFile || n.Kind == model.KindImport {
			continue
		}
		if n.StartLine <= lineNo && lineNo <= n.EndLine {
			span := n.EndLine - n.StartLine
			if bestID == "" || span < bestSpan {
				bestID = n.ID
				bestSpan = span
			}
		}
	}
	if bestID != "" {
		return bestID
	}

	bestStart := int(^uint(0) >> 1)
	for _, n := range e.nodes {
		if n.Kind == model.KindFile || n.Kind == model.KindImport {
			continue
		}
		if n.StartLine > lineNo && n.StartLine-lineNo <= 5 {
			if n.StartLine < bestStart {
				bestStart = n.StartLine
				bestID = n.ID
			}
		}
	}
	if bestID != "" {
		return bestID
	}
	if len(e.nodes) > 0 {
		return e.nodes[0].ID
	}
	return fmt.Sprintf("file:%s", e.filePath)
}
