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
	ProvenanceObserved   = "observed"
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
	Provenance    string              `yaml:"-" json:"provenance"`
	ProvenanceRaw yaml.Node           `yaml:"provenance,omitempty" json:"-"`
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
	MeaningsRaw   yaml.Node           `yaml:"meanings,omitempty" json:"-"`
	SpecsCore     StringOrSlice       `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	SpecsRaw      yaml.Node           `yaml:"specs,omitempty" json:"-"`
	XMeaning      StringOrSlice       `yaml:"x-meaning,omitempty" json:"xMeaning,omitempty"`
	XSpecsCore    StringOrSlice       `yaml:"x-specscore,omitempty" json:"xSpecscore,omitempty"`
	Line          int                 `yaml:"-" json:"line,omitempty"`
	Path          string              `yaml:"-" json:"path,omitempty"`
	MeaningRefs   []string            `yaml:"-" json:"meaningRefs,omitempty"`
	SpecRefs      []string            `yaml:"-" json:"specRefs,omitempty"`
	ResolvedEdges []FlowEdge          `yaml:"-" json:"resolvedEdges,omitempty"`
}

// DiscoveredAssumption mirrors RFC 0005 $defs/discoveredAssumption on systems or edges.
type DiscoveredAssumption struct {
	ID          string    `yaml:"id,omitempty" json:"id,omitempty"`
	Subject     string    `yaml:"subject,omitempty" json:"subject,omitempty"`
	Description string    `yaml:"description,omitempty" json:"description,omitempty"`
	Confidence  *float64  `yaml:"confidence,omitempty" json:"confidence,omitempty"`
	Status      string    `yaml:"status,omitempty" json:"status,omitempty"`
	Evidence    string    `yaml:"evidence,omitempty" json:"evidence,omitempty"`
	SpecRef     string    `yaml:"specRef,omitempty" json:"specRef,omitempty"`
	Provenance  yaml.Node `yaml:"provenance,omitempty" json:"-"`
	XDimension  string    `yaml:"x-dimension,omitempty" json:"xDimension,omitempty"`
	XExpected   string    `yaml:"x-expected,omitempty" json:"xExpected,omitempty"`
	XField      string    `yaml:"x-field,omitempty" json:"xField,omitempty"`
}

// FlowNode represents one pipe instance, system, or processing stage inside a flow.
type FlowNode struct {
	ID            string                 `yaml:"id,omitempty" json:"id,omitempty"`
	Pipe          string                 `yaml:"pipe,omitempty" json:"pipe,omitempty"`
	Kind          string                 `yaml:"kind,omitempty" json:"kind,omitempty"`
	Title         string                 `yaml:"title,omitempty" json:"title,omitempty"`
	Description   string                 `yaml:"description,omitempty" json:"description,omitempty"`
	Scope         string                 `yaml:"scope,omitempty" json:"scope,omitempty"`
	Cardinality   string                 `yaml:"cardinality,omitempty" json:"cardinality,omitempty"`
	Deterministic bool                   `yaml:"deterministic,omitempty" json:"deterministic,omitempty"`
	Mode          string                 `yaml:"mode,omitempty" json:"mode,omitempty"`
	Provenance    string                 `yaml:"-" json:"provenance,omitempty"`
	ProvenanceRaw yaml.Node              `yaml:"provenance,omitempty" json:"-"`
	Inputs        map[string]FlowPort    `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Outputs       map[string]FlowPort    `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	Parameters    map[string]any         `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	Guarantees    SemanticContract       `yaml:"guarantees,omitempty" json:"guarantees,omitempty"`
	Expectations  SemanticContract       `yaml:"expectations,omitempty" json:"expectations,omitempty"`
	Assumptions   []DiscoveredAssumption `yaml:"assumptions,omitempty" json:"assumptions,omitempty"`
	Transforms    []TransformSpec        `yaml:"transforms,omitempty" json:"transforms,omitempty"`
	Meaning       StringOrSlice          `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	Meanings      SemanticRefList        `yaml:"meanings,omitempty" json:"-"`
	SpecsCore     StringOrSlice          `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	SpecRef       string                 `yaml:"specRef,omitempty" json:"specRef,omitempty"`
	XMeaning      StringOrSlice          `yaml:"x-meaning,omitempty" json:"xMeaning,omitempty"`
	XSpecsCore    StringOrSlice          `yaml:"x-specscore,omitempty" json:"xSpecscore,omitempty"`
	XGuarantees   *SemanticContract      `yaml:"x-guarantees,omitempty" json:"xGuarantees,omitempty"`
	XExpectations *SemanticContract      `yaml:"x-expectations,omitempty" json:"xExpectations,omitempty"`
	MeaningRefs   []string               `yaml:"-" json:"meaningRefs,omitempty"`
	SpecRefs      []string               `yaml:"-" json:"specRefs,omitempty"`
	Line          int                    `yaml:"-" json:"line,omitempty"`
}

// FlowPort describes an input or output port on a pipe or flow node.
type FlowPort struct {
	Name          string               `yaml:"-" json:"name,omitempty"`
	Direction     string               `yaml:"-" json:"direction,omitempty"` // "input" | "output"
	ID            string               `yaml:"id,omitempty" json:"id,omitempty"`
	Kind          string               `yaml:"kind,omitempty" json:"kind,omitempty"`
	Required      *bool                `yaml:"required,omitempty" json:"required,omitempty"`
	Variadic      bool                 `yaml:"variadic,omitempty" json:"variadic,omitempty"`
	Description   string               `yaml:"description,omitempty" json:"description,omitempty"`
	From          StringOrSlice        `yaml:"from,omitempty" json:"from,omitempty"`
	Schema        FlexSchema           `yaml:"schema,omitempty" json:"schema,omitempty"`
	MediaTypes    []string             `yaml:"mediaTypes,omitempty" json:"mediaTypes,omitempty"`
	Discard       *bool                `yaml:"discard,omitempty" json:"discard,omitempty"`
	Enabled       *bool                `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Mode          string               `yaml:"mode,omitempty" json:"mode,omitempty"`
	Provenance    string               `yaml:"-" json:"provenance,omitempty"`
	ProvenanceRaw yaml.Node            `yaml:"provenance,omitempty" json:"-"`
	Guarantees    SemanticContract     `yaml:"guarantees,omitempty" json:"guarantees,omitempty"`
	Expectations  SemanticContract     `yaml:"expectations,omitempty" json:"expectations,omitempty"`
	Expects       *SemanticContract    `yaml:"expects,omitempty" json:"expects,omitempty"`
	Assumptions   []ConsumerAssumption `yaml:"assumptions,omitempty" json:"assumptions,omitempty"`
	Meaning       StringOrSlice        `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	Meanings      SemanticRefList      `yaml:"meanings,omitempty" json:"-"`
	PortMeanings  []string             `yaml:"-" json:"portMeanings,omitempty"`
	FieldMeanings map[string][]string  `yaml:"-" json:"fieldMeanings,omitempty"`
	SpecsCore     StringOrSlice        `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	SpecRef       string               `yaml:"specRef,omitempty" json:"specRef,omitempty"`
	XMeaning      StringOrSlice        `yaml:"x-meaning,omitempty" json:"xMeaning,omitempty"`
	XSpecsCore    StringOrSlice        `yaml:"x-specscore,omitempty" json:"xSpecscore,omitempty"`
	XGuarantees   *SemanticContract    `yaml:"x-guarantees,omitempty" json:"xGuarantees,omitempty"`
	XExpectations *SemanticContract    `yaml:"x-expectations,omitempty" json:"xExpectations,omitempty"`
	MeaningRefs   []string             `yaml:"-" json:"meaningRefs,omitempty"`
	SpecRefs      []string             `yaml:"-" json:"specRefs,omitempty"`
	Line          int                  `yaml:"-" json:"line,omitempty"`
}

// SemanticRefList decodes RFC 0005 `meanings:` arrays containing either bare URIs or `{ref, field, role, notes}`.
type SemanticRefList []SemanticRefItem

// SemanticRefItem represents one meaning reference entry (optionally scoped to a record field).
type SemanticRefItem struct {
	Ref     string `yaml:"ref" json:"ref"`
	Field   string `yaml:"field,omitempty" json:"field,omitempty"`
	Profile string `yaml:"profile,omitempty" json:"profile,omitempty"`
	Role    string `yaml:"role,omitempty" json:"role,omitempty"`
	Notes   string `yaml:"notes,omitempty" json:"notes,omitempty"`
}

// BusinessInvariantRef captures a contract invariant rule declared on a port, node, or flow.
type BusinessInvariantRef struct {
	ID        string `yaml:"id,omitempty" json:"id,omitempty"`
	Ref       string `yaml:"ref,omitempty" json:"ref,omitempty"`
	Statement string `yaml:"statement,omitempty" json:"statement,omitempty"`
	SpecRef   string `yaml:"specRef,omitempty" json:"specRef,omitempty"`
	Profile   string `yaml:"profile,omitempty" json:"profile,omitempty"`
	Severity  string `yaml:"severity,omitempty" json:"severity,omitempty"`
}

// TransformSpec captures an internal system transform and its contract effects.
type TransformSpec struct {
	ID              string            `yaml:"id" json:"id"`
	Kind            string            `yaml:"kind,omitempty" json:"kind,omitempty"`
	Operation       string            `yaml:"operation,omitempty" json:"operation,omitempty"`
	Description     string            `yaml:"description,omitempty" json:"description,omitempty"`
	Inputs          []string          `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Outputs         []string          `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	ContractEffects *SemanticContract `yaml:"contractEffects,omitempty" json:"contractEffects,omitempty"`
	Meanings        SemanticRefList   `yaml:"meanings,omitempty" json:"-"`
	PortMeanings    []string          `yaml:"-" json:"portMeanings,omitempty"`
}

// UnmarshalYAML accepts scalar meaning URIs or `{ref, field, role, notes}` mappings.
func (s *SemanticRefList) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.SequenceNode {
		return nil
	}
	var out []SemanticRefItem
	for _, item := range value.Content {
		switch item.Kind {
		case yaml.ScalarNode:
			if ref := strings.TrimSpace(item.Value); ref != "" {
				out = append(out, SemanticRefItem{Ref: ref})
			}
		case yaml.MappingNode:
			var entry SemanticRefItem
			if err := item.Decode(&entry); err != nil {
				return err
			}
			entry.Ref = strings.TrimSpace(entry.Ref)
			entry.Field = strings.TrimSpace(entry.Field)
			if entry.Ref != "" {
				out = append(out, entry)
			}
		}
	}
	*s = out
	return nil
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
	p.Provenance = provenanceFromNode(p.Mode, &p.ProvenanceRaw)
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
	for _, bm := range p.Meaning {
		if trimmed := strings.TrimSpace(bm); trimmed != "" {
			p.PortMeanings = appendUniqueRef(p.PortMeanings, trimmed)
		}
	}
	for _, xm := range p.XMeaning {
		if trimmed := strings.TrimSpace(xm); trimmed != "" {
			p.PortMeanings = appendUniqueRef(p.PortMeanings, trimmed)
		}
	}
	for _, m := range p.Meanings {
		p.Meaning = append(p.Meaning, m.Ref)
		if m.Field != "" {
			if p.FieldMeanings == nil {
				p.FieldMeanings = map[string][]string{}
			}
			p.FieldMeanings[m.Field] = appendUniqueRef(p.FieldMeanings[m.Field], m.Ref)
		} else if m.Ref != "" {
			p.PortMeanings = appendUniqueRef(p.PortMeanings, m.Ref)
		}
	}
	if p.SpecRef != "" {
		p.SpecsCore = append(p.SpecsCore, p.SpecRef)
	}
	return nil
}

// FlowEdge represents a producer -> consumer connection in a pipeline or flow.
type FlowEdge struct {
	ID            string                 `yaml:"id,omitempty" json:"id,omitempty"`
	From          string                 `yaml:"from,omitempty" json:"from,omitempty"`
	To            string                 `yaml:"to,omitempty" json:"to,omitempty"`
	FromNode      string                 `yaml:"from_node,omitempty" json:"fromNode,omitempty"`
	FromPort      string                 `yaml:"from_port,omitempty" json:"fromPort,omitempty"`
	ToNode        string                 `yaml:"to_node,omitempty" json:"toNode,omitempty"`
	ToPort        string                 `yaml:"to_port,omitempty" json:"toPort,omitempty"`
	Mode          string                 `yaml:"mode,omitempty" json:"mode,omitempty"`
	Channel       string                 `yaml:"channel,omitempty" json:"channel,omitempty"`
	Provenance    string                 `yaml:"-" json:"provenance,omitempty"`
	ProvenanceRaw yaml.Node              `yaml:"provenance,omitempty" json:"-"`
	Description   string                 `yaml:"description,omitempty" json:"description,omitempty"`
	Guarantees    SemanticContract       `yaml:"guarantees,omitempty" json:"guarantees,omitempty"`
	Expectations  SemanticContract       `yaml:"expectations,omitempty" json:"expectations,omitempty"`
	Assumptions   []DiscoveredAssumption `yaml:"assumptions,omitempty" json:"assumptions,omitempty"`
	Meaning       StringOrSlice          `yaml:"meaning,omitempty" json:"meaning,omitempty"`
	Meanings      SemanticRefList        `yaml:"meanings,omitempty" json:"-"`
	SpecsCore     StringOrSlice          `yaml:"specscore,omitempty" json:"specscore,omitempty"`
	SpecRef       string                 `yaml:"specRef,omitempty" json:"specRef,omitempty"`
	UnknownKeys   []string               `yaml:"-" json:"unknownKeys,omitempty"`
	Line          int                    `yaml:"-" json:"line,omitempty"`
}

func isKnownFlowEdgeKey(key string) bool {
	if strings.HasPrefix(key, "x-") {
		return true
	}
	switch key {
	case "id", "title", "description", "from", "to",
		"from_node", "from_port", "to_node", "to_port",
		"mode", "channel", "mediaType",
		"guarantees", "expectations", "assumptions",
		"compatibility", "verification", "provenance",
		"meaning", "meanings", "specscore", "specRef":
		return true
	default:
		return false
	}
}

// UnmarshalYAML normalizes scalar or object provenance on FlowEdge and captures unknown keys.
func (e *FlowEdge) UnmarshalYAML(value *yaml.Node) error {
	type rawFlowEdge FlowEdge
	var tmp rawFlowEdge
	if err := value.Decode(&tmp); err != nil {
		return err
	}
	*e = FlowEdge(tmp)
	if value.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(value.Content); i += 2 {
			key := strings.TrimSpace(value.Content[i].Value)
			if key != "" && !isKnownFlowEdgeKey(key) {
				e.UnknownKeys = appendUniqueRef(e.UnknownKeys, key)
			}
		}
	}
	e.Provenance = provenanceFromNode(e.Mode, &e.ProvenanceRaw)
	e.Line = value.Line
	return nil
}

// SemanticContract captures producer guarantees or consumer expectations on a
// pipe, port, or field. Supports both legacy scalar values and canonical RFC 0005 contract objects.
type SemanticContract struct {
	ID                        string                   `yaml:"id,omitempty" json:"id,omitempty"`
	Cardinality               string                   `yaml:"cardinality,omitempty" json:"cardinality,omitempty"`
	Completeness              string                   `yaml:"completeness,omitempty" json:"completeness,omitempty"`
	ZeroValueHandling         string                   `yaml:"zero_value_handling,omitempty" json:"zeroValueHandling,omitempty"`
	Ordering                  string                   `yaml:"ordering,omitempty" json:"ordering,omitempty"`
	Units                     string                   `yaml:"units,omitempty" json:"units,omitempty"`
	Rounding                  string                   `yaml:"rounding,omitempty" json:"rounding,omitempty"`
	Timing                    string                   `yaml:"timing,omitempty" json:"timing,omitempty"`
	Freshness                 string                   `yaml:"freshness,omitempty" json:"freshness,omitempty"`
	Uniqueness                string                   `yaml:"uniqueness,omitempty" json:"uniqueness,omitempty"`
	ErrorSemantics            string                   `yaml:"error_semantics,omitempty" json:"errorSemantics,omitempty"`
	Interpretation            string                   `yaml:"interpretation,omitempty" json:"interpretation,omitempty"`
	Defaults                  map[string]string        `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Fields                    map[string]FieldContract `yaml:"fields,omitempty" json:"fields,omitempty"`
	Assumptions               []ConsumerAssumption     `yaml:"assumptions,omitempty" json:"assumptions,omitempty"`
	Extra                     map[string]string        `yaml:"extra,omitempty" json:"extra,omitempty"`
	Provenance                string                   `yaml:"provenance,omitempty" json:"provenance,omitempty"`
	OrderingOrdered           *bool                    `yaml:"-" json:"orderingOrdered,omitempty"`
	OrderingScope             string                   `yaml:"-" json:"orderingScope,omitempty"`
	OrderingPartitionKey      []string                 `yaml:"-" json:"orderingPartitionKey,omitempty"`
	OrderingMonotonic         *bool                    `yaml:"-" json:"orderingMonotonic,omitempty"`
	UniquenessScope           string                   `yaml:"-" json:"uniquenessScope,omitempty"`
	IdempotencyKey            string                   `yaml:"-" json:"idempotencyKey,omitempty"`
	UnitsScaleFactor          *float64                 `yaml:"-" json:"unitsScaleFactor,omitempty"`
	UnitsCurrencyField        string                   `yaml:"-" json:"unitsCurrencyField,omitempty"`
	UnitsSystem               string                   `yaml:"-" json:"unitsSystem,omitempty"`
	PrecisionDecimalPlaces    *int                     `yaml:"-" json:"precisionDecimalPlaces,omitempty"`
	PrecisionNumericRep       string                   `yaml:"-" json:"precisionNumericRep,omitempty"`
	TimingDeliveryModel       string                   `yaml:"-" json:"timingDeliveryModel,omitempty"`
	TimingMaxLatencyMs        *float64                 `yaml:"-" json:"timingMaxLatencyMs,omitempty"`
	TimingSLALatencyMs        *float64                 `yaml:"-" json:"timingSlaLatencyMs,omitempty"`
	TimingTimeoutMs           *float64                 `yaml:"-" json:"timingTimeoutMs,omitempty"`
	FreshnessMaxAgeMs         *int64                   `yaml:"-" json:"freshnessMaxAgeMs,omitempty"`
	FreshnessTimeBasis        string                   `yaml:"-" json:"freshnessTimeBasis,omitempty"`
	FreshnessWatermarkMs      *int64                   `yaml:"-" json:"freshnessWatermarkMs,omitempty"`
	ErrorPort                 string                   `yaml:"-" json:"errorPort,omitempty"`
	ErrorRetryable            *bool                    `yaml:"-" json:"errorRetryable,omitempty"`
	ErrorIdempotent           *bool                    `yaml:"-" json:"errorIdempotent,omitempty"`
	ErrorMaxRetries           *int                     `yaml:"-" json:"errorMaxRetries,omitempty"`
	OperationalClassification string                   `yaml:"-" json:"operationalClassification,omitempty"`
	RateLimit                 string                   `yaml:"-" json:"rateLimit,omitempty"`
	MaxThroughputRps          *float64                 `yaml:"-" json:"maxThroughputRps,omitempty"`
	MaxPayloadBytes           *int64                   `yaml:"-" json:"maxPayloadBytes,omitempty"`
	AvailabilitySlo           string                   `yaml:"-" json:"availabilitySlo,omitempty"`
	Retention                 string                   `yaml:"-" json:"retention,omitempty"`
	BusinessInvariants        []BusinessInvariantRef   `yaml:"businessInvariants,omitempty" json:"businessInvariants,omitempty"`
	UnknownKeys               []string                 `yaml:"-" json:"unknownKeys,omitempty"`
}

// UnmarshalYAML decodes either legacy scalar-valued contract keys or canonical RFC 0005 $defs/contractTerms objects.
func (c *SemanticContract) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("openflange: contract must be a mapping, got YAML kind %v", value.Kind)
	}
	var out SemanticContract
	for i := 0; i+1 < len(value.Content); i += 2 {
		key := strings.TrimSpace(value.Content[i].Value)
		val := value.Content[i+1]
		switch key {
		case "id":
			if val.Kind == yaml.ScalarNode {
				out.ID = strings.TrimSpace(val.Value)
			}
		case "cardinality":
			switch val.Kind {
			case yaml.ScalarNode:
				out.Cardinality = strings.TrimSpace(val.Value)
			case yaml.MappingNode:
				var obj struct {
					Relation    string `yaml:"relation"`
					MinItems    *int   `yaml:"minItems"`
					MaxItems    *int   `yaml:"maxItems"`
					PerInputKey string `yaml:"perInputKey"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.Relation != "" {
					out.Cardinality = obj.Relation
				} else if obj.MinItems != nil || obj.MaxItems != nil {
					out.Cardinality = formatRangeCardinality(obj.MinItems, obj.MaxItems)
				}
			}
		case "completeness":
			switch val.Kind {
			case yaml.ScalarNode:
				out.Completeness = strings.TrimSpace(val.Value)
			case yaml.MappingNode:
				var obj struct {
					IncludeZeroValues   yaml.Node `yaml:"includeZeroValues"`
					EmptyStreamAllowed  *bool     `yaml:"emptyStreamAllowed"`
					CompleteSnapshot    *bool     `yaml:"completeSnapshot"`
					RequiredFields      []string  `yaml:"requiredFields"`
					NullableFields      []string  `yaml:"nullableFields"`
					MissingRecordPolicy string    `yaml:"missingRecordPolicy"`
					XCompleteness       string    `yaml:"x-completeness"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.IncludeZeroValues.Kind == yaml.ScalarNode && obj.IncludeZeroValues.Value != "" {
					out.ZeroValueHandling = mapIncludeZeroValues(obj.IncludeZeroValues.Value)
				}
				if obj.XCompleteness != "" {
					out.Completeness = obj.XCompleteness
				} else if obj.CompleteSnapshot != nil {
					if *obj.CompleteSnapshot {
						out.Completeness = "complete"
					} else {
						out.Completeness = "partial_window"
					}
				}
				if obj.MissingRecordPolicy != "" && out.Completeness == "" && obj.MissingRecordPolicy == "drop" {
					out.Completeness = "partial_window"
				}
				for _, rf := range obj.RequiredFields {
					if out.Fields == nil {
						out.Fields = map[string]FieldContract{}
					}
					fc := out.Fields[rf]
					f := false
					fc.Nullable = &f
					out.Fields[rf] = fc
				}
				for _, nf := range obj.NullableFields {
					if out.Fields == nil {
						out.Fields = map[string]FieldContract{}
					}
					fc := out.Fields[nf]
					tr := true
					fc.Nullable = &tr
					out.Fields[nf] = fc
				}
			}
		case "zero_value_handling":
			if val.Kind == yaml.ScalarNode {
				out.ZeroValueHandling = strings.TrimSpace(val.Value)
			}
		case "ordering":
			switch val.Kind {
			case yaml.ScalarNode:
				out.Ordering = strings.TrimSpace(val.Value)
			case yaml.MappingNode:
				var obj struct {
					Ordered      *bool    `yaml:"ordered"`
					Scope        string   `yaml:"scope"`
					OrderBy      []string `yaml:"orderBy"`
					PartitionKey []string `yaml:"partitionKey"`
					Monotonic    *bool    `yaml:"monotonic"`
					XOrder       string   `yaml:"x-ordering"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.Ordered != nil {
					v := *obj.Ordered
					out.OrderingOrdered = &v
				}
				if strings.TrimSpace(obj.Scope) != "" {
					out.OrderingScope = strings.TrimSpace(obj.Scope)
				}
				if len(obj.PartitionKey) > 0 {
					out.OrderingPartitionKey = append([]string(nil), obj.PartitionKey...)
				}
				if obj.Monotonic != nil {
					v := *obj.Monotonic
					out.OrderingMonotonic = &v
				}
				switch {
				case obj.XOrder != "":
					out.Ordering = obj.XOrder
				case (obj.Ordered != nil && !*obj.Ordered) || obj.Scope == "unordered":
					out.Ordering = "unordered"
				case len(obj.OrderBy) > 0:
					first := strings.TrimSpace(obj.OrderBy[0])
					low := strings.ToLower(first)
					switch {
					case strings.HasPrefix(first, "-") || strings.Contains(low, " desc"):
						out.Ordering = "desc"
					case strings.HasPrefix(first, "+") || strings.Contains(low, " asc"):
						out.Ordering = "asc"
					default:
						out.Ordering = "order_by:" + strings.Join(obj.OrderBy, ",")
					}
				case obj.Ordered != nil && *obj.Ordered:
					out.Ordering = "asc"
				}
			}
		case "units":
			switch val.Kind {
			case yaml.ScalarNode:
				out.Units = strings.TrimSpace(val.Value)
			case yaml.MappingNode:
				var obj struct {
					Unit          string               `yaml:"unit"`
					ScaleFactor   *float64             `yaml:"scaleFactor"`
					CurrencyField string               `yaml:"currencyField"`
					System        string               `yaml:"system"`
					Fields        map[string]yaml.Node `yaml:"fields"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if strings.TrimSpace(obj.Unit) != "" {
					out.Units = strings.TrimSpace(obj.Unit)
				}
				if obj.ScaleFactor != nil {
					sf := *obj.ScaleFactor
					out.UnitsScaleFactor = &sf
				}
				if strings.TrimSpace(obj.CurrencyField) != "" {
					out.UnitsCurrencyField = strings.TrimSpace(obj.CurrencyField)
				}
				if strings.TrimSpace(obj.System) != "" {
					out.UnitsSystem = strings.TrimSpace(obj.System)
				}
				for fn, fval := range obj.Fields {
					unit := ""
					var scaleFactor *float64
					currencyField := ""
					switch fval.Kind {
					case yaml.ScalarNode:
						unit = strings.TrimSpace(fval.Value)
					case yaml.MappingNode:
						var u struct {
							Unit          string   `yaml:"unit"`
							ScaleFactor   *float64 `yaml:"scaleFactor"`
							CurrencyField string   `yaml:"currencyField"`
						}
						if err := fval.Decode(&u); err != nil {
							return err
						}
						unit = strings.TrimSpace(u.Unit)
						scaleFactor = u.ScaleFactor
						currencyField = strings.TrimSpace(u.CurrencyField)
					}
					if unit != "" || scaleFactor != nil || currencyField != "" {
						if out.Fields == nil {
							out.Fields = map[string]FieldContract{}
						}
						fc := out.Fields[fn]
						if unit != "" {
							fc.Units = unit
						}
						if scaleFactor != nil {
							sf := *scaleFactor
							fc.ScaleFactor = &sf
						}
						if currencyField != "" {
							fc.CurrencyField = currencyField
						}
						out.Fields[fn] = fc
					}
				}
			}
		case "rounding":
			if val.Kind == yaml.ScalarNode {
				out.Rounding = strings.TrimSpace(val.Value)
			}
		case "precision":
			if val.Kind == yaml.MappingNode {
				var obj struct {
					NumericRepresentation string `yaml:"numericRepresentation"`
					DecimalPlaces         *int   `yaml:"decimalPlaces"`
					RoundingMode          string `yaml:"roundingMode"`
					Fields                map[string]struct {
						NumericRepresentation string `yaml:"numericRepresentation"`
						DecimalPlaces         *int   `yaml:"decimalPlaces"`
						RoundingMode          string `yaml:"roundingMode"`
					} `yaml:"fields"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.RoundingMode != "" {
					out.Rounding = obj.RoundingMode
				}
				if obj.DecimalPlaces != nil {
					dp := *obj.DecimalPlaces
					out.PrecisionDecimalPlaces = &dp
				}
				if obj.NumericRepresentation != "" {
					out.PrecisionNumericRep = obj.NumericRepresentation
					if out.Extra == nil {
						out.Extra = map[string]string{}
					}
					out.Extra["numeric_representation"] = obj.NumericRepresentation
				}
				for fn, fp := range obj.Fields {
					if out.Fields == nil {
						out.Fields = map[string]FieldContract{}
					}
					fc := out.Fields[fn]
					if fp.RoundingMode != "" {
						fc.Rounding = fp.RoundingMode
					}
					if fp.DecimalPlaces != nil {
						dp := *fp.DecimalPlaces
						fc.DecimalPlaces = &dp
					}
					if fp.NumericRepresentation != "" {
						fc.NumericRep = fp.NumericRepresentation
					}
					out.Fields[fn] = fc
				}
			}
		case "timing":
			switch val.Kind {
			case yaml.ScalarNode:
				out.Timing = strings.TrimSpace(val.Value)
			case yaml.MappingNode:
				var obj struct {
					DeliveryModel string   `yaml:"deliveryModel"`
					MaxLatencyMs  *float64 `yaml:"maxLatencyMs"`
					SLALatencyMs  *float64 `yaml:"slaLatencyMs"`
					TimeoutMs     *float64 `yaml:"timeoutMs"`
					Schedule      string   `yaml:"schedule"`
					XTiming       string   `yaml:"x-timing"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.DeliveryModel != "" {
					out.TimingDeliveryModel = obj.DeliveryModel
				}
				if obj.MaxLatencyMs != nil {
					v := *obj.MaxLatencyMs
					out.TimingMaxLatencyMs = &v
				}
				if obj.SLALatencyMs != nil {
					v := *obj.SLALatencyMs
					out.TimingSLALatencyMs = &v
				}
				if obj.TimeoutMs != nil {
					v := *obj.TimeoutMs
					out.TimingTimeoutMs = &v
				}
				switch {
				case obj.XTiming != "":
					out.Timing = obj.XTiming
				case obj.MaxLatencyMs != nil:
					if out.Freshness == "" {
						out.Freshness = fmt.Sprintf("max_lag:%gms", *obj.MaxLatencyMs)
					}
					if obj.DeliveryModel != "" {
						out.Timing = obj.DeliveryModel
					}
				case obj.Schedule != "":
					out.Timing = obj.Schedule
				case obj.DeliveryModel != "":
					out.Timing = obj.DeliveryModel
				}
			}
		case "freshness":
			switch val.Kind {
			case yaml.ScalarNode:
				out.Freshness = strings.TrimSpace(val.Value)
			case yaml.MappingNode:
				var obj struct {
					MaxAgeMs       *int64 `yaml:"maxAgeMs"`
					MaxAge         string `yaml:"maxAge"`
					TimeBasis      string `yaml:"timeBasis"`
					WatermarkLagMs *int64 `yaml:"watermarkLagMs"`
					WatermarkMs    *int64 `yaml:"watermarkMs"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.MaxAgeMs != nil {
					v := *obj.MaxAgeMs
					out.FreshnessMaxAgeMs = &v
					out.Freshness = fmt.Sprintf("max_lag:%dms", *obj.MaxAgeMs)
				} else if obj.MaxAge != "" {
					trimmedMaxAge := strings.TrimSpace(obj.MaxAge)
					lowMaxAge := strings.ToLower(trimmedMaxAge)
					switch {
					case strings.HasPrefix(lowMaxAge, "max_lag:"), lowMaxAge == "streaming", lowMaxAge == "realtime":
						out.Freshness = trimmedMaxAge
					default:
						out.Freshness = "max_lag:" + trimmedMaxAge
					}
				}
				if obj.TimeBasis != "" {
					out.FreshnessTimeBasis = obj.TimeBasis
					if out.Timing == "" {
						out.Timing = obj.TimeBasis
					}
				}
				if obj.WatermarkLagMs != nil {
					v := *obj.WatermarkLagMs
					out.FreshnessWatermarkMs = &v
				} else if obj.WatermarkMs != nil {
					v := *obj.WatermarkMs
					out.FreshnessWatermarkMs = &v
				}
			}
		case "uniqueness":
			switch val.Kind {
			case yaml.ScalarNode:
				out.Uniqueness = strings.TrimSpace(val.Value)
			case yaml.MappingNode:
				var obj struct {
					Unique         *bool    `yaml:"unique"`
					Deduplicated   *bool    `yaml:"deduplicated"`
					KeyFields      []string `yaml:"keyFields"`
					Scope          string   `yaml:"scope"`
					IdempotencyKey string   `yaml:"idempotencyKey"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.Scope != "" {
					out.UniquenessScope = obj.Scope
				}
				if obj.IdempotencyKey != "" {
					out.IdempotencyKey = obj.IdempotencyKey
				}
				switch {
				case obj.Unique != nil && *obj.Unique:
					if len(obj.KeyFields) > 0 {
						out.Uniqueness = "unique_by:" + strings.Join(obj.KeyFields, ",")
					} else {
						out.Uniqueness = "unique"
					}
				case obj.Unique != nil && !*obj.Unique:
					out.Uniqueness = "duplicates_possible"
				case obj.Deduplicated != nil && *obj.Deduplicated:
					out.Uniqueness = "unique"
				}
			}
		case "error_semantics", "errorSemantics":
			switch val.Kind {
			case yaml.ScalarNode:
				out.ErrorSemantics = strings.TrimSpace(val.Value)
			case yaml.MappingNode:
				var obj struct {
					Mode       string `yaml:"mode"`
					ErrorPort  string `yaml:"errorPort"`
					Retryable  *bool  `yaml:"retryable"`
					Idempotent *bool  `yaml:"idempotent"`
					MaxRetries *int   `yaml:"maxRetries"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.Mode != "" {
					out.ErrorSemantics = obj.Mode
				}
				if obj.ErrorPort != "" {
					out.ErrorPort = obj.ErrorPort
				}
				if obj.Retryable != nil {
					v := *obj.Retryable
					out.ErrorRetryable = &v
				}
				if obj.Idempotent != nil {
					v := *obj.Idempotent
					out.ErrorIdempotent = &v
				}
				if obj.MaxRetries != nil {
					v := *obj.MaxRetries
					out.ErrorMaxRetries = &v
				}
			}
		case "interpretation", "x-interpretation":
			if val.Kind == yaml.ScalarNode {
				out.Interpretation = strings.TrimSpace(val.Value)
			}
		case "defaults", "x-defaults":
			var m map[string]string
			if err := val.Decode(&m); err != nil {
				return err
			}
			if out.Defaults == nil {
				out.Defaults = map[string]string{}
			}
			for dk, dv := range m {
				out.Defaults[dk] = dv
			}
		case "fields", "x-fields":
			var fm map[string]FieldContract
			if err := val.Decode(&fm); err != nil {
				return err
			}
			if out.Fields == nil {
				out.Fields = map[string]FieldContract{}
			}
			for fk, fv := range fm {
				out.Fields[fk] = mergeFieldContract(out.Fields[fk], fv)
			}
		case "assumptions":
			var as []ConsumerAssumption
			if err := val.Decode(&as); err != nil {
				return err
			}
			out.Assumptions = append(out.Assumptions, as...)
		case "extra":
			var em map[string]string
			if err := val.Decode(&em); err != nil {
				return err
			}
			if out.Extra == nil {
				out.Extra = map[string]string{}
			}
			for ek, ev := range em {
				out.Extra[ek] = ev
			}
		case "provenance":
			out.Provenance = provenanceFromNode("", val)
		case "operationalConstraints", "operational_constraints":
			if val.Kind == yaml.MappingNode {
				var obj struct {
					Classification   string   `yaml:"classification"`
					RateLimit        string   `yaml:"rateLimit"`
					MaxThroughputRps *float64 `yaml:"maxThroughputRps"`
					MaxPayloadBytes  *int64   `yaml:"maxPayloadBytes"`
					AvailabilitySlo  string   `yaml:"availabilitySlo"`
					Retention        string   `yaml:"retention"`
				}
				if err := val.Decode(&obj); err != nil {
					return err
				}
				if obj.Classification != "" {
					out.OperationalClassification = obj.Classification
				}
				if obj.RateLimit != "" {
					out.RateLimit = strings.TrimSpace(obj.RateLimit)
				}
				if obj.MaxThroughputRps != nil {
					v := *obj.MaxThroughputRps
					out.MaxThroughputRps = &v
				}
				if obj.MaxPayloadBytes != nil {
					v := *obj.MaxPayloadBytes
					out.MaxPayloadBytes = &v
				}
				if obj.AvailabilitySlo != "" {
					out.AvailabilitySlo = obj.AvailabilitySlo
				}
				if obj.Retention != "" {
					out.Retention = obj.Retention
				}
			}
		case "businessInvariants", "business_invariants":
			if val.Kind == yaml.SequenceNode {
				for _, item := range val.Content {
					switch item.Kind {
					case yaml.ScalarNode:
						if s := strings.TrimSpace(item.Value); s != "" {
							out.BusinessInvariants = append(out.BusinessInvariants, BusinessInvariantRef{Ref: s})
						}
					case yaml.MappingNode:
						var inv BusinessInvariantRef
						if err := item.Decode(&inv); err != nil {
							return err
						}
						out.BusinessInvariants = append(out.BusinessInvariants, inv)
					}
				}
			}
		case "notes", "description", "summary":
			// Non-semantic documentation keys on contract objects.
		default:
			if key != "" {
				out.UnknownKeys = appendUniqueRef(out.UnknownKeys, key)
			}
		}
	}
	*c = out
	return nil
}

func mapIncludeZeroValues(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "required", "preserve", "emit_zero", "include_zero", "keep_zero", "emit":
		return "preserve"
	case "false", "excluded", "drop_zero", "skip_zero", "omit_zero", "filter_zero", "drop", "skip":
		return "drop_zero"
	case "optional", "any":
		return "any"
	default:
		return strings.TrimSpace(raw)
	}
}

func formatRangeCardinality(minV, maxV *int) string {
	if minV != nil && maxV != nil && *minV == 1 && *maxV == 1 {
		return "exactly-one"
	}
	if minV != nil && maxV != nil && *minV == 0 && *maxV == 1 {
		return "zero-or-one"
	}
	lo := "0"
	if minV != nil {
		lo = fmt.Sprintf("%d", *minV)
	}
	hi := "*"
	if maxV != nil {
		hi = fmt.Sprintf("%d", *maxV)
	}
	return lo + ".." + hi
}

func provenanceFromNode(mode string, node *yaml.Node) string {
	if strings.TrimSpace(mode) != "" {
		return strings.TrimSpace(mode)
	}
	if node == nil || node.Kind == 0 {
		return ""
	}
	if node.Kind == yaml.ScalarNode {
		return strings.TrimSpace(node.Value)
	}
	if node.Kind == yaml.MappingNode {
		var p struct {
			Mode   string `yaml:"mode"`
			Source string `yaml:"source"`
			Method string `yaml:"method"`
		}
		if err := node.Decode(&p); err == nil {
			if strings.TrimSpace(p.Mode) != "" {
				return strings.TrimSpace(p.Mode)
			}
			if strings.TrimSpace(p.Source) != "" {
				return ProvenanceDiscovered
			}
		}
	}
	return ""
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
	ScaleFactor       *float64      `yaml:"scaleFactor,omitempty" json:"scaleFactor,omitempty"`
	CurrencyField     string        `yaml:"currencyField,omitempty" json:"currencyField,omitempty"`
	DecimalPlaces     *int          `yaml:"decimalPlaces,omitempty" json:"decimalPlaces,omitempty"`
	NumericRep        string        `yaml:"numericRepresentation,omitempty" json:"numericRepresentation,omitempty"`
	Profile           string        `yaml:"profile,omitempty" json:"profile,omitempty"`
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
	case ProvenanceObserved:
		return ProvenanceObserved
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
		if len(port.Meanings) > 0 && len(port.Meaning) == 0 {
			for _, m := range port.Meanings {
				port.Meaning = append(port.Meaning, m.Ref)
			}
		}
		if port.SpecRef != "" {
			port.SpecsCore = append(port.SpecsCore, port.SpecRef)
		}
		port.MeaningRefs = collectSemanticRefs(port.Meaning, port.XMeaning, port.Description, &port.Guarantees, &port.Expectations, meaningRefRe)
		port.SpecRefs = collectSemanticRefs(port.SpecsCore, port.XSpecsCore, port.Description, &port.Guarantees, &port.Expectations, specRefRe)
		ports[name] = port
	}
}

func normalizeFlowDocument(flow *FlowDocument, path string, lines map[string]int, lineOffset int) {
	flow.Path = filepath.ToSlash(path)
	if flow.Mode != "" {
		flow.Provenance = flow.Mode
	} else {
		flow.Provenance = provenanceFromNode("", &flow.ProvenanceRaw)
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
		nodeProv := provenanceFromNode(node.Mode, &node.ProvenanceRaw)
		if nodeProv == "" {
			node.Provenance = flow.Provenance
		} else {
			node.Provenance = normalizeProvenance(nodeProv)
		}
		for _, m := range node.Meanings {
			node.Meaning = append(node.Meaning, m.Ref)
		}
		if node.SpecRef != "" {
			node.SpecsCore = append(node.SpecsCore, node.SpecRef)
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

		// Attach system-level RFC 0005 discovered assumptions onto matching input ports.
		for _, da := range node.Assumptions {
			if strings.EqualFold(da.Status, "refuted") || strings.EqualFold(da.Status, "promoted") {
				continue
			}
			targetPort := ""
			if sn, sp, ok := parsePortRef(da.Subject); ok && (sn == id || sn == node.ID) {
				targetPort = sp
			} else if len(node.Inputs) == 1 {
				for pn := range node.Inputs {
					targetPort = pn
				}
			}
			if targetPort == "" {
				continue
			}
			inPort, exists := node.Inputs[targetPort]
			if !exists {
				continue
			}
			docFalse := false
			dim := strings.TrimSpace(da.XDimension)
			exp := strings.TrimSpace(da.XExpected)
			if dim == "" {
				dim = "discovered_assumption"
			}
			if exp == "" {
				exp = da.Description
			}
			prov := provenanceFromNode("", &da.Provenance)
			if prov == "" {
				prov = ProvenanceDiscovered
			}
			inPort.Assumptions = append(inPort.Assumptions, ConsumerAssumption{
				Dimension:   dim,
				Field:       strings.TrimSpace(da.XField),
				Expected:    exp,
				Documented:  &docFalse,
				Description: da.Description,
				Provenance:  normalizeProvenance(prov),
			})
			node.Inputs[targetPort] = inPort
		}

		// Propagate node provenance into ports lacking explicit provenance.
		for portName, port := range node.Inputs {
			if port.Provenance == "" {
				port.Provenance = node.Provenance
			} else {
				port.Provenance = normalizeProvenance(port.Provenance)
			}
			node.Inputs[portName] = port
		}
		for portName, port := range node.Outputs {
			if port.Provenance == "" {
				port.Provenance = node.Provenance
			} else {
				port.Provenance = normalizeProvenance(port.Provenance)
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
	seenEdge := map[string]int{}
	var resolved []FlowEdge

	addEdge := func(e FlowEdge) {
		if e.Provenance == "" {
			e.Provenance = flow.Provenance
		} else {
			e.Provenance = normalizeProvenance(e.Provenance)
		}
		key := e.FromNode + "." + e.FromPort + "->" + e.ToNode + "." + e.ToPort
		if idx, dup := seenEdge[key]; dup {
			existing := resolved[idx]
			if existing.ID == "" && e.ID != "" {
				existing.ID = e.ID
			}
			if e.Guarantees.HasData() {
				existing.Guarantees = mergeContracts(existing.Guarantees, e.Guarantees)
			}
			if e.Expectations.HasData() {
				existing.Expectations = mergeContracts(existing.Expectations, e.Expectations)
			}
			if len(e.Assumptions) > 0 {
				existing.Assumptions = append(existing.Assumptions, e.Assumptions...)
			}
			if len(e.Meanings) > 0 {
				existing.Meanings = append(existing.Meanings, e.Meanings...)
			}
			if existing.SpecRef == "" && e.SpecRef != "" {
				existing.SpecRef = e.SpecRef
			}
			for _, uk := range e.UnknownKeys {
				existing.UnknownKeys = appendUniqueRef(existing.UnknownKeys, uk)
			}
			resolved[idx] = existing
			return
		}
		seenEdge[key] = len(resolved)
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
	// Deep-copy all reference fields from base before applying overlay so base
	// contracts are never mutated across sibling ports.
	if base.Defaults != nil {
		cp := make(map[string]string, len(base.Defaults)+len(overlay.Defaults))
		for k, v := range base.Defaults {
			cp[k] = v
		}
		out.Defaults = cp
	} else if len(overlay.Defaults) > 0 {
		out.Defaults = make(map[string]string, len(overlay.Defaults))
	}
	if base.Fields != nil {
		cp := make(map[string]FieldContract, len(base.Fields)+len(overlay.Fields))
		for k, v := range base.Fields {
			cp[k] = cloneFieldContract(v)
		}
		out.Fields = cp
	} else if len(overlay.Fields) > 0 {
		out.Fields = make(map[string]FieldContract, len(overlay.Fields))
	}
	if base.Assumptions != nil {
		out.Assumptions = append([]ConsumerAssumption(nil), base.Assumptions...)
	}
	if base.Extra != nil {
		cp := make(map[string]string, len(base.Extra)+len(overlay.Extra))
		for k, v := range base.Extra {
			cp[k] = v
		}
		out.Extra = cp
	} else if len(overlay.Extra) > 0 {
		out.Extra = make(map[string]string, len(overlay.Extra))
	}

	if overlay.ID != "" {
		out.ID = overlay.ID
	}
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
	for k, v := range overlay.Defaults {
		out.Defaults[k] = v
	}
	for k, v := range overlay.Fields {
		out.Fields[k] = mergeFieldContract(out.Fields[k], v)
	}
	if len(overlay.Assumptions) > 0 {
		out.Assumptions = append(out.Assumptions, overlay.Assumptions...)
	}
	for k, v := range overlay.Extra {
		out.Extra[k] = v
	}
	if base.BusinessInvariants != nil {
		out.BusinessInvariants = append([]BusinessInvariantRef(nil), base.BusinessInvariants...)
	}
	if len(overlay.BusinessInvariants) > 0 {
		out.BusinessInvariants = append(out.BusinessInvariants, overlay.BusinessInvariants...)
	}
	if base.UnknownKeys != nil {
		out.UnknownKeys = append([]string(nil), base.UnknownKeys...)
	}
	for _, uk := range overlay.UnknownKeys {
		out.UnknownKeys = appendUniqueRef(out.UnknownKeys, uk)
	}
	if overlay.OrderingOrdered != nil {
		v := *overlay.OrderingOrdered
		out.OrderingOrdered = &v
	}
	if overlay.OrderingScope != "" {
		out.OrderingScope = overlay.OrderingScope
	}
	if base.OrderingPartitionKey != nil {
		out.OrderingPartitionKey = append([]string(nil), base.OrderingPartitionKey...)
	}
	if len(overlay.OrderingPartitionKey) > 0 {
		out.OrderingPartitionKey = append([]string(nil), overlay.OrderingPartitionKey...)
	}
	if overlay.OrderingMonotonic != nil {
		v := *overlay.OrderingMonotonic
		out.OrderingMonotonic = &v
	}
	if overlay.UniquenessScope != "" {
		out.UniquenessScope = overlay.UniquenessScope
	}
	if overlay.IdempotencyKey != "" {
		out.IdempotencyKey = overlay.IdempotencyKey
	}
	if overlay.UnitsScaleFactor != nil {
		v := *overlay.UnitsScaleFactor
		out.UnitsScaleFactor = &v
	}
	if overlay.UnitsCurrencyField != "" {
		out.UnitsCurrencyField = overlay.UnitsCurrencyField
	}
	if overlay.UnitsSystem != "" {
		out.UnitsSystem = overlay.UnitsSystem
	}
	if overlay.PrecisionDecimalPlaces != nil {
		v := *overlay.PrecisionDecimalPlaces
		out.PrecisionDecimalPlaces = &v
	}
	if overlay.PrecisionNumericRep != "" {
		out.PrecisionNumericRep = overlay.PrecisionNumericRep
	}
	if overlay.TimingDeliveryModel != "" {
		out.TimingDeliveryModel = overlay.TimingDeliveryModel
	}
	if overlay.TimingMaxLatencyMs != nil {
		v := *overlay.TimingMaxLatencyMs
		out.TimingMaxLatencyMs = &v
	}
	if overlay.TimingSLALatencyMs != nil {
		v := *overlay.TimingSLALatencyMs
		out.TimingSLALatencyMs = &v
	}
	if overlay.TimingTimeoutMs != nil {
		v := *overlay.TimingTimeoutMs
		out.TimingTimeoutMs = &v
	}
	if overlay.FreshnessMaxAgeMs != nil {
		v := *overlay.FreshnessMaxAgeMs
		out.FreshnessMaxAgeMs = &v
	}
	if overlay.FreshnessTimeBasis != "" {
		out.FreshnessTimeBasis = overlay.FreshnessTimeBasis
	}
	if overlay.FreshnessWatermarkMs != nil {
		v := *overlay.FreshnessWatermarkMs
		out.FreshnessWatermarkMs = &v
	}
	if overlay.ErrorPort != "" {
		out.ErrorPort = overlay.ErrorPort
	}
	if overlay.ErrorRetryable != nil {
		v := *overlay.ErrorRetryable
		out.ErrorRetryable = &v
	}
	if overlay.ErrorIdempotent != nil {
		v := *overlay.ErrorIdempotent
		out.ErrorIdempotent = &v
	}
	if overlay.ErrorMaxRetries != nil {
		v := *overlay.ErrorMaxRetries
		out.ErrorMaxRetries = &v
	}
	if overlay.OperationalClassification != "" {
		out.OperationalClassification = overlay.OperationalClassification
	}
	if overlay.RateLimit != "" {
		out.RateLimit = overlay.RateLimit
	}
	if overlay.MaxThroughputRps != nil {
		v := *overlay.MaxThroughputRps
		out.MaxThroughputRps = &v
	}
	if overlay.MaxPayloadBytes != nil {
		v := *overlay.MaxPayloadBytes
		out.MaxPayloadBytes = &v
	}
	if overlay.AvailabilitySlo != "" {
		out.AvailabilitySlo = overlay.AvailabilitySlo
	}
	if overlay.Retention != "" {
		out.Retention = overlay.Retention
	}
	return out
}

func appendUniqueRef(dst []string, val string) []string {
	for _, existing := range dst {
		if existing == val {
			return dst
		}
	}
	return append(dst, val)
}

func cloneFieldContract(fc FieldContract) FieldContract {
	out := fc
	if fc.Nullable != nil {
		v := *fc.Nullable
		out.Nullable = &v
	}
	if fc.Meaning != nil {
		out.Meaning = append(StringOrSlice(nil), fc.Meaning...)
	}
	if fc.SpecsCore != nil {
		out.SpecsCore = append(StringOrSlice(nil), fc.SpecsCore...)
	}
	if fc.ScaleFactor != nil {
		v := *fc.ScaleFactor
		out.ScaleFactor = &v
	}
	if fc.DecimalPlaces != nil {
		v := *fc.DecimalPlaces
		out.DecimalPlaces = &v
	}
	return out
}

func mergeFieldContract(base, overlay FieldContract) FieldContract {
	out := cloneFieldContract(base)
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
		v := *overlay.Nullable
		out.Nullable = &v
	}
	if len(overlay.Meaning) > 0 {
		out.Meaning = append(out.Meaning, overlay.Meaning...)
	}
	if len(overlay.SpecsCore) > 0 {
		out.SpecsCore = append(out.SpecsCore, overlay.SpecsCore...)
	}
	if overlay.ScaleFactor != nil {
		v := *overlay.ScaleFactor
		out.ScaleFactor = &v
	}
	if overlay.CurrencyField != "" {
		out.CurrencyField = overlay.CurrencyField
	}
	if overlay.DecimalPlaces != nil {
		v := *overlay.DecimalPlaces
		out.DecimalPlaces = &v
	}
	if overlay.NumericRep != "" {
		out.NumericRep = overlay.NumericRep
	}
	if overlay.Profile != "" {
		out.Profile = overlay.Profile
	}
	return out
}

// HasData returns true if any semantic contract field is populated.
func (c SemanticContract) HasData() bool {
	return c.ID != "" || c.Cardinality != "" || c.Completeness != "" || c.ZeroValueHandling != "" ||
		c.Ordering != "" || c.OrderingScope != "" || len(c.OrderingPartitionKey) > 0 || c.OrderingMonotonic != nil ||
		c.Units != "" || c.UnitsCurrencyField != "" || c.Rounding != "" ||
		c.Timing != "" || c.TimingMaxLatencyMs != nil || c.TimingSLALatencyMs != nil || c.TimingTimeoutMs != nil ||
		c.Freshness != "" || c.FreshnessWatermarkMs != nil ||
		c.Uniqueness != "" || c.UniquenessScope != "" || c.IdempotencyKey != "" ||
		c.ErrorSemantics != "" || c.ErrorIdempotent != nil || c.Interpretation != "" ||
		c.OperationalClassification != "" || c.RateLimit != "" ||
		c.UnitsScaleFactor != nil || c.PrecisionDecimalPlaces != nil ||
		len(c.Defaults) > 0 || len(c.Fields) > 0 || len(c.Assumptions) > 0 ||
		len(c.Extra) > 0 || len(c.BusinessInvariants) > 0 || len(c.UnknownKeys) > 0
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
