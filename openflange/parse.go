// Package openflange implements deterministic, safe-YAML parsing and static
// contract compatibility analysis for OpenFlange pipe manifests (OPENFLANGE.md),
// pipelines (pipeline.yaml), and descriptive flows (flow.yaml).
package openflange

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Spec identifiers supported by this package.
const (
	SpecPipeV01     = "openflange.org/pipe/v0.1"
	SpecPipelineV01 = "openflange.org/pipeline/v0.1"
	SpecFlowV01     = "openflange.org/flow/v0.1"
)

// Provenance classifies where a flow, pipe, or contract claim originated.
const (
	ProvenanceDeclared   = "declared"
	ProvenanceDiscovered = "discovered"
	ProvenanceProposed   = "proposed"
)

// MaxYAMLBytes is the 1 MiB ceiling mandated by OpenFlange safe YAML (§4.2).
const MaxYAMLBytes = 1 << 20

// DocumentKind identifies the parsed OpenFlange artifact type.
type DocumentKind string

const (
	DocKindPipe     DocumentKind = "pipe"
	DocKindPipeline DocumentKind = "pipeline"
	DocKindFlow     DocumentKind = "flow"
)

// Document is the unified parsed representation of an OpenFlange artifact.
type Document struct {
	Path               string         `json:"path"`
	Kind               DocumentKind   `json:"kind"`
	Spec               string         `json:"spec"`
	ID                 string         `json:"id"`
	Version            string         `json:"version,omitempty"`
	Title              string         `json:"title,omitempty"`
	Description        string         `json:"description,omitempty"`
	Provenance         string         `json:"provenance"`
	HasAttributionLink bool           `json:"hasAttributionLink,omitempty"`
	Warnings           []string       `json:"warnings,omitempty"`
	Pipe               *PipeManifest  `json:"pipe,omitempty"`
	Flow               *FlowDocument  `json:"flow,omitempty"`
	Lines              map[string]int `json:"-"`
}

// PipeManifest represents an OPENFLANGE.md pipe contract.
type PipeManifest struct {
	Spec           string              `yaml:"spec" json:"spec"`
	ID             string              `yaml:"id" json:"id"`
	Version        string              `yaml:"version" json:"version"`
	Title          string              `yaml:"title,omitempty" json:"title,omitempty"`
	Description    string              `yaml:"description,omitempty" json:"description,omitempty"`
	License        string              `yaml:"license,omitempty" json:"license,omitempty"`
	Keywords       []string            `yaml:"keywords,omitempty" json:"keywords,omitempty"`
	Maturity       string              `yaml:"maturity,omitempty" json:"maturity,omitempty"`
	Scope          string              `yaml:"scope,omitempty" json:"scope,omitempty"`
	Cardinality    string              `yaml:"cardinality,omitempty" json:"cardinality,omitempty"`
	Deterministic  bool                `yaml:"deterministic,omitempty" json:"deterministic,omitempty"`
	Provenance     string              `yaml:"provenance,omitempty" json:"provenance,omitempty"`
	Inputs         map[string]FlowPort `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Outputs        map[string]FlowPort `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	Parameters     map[string]any      `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	Implementation map[string]any      `yaml:"implementation,omitempty" json:"implementation,omitempty"`
	Permissions    map[string]any      `yaml:"permissions,omitempty" json:"permissions,omitempty"`
	Guarantees     SemanticContract    `yaml:"guarantees,omitempty" json:"guarantees,omitempty"`
	Expectations   SemanticContract    `yaml:"expectations,omitempty" json:"expectations,omitempty"`
	Meaning        StringOrSlice       `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	SpecsCore      StringOrSlice       `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	XMeaning       StringOrSlice       `yaml:"x-meaning,omitempty" json:"xMeaning,omitempty"`
	XSpecsCore     StringOrSlice       `yaml:"x-specscore,omitempty" json:"xSpecscore,omitempty"`
	XGuarantees    *SemanticContract   `yaml:"x-guarantees,omitempty" json:"xGuarantees,omitempty"`
	XExpectations  *SemanticContract   `yaml:"x-expectations,omitempty" json:"xExpectations,omitempty"`
	Line           int                 `yaml:"-" json:"line,omitempty"`
}

// FlowDocument represents a pipeline.yaml or descriptive flow.yaml graph.
type FlowDocument struct {
	Spec          string              `yaml:"spec" json:"spec"`
	ID            string              `yaml:"id,omitempty" json:"id,omitempty"`
	Version       string              `yaml:"version,omitempty" json:"version,omitempty"`
	Title         string              `yaml:"title,omitempty" json:"title,omitempty"`
	Description   string              `yaml:"description,omitempty" json:"description,omitempty"`
	Provenance    string              `yaml:"provenance,omitempty" json:"provenance,omitempty"`
	Mode          string              `yaml:"mode,omitempty" json:"mode,omitempty"`
	Status        string              `yaml:"status,omitempty" json:"status,omitempty"`
	Parameters    map[string]any      `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	Inputs        map[string]FlowPort `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Nodes         map[string]FlowNode `yaml:"nodes,omitempty" json:"nodes,omitempty"`
	Systems       map[string]FlowNode `yaml:"systems,omitempty" json:"systems,omitempty"` // RFC 0005 descriptive flow systems
	Pipes         map[string]FlowNode `yaml:"pipes,omitempty" json:"pipes,omitempty"`     // optional alias in descriptive flow.yaml
	Edges         []FlowEdge          `yaml:"edges,omitempty" json:"edges,omitempty"`
	Flows         []FlowEdge          `yaml:"flows,omitempty" json:"flows,omitempty"` // RFC 0005 descriptive flow edges
	Outputs       map[string]FlowPort `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	Meaning       StringOrSlice       `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	SpecsCore     StringOrSlice       `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	XMeaning      StringOrSlice       `yaml:"x-meaning,omitempty" json:"xMeaning,omitempty"`
	XSpecsCore    StringOrSlice       `yaml:"x-specscore,omitempty" json:"xSpecscore,omitempty"`
	Line          int                 `yaml:"-" json:"line,omitempty"`
	Path          string              `yaml:"-" json:"path,omitempty"`
	MeaningRefs   []string            `yaml:"-" json:"meaningRefs,omitempty"`
	SpecRefs      []string            `yaml:"-" json:"specRefs,omitempty"`
	ResolvedEdges []FlowEdge          `yaml:"-" json:"resolvedEdges,omitempty"`
}

// FlowNode represents one pipe instance or processing stage inside a flow.
type FlowNode struct {
	ID            string              `yaml:"id,omitempty" json:"id,omitempty"`
	Pipe          string              `yaml:"pipe,omitempty" json:"pipe,omitempty"`
	Kind          string              `yaml:"kind,omitempty" json:"kind,omitempty"`
	Title         string              `yaml:"title,omitempty" json:"title,omitempty"`
	Description   string              `yaml:"description,omitempty" json:"description,omitempty"`
	Scope         string              `yaml:"scope,omitempty" json:"scope,omitempty"`
	Cardinality   string              `yaml:"cardinality,omitempty" json:"cardinality,omitempty"`
	Deterministic bool                `yaml:"deterministic,omitempty" json:"deterministic,omitempty"`
	Provenance    string              `yaml:"provenance,omitempty" json:"provenance,omitempty"`
	Inputs        map[string]FlowPort `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Outputs       map[string]FlowPort `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	Parameters    map[string]any      `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	Guarantees    SemanticContract    `yaml:"guarantees,omitempty" json:"guarantees,omitempty"`
	Expectations  SemanticContract    `yaml:"expectations,omitempty" json:"expectations,omitempty"`
	Meaning       StringOrSlice       `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	SpecsCore     StringOrSlice       `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	XMeaning      StringOrSlice       `yaml:"x-meaning,omitempty" json:"xMeaning,omitempty"`
	XSpecsCore    StringOrSlice       `yaml:"x-specscore,omitempty" json:"xSpecscore,omitempty"`
	XGuarantees   *SemanticContract   `yaml:"x-guarantees,omitempty" json:"xGuarantees,omitempty"`
	XExpectations *SemanticContract   `yaml:"x-expectations,omitempty" json:"xExpectations,omitempty"`
	MeaningRefs   []string            `yaml:"-" json:"meaningRefs,omitempty"`
	SpecRefs      []string            `yaml:"-" json:"specRefs,omitempty"`
	Line          int                 `yaml:"-" json:"line,omitempty"`
}

// FlowPort describes an input or output port on a pipe or flow node.
type FlowPort struct {
	Name          string               `yaml:"-" json:"name,omitempty"`
	Direction     string               `yaml:"-" json:"direction,omitempty"` // "input" | "output"
	Kind          string               `yaml:"kind,omitempty" json:"kind,omitempty"`
	Required      *bool                `yaml:"required,omitempty" json:"required,omitempty"`
	Variadic      bool                 `yaml:"variadic,omitempty" json:"variadic,omitempty"`
	Description   string               `yaml:"description,omitempty" json:"description,omitempty"`
	From          StringOrSlice        `yaml:"from,omitempty" json:"from,omitempty"`
	Schema        FlexSchema           `yaml:"schema,omitempty" json:"schema,omitempty"`
	MediaTypes    []string             `yaml:"mediaTypes,omitempty" json:"mediaTypes,omitempty"`
	Discard       *bool                `yaml:"discard,omitempty" json:"discard,omitempty"`
	Enabled       *bool                `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Provenance    string               `yaml:"provenance,omitempty" json:"provenance,omitempty"`
	Guarantees    SemanticContract     `yaml:"guarantees,omitempty" json:"guarantees,omitempty"`
	Expectations  SemanticContract     `yaml:"expectations,omitempty" json:"expectations,omitempty"`
	Expects       *SemanticContract    `yaml:"expects,omitempty" json:"expects,omitempty"`
	Assumptions   []ConsumerAssumption `yaml:"assumptions,omitempty" json:"assumptions,omitempty"`
	Meaning       StringOrSlice        `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	SpecsCore     StringOrSlice        `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	XMeaning      StringOrSlice        `yaml:"x-meaning,omitempty" json:"xMeaning,omitempty"`
	XSpecsCore    StringOrSlice        `yaml:"x-specscore,omitempty" json:"xSpecscore,omitempty"`
	XGuarantees   *SemanticContract    `yaml:"x-guarantees,omitempty" json:"xGuarantees,omitempty"`
	XExpectations *SemanticContract    `yaml:"x-expectations,omitempty" json:"xExpectations,omitempty"`
	MeaningRefs   []string             `yaml:"-" json:"meaningRefs,omitempty"`
	SpecRefs      []string             `yaml:"-" json:"specRefs,omitempty"`
	Line          int                  `yaml:"-" json:"line,omitempty"`
}

// UnmarshalYAML accepts either a shorthand string (`inputs.email` or
// `node.outputs.port`) or a full port mapping.
func (p *FlowPort) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		p.From = StringOrSlice{strings.TrimSpace(value.Value)}
		p.Line = value.Line
		return nil
	}
	type rawFlowPort FlowPort
	var tmp rawFlowPort
	if err := value.Decode(&tmp); err != nil {
		return err
	}
	*p = FlowPort(tmp)
	p.Line = value.Line
	if p.Expects != nil {
		p.Expectations = mergeContracts(p.Expectations, *p.Expects)
	}
	if p.XGuarantees != nil {
		p.Guarantees = mergeContracts(p.Guarantees, *p.XGuarantees)
	}
	if p.XExpectations != nil {
		p.Expectations = mergeContracts(p.Expectations, *p.XExpectations)
	}
	return nil
}

// FlowEdge represents a producer -> consumer connection in a pipeline or flow.
type FlowEdge struct {
	From        string        `yaml:"from,omitempty" json:"from,omitempty"`
	To          string        `yaml:"to,omitempty" json:"to,omitempty"`
	FromNode    string        `yaml:"from_node,omitempty" json:"fromNode,omitempty"`
	FromPort    string        `yaml:"from_port,omitempty" json:"fromPort,omitempty"`
	ToNode      string        `yaml:"to_node,omitempty" json:"toNode,omitempty"`
	ToPort      string        `yaml:"to_port,omitempty" json:"toPort,omitempty"`
	Provenance  string        `yaml:"provenance,omitempty" json:"provenance,omitempty"`
	Description string        `yaml:"description,omitempty" json:"description,omitempty"`
	Meaning     StringOrSlice `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	SpecsCore   StringOrSlice `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	Line        int           `yaml:"-" json:"line,omitempty"`
}

// SemanticContract captures producer guarantees or consumer expectations on a
// pipe, port, or field.
type SemanticContract struct {
	Cardinality       string                   `yaml:"cardinality,omitempty" json:"cardinality,omitempty"`
	Completeness      string                   `yaml:"completeness,omitempty" json:"completeness,omitempty"`
	ZeroValueHandling string                   `yaml:"zero_value_handling,omitempty" json:"zeroValueHandling,omitempty"`
	Ordering          string                   `yaml:"ordering,omitempty" json:"ordering,omitempty"`
	Units             string                   `yaml:"units,omitempty" json:"units,omitempty"`
	Rounding          string                   `yaml:"rounding,omitempty" json:"rounding,omitempty"`
	Timing            string                   `yaml:"timing,omitempty" json:"timing,omitempty"`
	Freshness         string                   `yaml:"freshness,omitempty" json:"freshness,omitempty"`
	Uniqueness        string                   `yaml:"uniqueness,omitempty" json:"uniqueness,omitempty"`
	ErrorSemantics    string                   `yaml:"error_semantics,omitempty" json:"errorSemantics,omitempty"`
	Interpretation    string                   `yaml:"interpretation,omitempty" json:"interpretation,omitempty"`
	Defaults          map[string]string        `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Fields            map[string]FieldContract `yaml:"fields,omitempty" json:"fields,omitempty"`
	Assumptions       []ConsumerAssumption     `yaml:"assumptions,omitempty" json:"assumptions,omitempty"`
	Extra             map[string]string        `yaml:"extra,omitempty" json:"extra,omitempty"`
	Provenance        string                   `yaml:"provenance,omitempty" json:"provenance,omitempty"`
}

// FieldContract captures semantic properties scoped to an individual record field.
type FieldContract struct {
	Units             string        `yaml:"units,omitempty" json:"units,omitempty"`
	Rounding          string        `yaml:"rounding,omitempty" json:"rounding,omitempty"`
	Interpretation    string        `yaml:"interpretation,omitempty" json:"interpretation,omitempty"`
	ZeroValueHandling string        `yaml:"zero_value_handling,omitempty" json:"zeroValueHandling,omitempty"`
	Ordering          string        `yaml:"ordering,omitempty" json:"ordering,omitempty"`
	Completeness      string        `yaml:"completeness,omitempty" json:"completeness,omitempty"`
	Timing            string        `yaml:"timing,omitempty" json:"timing,omitempty"`
	Default           string        `yaml:"default,omitempty" json:"default,omitempty"`
	Nullable          *bool         `yaml:"nullable,omitempty" json:"nullable,omitempty"`
	Meaning           StringOrSlice `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	SpecsCore         StringOrSlice `yaml:"specscore,omitempty" json:"specscore,omitempty"`
}

// ConsumerAssumption records an explicit or discovered consumer assumption on an
// input stream. When Documented is false or the producer lacks a guarantee for
// the named dimension, compatibility analysis emits warning_undeclared_assumption.
type ConsumerAssumption struct {
	Dimension   string `yaml:"dimension" json:"dimension"`
	Field       string `yaml:"field,omitempty" json:"field,omitempty"`
	Expected    string `yaml:"expected" json:"expected"`
	Documented  *bool  `yaml:"documented,omitempty" json:"documented,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Provenance  string `yaml:"provenance,omitempty" json:"provenance,omitempty"`
}

// FlexSchema accepts either a mapping (`{format, path, definition, ref}`) or
// a scalar string file path (`../model/record.schema.json`).
type FlexSchema map[string]any

// UnmarshalYAML accepts scalar string or mapping.
func (s *FlexSchema) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		v := strings.TrimSpace(value.Value)
		if v != "" {
			*s = FlexSchema{"path": v}
		}
		return nil
	}
	var m map[string]any
	if err := value.Decode(&m); err != nil {
		return err
	}
	*s = FlexSchema(m)
	return nil
}

// StringOrSlice unmarshals either a single YAML string or a YAML sequence of strings.
type StringOrSlice []string

// UnmarshalYAML accepts scalar string or string slice.
func (s *StringOrSlice) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		v := strings.TrimSpace(value.Value)
		if v == "" {
			*s = nil
			return nil
		}
		*s = []string{v}
		return nil
	case yaml.SequenceNode:
		var items []string
		if err := value.Decode(&items); err != nil {
			return err
		}
		out := make([]string, 0, len(items))
		for _, item := range items {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		*s = out
		return nil
	default:
		return fmt.Errorf("expected string or sequence, got YAML kind %v", value.Kind)
	}
}

var (
	meaningRefRe = regexp.MustCompile(`meaning://[^\s"'` + "`" + `,)>\]]+`)
	specRefRe    = regexp.MustCompile(`specscore:[^\s"'` + "`" + `,)>\]]+`)
	attrLinkRe   = regexp.MustCompile(`(\[[^\]]+\]\(https://openflange\.org/\))|(<https://openflange\.org/>)`)
)

// coreYAMLTags lists the YAML 1.2 core schema tags permitted by OpenFlange §4.2.
var coreYAMLTags = map[string]bool{
	"":            true,
	"!!map":       true,
	"!!seq":       true,
	"!!str":       true,
	"!!int":       true,
	"!!float":     true,
	"!!bool":      true,
	"!!null":      true,
	"!!timestamp": true,
}

// ParseFile safely parses an OPENFLANGE.md manifest, pipeline.yaml, or
// descriptive flow.yaml file from raw content.
func ParseFile(path string, content []byte) (*Document, error) {
	if !utf8.Valid(content) {
		return nil, errors.New("openflange: content is not valid UTF-8")
	}
	if bytes.HasPrefix(content, []byte{0xEF, 0xBB, 0xBF}) {
		return nil, errors.New("openflange: UTF-8 BOM is not allowed (E_MANIFEST)")
	}

	base := filepath.Base(path)
	var (
		yamlBytes  []byte
		body       string
		lineOffset int
	)

	if base == "OPENFLANGE.md" {
		fm, mdBody, err := splitFrontmatter(content)
		if err != nil {
			return nil, err
		}
		yamlBytes = fm
		body = mdBody
		lineOffset = 1 // line 1 is opening "---"; YAML line 1 is file line 2
	} else {
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".yaml" && ext != ".yml" {
			return nil, fmt.Errorf("openflange: unsupported file %q", path)
		}
		yamlBytes = content
	}

	rootNode, lines, err := parseSafeYAML(yamlBytes, lineOffset)
	if err != nil {
		return nil, err
	}

	var specProbe struct {
		Spec string `yaml:"spec"`
	}
	if err := rootNode.Decode(&specProbe); err != nil {
		return nil, fmt.Errorf("openflange: decode spec: %w", err)
	}
	spec := strings.TrimSpace(specProbe.Spec)
	if !strings.HasPrefix(spec, "openflange.org/") {
		return nil, fmt.Errorf("openflange: missing or non-OpenFlange spec %q", spec)
	}

	doc := &Document{
		Path:  filepath.ToSlash(path),
		Spec:  spec,
		Lines: lines,
	}

	switch spec {
	case SpecPipeV01:
		var manifest PipeManifest
		if err := rootNode.Decode(&manifest); err != nil {
			return nil, fmt.Errorf("openflange: decode pipe manifest: %w", err)
		}
		if manifest.ID == "" {
			return nil, errors.New("openflange: pipe manifest missing required id (E_MANIFEST)")
		}
		if manifest.Version == "" {
			return nil, errors.New("openflange: pipe manifest missing required version (E_MANIFEST)")
		}
		if len(manifest.Inputs) == 0 && len(manifest.Outputs) == 0 {
			return nil, errors.New("openflange: pipe manifest must declare at least one input or output (E_MANIFEST)")
		}
		if len(manifest.Implementation) == 0 {
			return nil, errors.New("openflange: pipe manifest missing implementation (E_MANIFEST)")
		}
		manifest.Line = lineOrDefault(lines, "", 1+lineOffset)
		if manifest.XGuarantees != nil {
			manifest.Guarantees = mergeContracts(manifest.Guarantees, *manifest.XGuarantees)
		}
		if manifest.XExpectations != nil {
			manifest.Expectations = mergeContracts(manifest.Expectations, *manifest.XExpectations)
		}
		normalizePortMap(manifest.Inputs, "input", lines, "inputs", lineOffset)
		normalizePortMap(manifest.Outputs, "output", lines, "outputs", lineOffset)

		prov := normalizeProvenance(manifest.Provenance)
		doc.Kind = DocKindPipe
		doc.ID = manifest.ID
		doc.Version = manifest.Version
		doc.Title = manifest.Title
		doc.Description = manifest.Description
		doc.Provenance = prov
		doc.Pipe = &manifest
		if base == "OPENFLANGE.md" {
			doc.HasAttributionLink = hasAttributionLink(body)
			if !doc.HasAttributionLink {
				doc.Warnings = append(doc.Warnings, "missing OpenFlange attribution link https://openflange.org/ (E_ATTRIBUTION)")
			}
		}
		doc.Flow = pipeAsFlow(doc.Path, &manifest, prov)

	case SpecPipelineV01, SpecFlowV01:
		var flow FlowDocument
		if err := rootNode.Decode(&flow); err != nil {
			return nil, fmt.Errorf("openflange: decode flow: %w", err)
		}
		normalizeFlowDocument(&flow, path, lines, lineOffset)
		if len(flow.Nodes) == 0 {
			return nil, errors.New("openflange: flow/pipeline must declare at least one node")
		}
		if spec == SpecPipelineV01 {
			doc.Kind = DocKindPipeline
		} else {
			doc.Kind = DocKindFlow
		}
		doc.ID = flow.ID
		doc.Version = flow.Version
		doc.Title = flow.Title
		doc.Description = flow.Description
		doc.Provenance = flow.Provenance
		doc.Flow = &flow

	default:
		return nil, fmt.Errorf("openflange: unsupported OpenFlange spec %q (E_UNSUPPORTED)", spec)
	}

	return doc, nil
}

// ParseFlowFile parses a pipeline.yaml or flow.yaml file and returns its FlowDocument.
func ParseFlowFile(path string, content []byte) (*FlowDocument, error) {
	doc, err := ParseFile(path, content)
	if err != nil {
		return nil, err
	}
	if doc.Flow == nil {
		return nil, fmt.Errorf("openflange: %q did not yield a flow document", path)
	}
	return doc.Flow, nil
}

func splitFrontmatter(content []byte) ([]byte, string, error) {
	s := string(content)
	lines := strings.Split(s, "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r") != "---" {
		return nil, "", errors.New("openflange: OPENFLANGE.md must begin with '---' frontmatter (E_MANIFEST)")
	}
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r") == "---" {
			endIdx = i
			break
		}
	}
	if endIdx == -1 {
		return nil, "", errors.New("openflange: OPENFLANGE.md frontmatter missing closing '---' (E_MANIFEST)")
	}
	fm := strings.Join(lines[1:endIdx], "\n")
	body := ""
	if endIdx+1 < len(lines) {
		body = strings.Join(lines[endIdx+1:], "\n")
	}
	return []byte(fm), body, nil
}

func hasAttributionLink(body string) bool {
	// Ignore fenced code blocks per §4.3.
	var filtered []string
	inFence := false
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if !inFence {
			filtered = append(filtered, line)
		}
	}
	return attrLinkRe.MatchString(strings.Join(filtered, "\n"))
}

// parseSafeYAML implements OpenFlange §4.2 Safe YAML checks before decoding.
func parseSafeYAML(yamlBytes []byte, lineOffset int) (*yaml.Node, map[string]int, error) {
	if len(yamlBytes) > MaxYAMLBytes {
		return nil, nil, fmt.Errorf("openflange: YAML exceeds %d byte safe limit (E_MANIFEST)", MaxYAMLBytes)
	}
	dec := yaml.NewDecoder(bytes.NewReader(yamlBytes))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, nil, fmt.Errorf("openflange: YAML parse error: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("openflange: multiple YAML documents are disallowed (E_MANIFEST)")
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, nil, errors.New("openflange: YAML must contain exactly one document (E_MANIFEST)")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, nil, errors.New("openflange: YAML top-level node must be a mapping (E_MANIFEST)")
	}
	if err := validateSafeYAMLNode(root); err != nil {
		return nil, nil, err
	}
	lines := make(map[string]int)
	collectYAMLLines(root, "", lineOffset, lines)
	return root, lines, nil
}

func validateSafeYAMLNode(n *yaml.Node) error {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.AliasNode {
		return errors.New("openflange: YAML aliases are forbidden by safe YAML (E_MANIFEST)")
	}
	if n.Anchor != "" {
		return fmt.Errorf("openflange: YAML anchor %q is forbidden by safe YAML (E_MANIFEST)", n.Anchor)
	}
	if !coreYAMLTags[n.Tag] {
		return fmt.Errorf("openflange: non-core YAML tag %q is forbidden by safe YAML (E_MANIFEST)", n.Tag)
	}
	switch n.Kind {
	case yaml.MappingNode:
		seen := make(map[string]struct{}, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			v := n.Content[i+1]
			if k.Kind != yaml.ScalarNode || (k.Tag != "" && k.Tag != "!!str") {
				return errors.New("openflange: YAML mapping keys must be strings (E_MANIFEST)")
			}
			if k.Value == "<<" {
				return errors.New("openflange: YAML merge keys ('<<') are forbidden by safe YAML (E_MANIFEST)")
			}
			if _, dup := seen[k.Value]; dup {
				return fmt.Errorf("openflange: duplicate YAML key %q (E_DUPLICATE)", k.Value)
			}
			seen[k.Value] = struct{}{}
			if err := validateSafeYAMLNode(k); err != nil {
				return err
			}
			if err := validateSafeYAMLNode(v); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, child := range n.Content {
			if err := validateSafeYAMLNode(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func collectYAMLLines(n *yaml.Node, prefix string, offset int, out map[string]int) {
	if n == nil {
		return
	}
	if prefix != "" {
		out[prefix] = n.Line + offset
	} else {
		out[""] = n.Line + offset
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			childPath := k
			if prefix != "" {
				childPath = prefix + "." + k
			}
			// Record key line for the child path.
			out[childPath] = n.Content[i].Line + offset
			collectYAMLLines(n.Content[i+1], childPath, offset, out)
			// Restore key line if value started on same or next line; key line is accurate for headings.
			out[childPath] = n.Content[i].Line + offset
		}
	}
}

func lineOrDefault(lines map[string]int, key string, def int) int {
	if l, ok := lines[key]; ok && l > 0 {
		return l
	}
	return def
}

func normalizeProvenance(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case ProvenanceDeclared:
		return ProvenanceDeclared
	case ProvenanceDiscovered:
		return ProvenanceDiscovered
	case ProvenanceProposed:
		return ProvenanceProposed
	default:
		return ProvenanceDeclared
	}
}

func normalizePortMap(ports map[string]FlowPort, dir string, lines map[string]int, prefix string, lineOffset int) {
	for name, port := range ports {
		port.Name = name
		port.Direction = dir
		if line := lineOrDefault(lines, prefix+"."+name, 0); line > 0 {
			port.Line = line
		} else if port.Line > 0 {
			port.Line += lineOffset
		} else {
			port.Line = 1 + lineOffset
		}
		port.MeaningRefs = collectSemanticRefs(port.Meaning, port.XMeaning, port.Description, &port.Guarantees, &port.Expectations, meaningRefRe)
		port.SpecRefs = collectSemanticRefs(port.SpecsCore, port.XSpecsCore, port.Description, &port.Guarantees, &port.Expectations, specRefRe)
		ports[name] = port
	}
}

func normalizeFlowDocument(flow *FlowDocument, path string, lines map[string]int, lineOffset int) {
	flow.Path = filepath.ToSlash(path)
	if flow.Provenance == "" && flow.Mode != "" {
		flow.Provenance = flow.Mode
	}
	flow.Provenance = normalizeProvenance(flow.Provenance)
	flow.Line = lineOrDefault(lines, "", 1+lineOffset)
	if flow.ID == "" {
		base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		if base == "pipeline" || base == "flow" {
			dir := filepath.Base(filepath.Dir(path))
			if dir != "." && dir != "/" && dir != "" {
				base = dir
			}
		}
		flow.ID = base
	}

	if flow.Nodes == nil {
		flow.Nodes = map[string]FlowNode{}
	}
	for id, node := range flow.Systems {
		if _, exists := flow.Nodes[id]; !exists {
			flow.Nodes[id] = node
		}
	}
	for id, node := range flow.Pipes {
		if _, exists := flow.Nodes[id]; !exists {
			flow.Nodes[id] = node
		}
	}
	if len(flow.Flows) > 0 {
		flow.Edges = append(flow.Edges, flow.Flows...)
	}

	nodePrefix := "nodes"
	if len(flow.Systems) > 0 && lines["nodes"] == 0 {
		nodePrefix = "systems"
	} else if len(flow.Pipes) > 0 && lines["nodes"] == 0 {
		nodePrefix = "pipes"
	}

	normalizePortMap(flow.Inputs, "input", lines, "inputs", lineOffset)
	normalizePortMap(flow.Outputs, "output", lines, "outputs", lineOffset)

	flow.MeaningRefs = collectSemanticRefs(flow.Meaning, flow.XMeaning, flow.Description, nil, nil, meaningRefRe)
	flow.SpecRefs = collectSemanticRefs(flow.SpecsCore, flow.XSpecsCore, flow.Description, nil, nil, specRefRe)

	for id, node := range flow.Nodes {
		if node.ID == "" {
			node.ID = id
		}
		if node.Provenance == "" {
			node.Provenance = flow.Provenance
		} else {
			node.Provenance = normalizeProvenance(node.Provenance)
		}
		node.Line = lineOrDefault(lines, nodePrefix+"."+id, 1+lineOffset)
		if node.XGuarantees != nil {
			node.Guarantees = mergeContracts(node.Guarantees, *node.XGuarantees)
		}
		if node.XExpectations != nil {
			node.Expectations = mergeContracts(node.Expectations, *node.XExpectations)
		}
		if node.Cardinality != "" && node.Guarantees.Cardinality == "" {
			node.Guarantees.Cardinality = node.Cardinality
		}
		normalizePortMap(node.Inputs, "input", lines, nodePrefix+"."+id+".inputs", lineOffset)
		normalizePortMap(node.Outputs, "output", lines, nodePrefix+"."+id+".outputs", lineOffset)

		// Synthesize inferred ports referenced only via `from` or `outputs`.
		for portName, port := range node.Inputs {
			if port.Provenance == "" {
				port.Provenance = node.Provenance
			}
			node.Inputs[portName] = port
		}
		for portName, port := range node.Outputs {
			if port.Provenance == "" {
				port.Provenance = node.Provenance
			}
			node.Outputs[portName] = port
		}
		node.MeaningRefs = collectSemanticRefs(node.Meaning, node.XMeaning, node.Description, &node.Guarantees, &node.Expectations, meaningRefRe)
		node.SpecRefs = collectSemanticRefs(node.SpecsCore, node.XSpecsCore, node.Description, &node.Guarantees, &node.Expectations, specRefRe)
		flow.Nodes[id] = node
	}

	// Build canonical deterministic ResolvedEdges from consumer `inputs.<port>.from`
	// and explicit `edges:`. Also synthesize missing producer/consumer port shells
	// when referenced by `from` (common in standard pipeline.yaml where pipe
	// manifests live in separate files).
	seenEdge := map[string]struct{}{}
	var resolved []FlowEdge

	addEdge := func(e FlowEdge) {
		if e.Provenance == "" {
			e.Provenance = flow.Provenance
		} else {
			e.Provenance = normalizeProvenance(e.Provenance)
		}
		key := e.FromNode + "." + e.FromPort + "->" + e.ToNode + "." + e.ToPort
		if _, dup := seenEdge[key]; dup {
			return
		}
		seenEdge[key] = struct{}{}
		resolved = append(resolved, e)
	}

	nodeIDs := make([]string, 0, len(flow.Nodes))
	for id := range flow.Nodes {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)

	for _, toNodeID := range nodeIDs {
		node := flow.Nodes[toNodeID]
		portNames := make([]string, 0, len(node.Inputs))
		for pn := range node.Inputs {
			portNames = append(portNames, pn)
		}
		sort.Strings(portNames)
		for _, toPort := range portNames {
			inPort := node.Inputs[toPort]
			for _, src := range inPort.From {
				fromNode, fromPort, ok := parsePortRef(src)
				if !ok || fromNode == "inputs" {
					continue
				}
				addEdge(FlowEdge{
					From:       src,
					To:         toNodeID + ".inputs." + toPort,
					FromNode:   fromNode,
					FromPort:   fromPort,
					ToNode:     toNodeID,
					ToPort:     toPort,
					Provenance: inPort.Provenance,
					Line:       inPort.Line,
				})
			}
		}
	}

	for _, e := range flow.Edges {
		edge := e
		if edge.Line == 0 {
			edge.Line = flow.Line
		}
		if edge.FromNode == "" && edge.From != "" {
			if fn, fp, ok := parsePortRef(edge.From); ok {
				edge.FromNode, edge.FromPort = fn, fp
			}
		}
		if edge.ToNode == "" && edge.To != "" {
			if tn, tp, ok := parsePortRef(edge.To); ok {
				edge.ToNode, edge.ToPort = tn, tp
			}
		}
		if edge.FromNode != "" && edge.ToNode != "" {
			addEdge(edge)
		}
	}

	sort.Slice(resolved, func(i, j int) bool {
		a, b := resolved[i], resolved[j]
		if a.FromNode != b.FromNode {
			return a.FromNode < b.FromNode
		}
		if a.FromPort != b.FromPort {
			return a.FromPort < b.FromPort
		}
		if a.ToNode != b.ToNode {
			return a.ToNode < b.ToNode
		}
		return a.ToPort < b.ToPort
	})
	flow.ResolvedEdges = resolved
}

// parsePortRef parses "node.outputs.port", "node.inputs.port", "node.port",
// or "inputs.port".
func parsePortRef(ref string) (nodeID, portName string, ok bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", false
	}
	parts := strings.Split(ref, ".")
	switch len(parts) {
	case 2:
		return parts[0], parts[1], parts[0] != "" && parts[1] != ""
	case 3:
		if parts[1] == "outputs" || parts[1] == "inputs" {
			return parts[0], parts[2], parts[0] != "" && parts[2] != ""
		}
	}
	return "", "", false
}

func pipeAsFlow(path string, p *PipeManifest, prov string) *FlowDocument {
	node := FlowNode{
		ID:            p.ID,
		Pipe:          p.ID,
		Kind:          "pipe",
		Title:         p.Title,
		Description:   p.Description,
		Scope:         p.Scope,
		Cardinality:   p.Cardinality,
		Deterministic: p.Deterministic,
		Provenance:    prov,
		Inputs:        p.Inputs,
		Outputs:       p.Outputs,
		Parameters:    p.Parameters,
		Guarantees:    p.Guarantees,
		Expectations:  p.Expectations,
		MeaningRefs:   collectSemanticRefs(p.Meaning, p.XMeaning, p.Description, &p.Guarantees, &p.Expectations, meaningRefRe),
		SpecRefs:      collectSemanticRefs(p.SpecsCore, p.XSpecsCore, p.Description, &p.Guarantees, &p.Expectations, specRefRe),
		Line:          p.Line,
	}
	return &FlowDocument{
		Spec:        p.Spec,
		ID:          p.ID,
		Version:     p.Version,
		Title:       p.Title,
		Description: p.Description,
		Provenance:  prov,
		Nodes:       map[string]FlowNode{p.ID: node},
		MeaningRefs: node.MeaningRefs,
		SpecRefs:    node.SpecRefs,
		Line:        p.Line,
		Path:        path,
	}
}

func mergeContracts(base, overlay SemanticContract) SemanticContract {
	out := base
	if overlay.Cardinality != "" {
		out.Cardinality = overlay.Cardinality
	}
	if overlay.Completeness != "" {
		out.Completeness = overlay.Completeness
	}
	if overlay.ZeroValueHandling != "" {
		out.ZeroValueHandling = overlay.ZeroValueHandling
	}
	if overlay.Ordering != "" {
		out.Ordering = overlay.Ordering
	}
	if overlay.Units != "" {
		out.Units = overlay.Units
	}
	if overlay.Rounding != "" {
		out.Rounding = overlay.Rounding
	}
	if overlay.Timing != "" {
		out.Timing = overlay.Timing
	}
	if overlay.Freshness != "" {
		out.Freshness = overlay.Freshness
	}
	if overlay.Uniqueness != "" {
		out.Uniqueness = overlay.Uniqueness
	}
	if overlay.ErrorSemantics != "" {
		out.ErrorSemantics = overlay.ErrorSemantics
	}
	if overlay.Interpretation != "" {
		out.Interpretation = overlay.Interpretation
	}
	if overlay.Provenance != "" {
		out.Provenance = overlay.Provenance
	}
	if len(overlay.Defaults) > 0 {
		if out.Defaults == nil {
			out.Defaults = make(map[string]string, len(overlay.Defaults))
		}
		for k, v := range overlay.Defaults {
			out.Defaults[k] = v
		}
	}
	if len(overlay.Fields) > 0 {
		if out.Fields == nil {
			out.Fields = make(map[string]FieldContract, len(overlay.Fields))
		}
		for k, v := range overlay.Fields {
			out.Fields[k] = mergeFieldContract(out.Fields[k], v)
		}
	}
	if len(overlay.Assumptions) > 0 {
		out.Assumptions = append(append([]ConsumerAssumption(nil), out.Assumptions...), overlay.Assumptions...)
	}
	if len(overlay.Extra) > 0 {
		if out.Extra == nil {
			out.Extra = make(map[string]string, len(overlay.Extra))
		}
		for k, v := range overlay.Extra {
			out.Extra[k] = v
		}
	}
	return out
}

func mergeFieldContract(base, overlay FieldContract) FieldContract {
	out := base
	if overlay.Units != "" {
		out.Units = overlay.Units
	}
	if overlay.Rounding != "" {
		out.Rounding = overlay.Rounding
	}
	if overlay.Interpretation != "" {
		out.Interpretation = overlay.Interpretation
	}
	if overlay.ZeroValueHandling != "" {
		out.ZeroValueHandling = overlay.ZeroValueHandling
	}
	if overlay.Ordering != "" {
		out.Ordering = overlay.Ordering
	}
	if overlay.Completeness != "" {
		out.Completeness = overlay.Completeness
	}
	if overlay.Timing != "" {
		out.Timing = overlay.Timing
	}
	if overlay.Default != "" {
		out.Default = overlay.Default
	}
	if overlay.Nullable != nil {
		out.Nullable = overlay.Nullable
	}
	return out
}

// HasData returns true if any semantic contract field is populated.
func (c SemanticContract) HasData() bool {
	return c.Cardinality != "" || c.Completeness != "" || c.ZeroValueHandling != "" ||
		c.Ordering != "" || c.Units != "" || c.Rounding != "" ||
		c.Timing != "" || c.Freshness != "" || c.Uniqueness != "" ||
		c.ErrorSemantics != "" || c.Interpretation != "" ||
		len(c.Defaults) > 0 || len(c.Fields) > 0 || len(c.Assumptions) > 0 || len(c.Extra) > 0
}

func collectSemanticRefs(primary, ext StringOrSlice, desc string, c1, c2 *SemanticContract, re *regexp.Regexp) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range primary {
		add(s)
	}
	for _, s := range ext {
		add(s)
	}
	if desc != "" && re != nil {
		for _, m := range re.FindAllString(desc, -1) {
			add(m)
		}
	}
	for _, c := range []*SemanticContract{c1, c2} {
		if c == nil {
			continue
		}
		for _, fc := range c.Fields {
			switch re {
			case meaningRefRe:
				for _, m := range fc.Meaning {
					add(m)
				}
			case specRefRe:
				for _, s := range fc.SpecsCore {
					add(s)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}
