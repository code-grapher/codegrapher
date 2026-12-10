// Package intelligence implements lazy, dependency-freshness-verified
// intelligence nodes and a progressive context compiler over CodeGrapher stores.
package intelligence

import (
	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/openflange"
)

// CompilerVersion is folded into every FreshnessDigest so compiler upgrades
// invalidate cached intelligence artifacts automatically.
const CompilerVersion = "codegrapher-intelligence/v1"

// ResolverVersion is folded into every SnapshotDigest so resolver changes
// invalidate cached intelligence artifacts automatically.
const ResolverVersion = "codegrapher-resolve/v1"

// KnowledgeLayer distinguishes authoritative truth, deterministic graph facts,
// and derived summaries.
type KnowledgeLayer string

const (
	LayerAuthoritativeSpec   KnowledgeLayer = "authoritative_spec"
	LayerDeterministicGraph  KnowledgeLayer = "deterministic_graph"
	LayerDerivedIntelligence KnowledgeLayer = "derived_intelligence"
)

// AuthorityLevel expresses the epistemic authority of a claim or section.
type AuthorityLevel string

const (
	AuthorityAuthoritative AuthorityLevel = "authoritative"
	AuthorityDeterministic AuthorityLevel = "deterministic"
	AuthorityDerived       AuthorityLevel = "derived"
)

// SharingScope bounds who may reuse a compiled intelligence artifact.
// Default is strictly ScopeRepository (private).
type SharingScope string

const (
	ScopeIndividual       SharingScope = "individual"
	ScopeWorkspace        SharingScope = "workspace"
	ScopeRepository       SharingScope = "repository"
	ScopeTeam             SharingScope = "team"
	ScopeOrganization     SharingScope = "organization"
	ScopeSharedGroup      SharingScope = "shared_group"
	ScopePublicCollective SharingScope = "public_collective"
)

// NormalizeSharingScope returns ScopeRepository when scope is empty or invalid.
func NormalizeSharingScope(s SharingScope) SharingScope {
	switch s {
	case ScopeIndividual, ScopeWorkspace, ScopeRepository, ScopeTeam,
		ScopeOrganization, ScopeSharedGroup, ScopePublicCollective:
		return s
	default:
		return ScopeRepository
	}
}

// IsPrivateScope reports whether scope stays within private/organizational bounds.
func IsPrivateScope(s SharingScope) bool {
	switch NormalizeSharingScope(s) {
	case ScopeIndividual, ScopeWorkspace, ScopeRepository, ScopeTeam, ScopeOrganization:
		return true
	default:
		return false
	}
}

// EvidenceRef grounds a claim in a concrete source file, line span, and hash.
type EvidenceRef struct {
	FilePath    string         `json:"filePath"`
	StartLine   int            `json:"startLine,omitempty"`
	EndLine     int            `json:"endLine,omitempty"`
	ContentHash string         `json:"contentHash,omitempty"`
	NodeID      string         `json:"nodeId,omitempty"`
	NodeKind    model.NodeKind `json:"nodeKind,omitempty"`
	Layer       KnowledgeLayer `json:"layer"`
	Excerpt     string         `json:"excerpt,omitempty"`
}

// ContextSection represents one layered section within an intelligence brief.
type ContextSection struct {
	Title        string         `json:"title"`
	Layer        KnowledgeLayer `json:"layer"`
	Authority    AuthorityLevel `json:"authority"`
	Provenance   string         `json:"provenance"`
	Summary      string         `json:"summary"`
	Items        []string       `json:"items,omitempty"`
	EvidenceRefs []EvidenceRef  `json:"evidenceRefs,omitempty"`
}

// IntelligenceNode is a lazily compiled, dependency-tracked knowledge artifact.
type IntelligenceNode struct {
	ID               string            `json:"id"`
	Operation        string            `json:"operation"`
	Target           string            `json:"target"`
	Layer            KnowledgeLayer    `json:"layer"`
	Authority        AuthorityLevel    `json:"authority"`
	Provenance       string            `json:"provenance"`
	SharingScope     SharingScope      `json:"sharingScope"`
	SnapshotDigest   string            `json:"snapshotDigest,omitempty"`
	FreshnessDigest  string            `json:"freshnessDigest"`
	DependencyFiles  []string          `json:"dependencyFiles,omitempty"`
	DependencyHashes map[string]string `json:"-"`
	CompilerVersion  string            `json:"compilerVersion"`
	Summary          string            `json:"summary"`
	Sections         []ContextSection  `json:"sections,omitempty"`
	EvidenceRefs     []EvidenceRef     `json:"evidenceRefs"`
	UncertaintyNotes []string          `json:"uncertaintyNotes,omitempty"`
	ExpandableIDs    []string          `json:"expandableIds,omitempty"`
	CacheHit         bool              `json:"cacheHit"`
	IndexStale       bool              `json:"indexStale,omitempty"`
	CompiledAtMs     int64             `json:"compiledAtMs"`
	ByteSize         int               `json:"byteSize"`
	TokenEstimate    int               `json:"tokenEstimate"`
}

// NodeRef is a compact symbol reference emitted for progressive context loading.
type NodeRef struct {
	ID            string         `json:"id"`
	Kind          model.NodeKind `json:"kind"`
	Name          string         `json:"name"`
	QualifiedName string         `json:"qualifiedName,omitempty"`
	FilePath      string         `json:"filePath"`
	StartLine     int            `json:"startLine,omitempty"`
	EndLine       int            `json:"endLine,omitempty"`
	Signature     string         `json:"signature,omitempty"`
	Language      model.Language `json:"language,omitempty"`
	Layer         KnowledgeLayer `json:"layer"`
}

// EdgeRef describes a typed directed relationship around an expanded node.
type EdgeRef struct {
	Kind       model.EdgeKind `json:"kind"`
	Direction  string         `json:"direction"` // "incoming" | "outgoing"
	Peer       NodeRef        `json:"peer"`
	Line       int            `json:"line,omitempty"`
	Provenance string         `json:"provenance,omitempty"`
}

// SymbolBrief is the compact progressive brief for one code or OpenFlange symbol.
type SymbolBrief struct {
	Node          *IntelligenceNode `json:"node"`
	Symbol        NodeRef           `json:"symbol"`
	Docstring     string            `json:"docstring,omitempty"`
	Callers       []NodeRef         `json:"callers,omitempty"`
	Callees       []NodeRef         `json:"callees,omitempty"`
	TypesTouched  []NodeRef         `json:"typesTouched,omitempty"`
	LinkedSpecs   []NodeRef         `json:"linkedSpecs,omitempty"`
	LinkedFlows   []NodeRef         `json:"linkedFlows,omitempty"`
	LinkedMeaning []NodeRef         `json:"linkedMeaning,omitempty"`
	SourceExcerpt string            `json:"sourceExcerpt,omitempty"`
}

// ComponentBrief summarizes a directory/package component and its boundaries.
type ComponentBrief struct {
	Node            *IntelligenceNode `json:"node"`
	Component       string            `json:"component"`
	FileCount       int               `json:"fileCount"`
	SymbolCount     int               `json:"symbolCount"`
	ExportedSymbols []NodeRef         `json:"exportedSymbols,omitempty"`
	InternalCount   int               `json:"internalCount"`
	InboundDeps     []string          `json:"inboundDeps,omitempty"`
	OutboundDeps    []string          `json:"outboundDeps,omitempty"`
	OpenFlangePipes []NodeRef         `json:"openFlangePipes,omitempty"`
	SpecLinks       []NodeRef         `json:"specLinks,omitempty"`
}

// ComponentSummary is one row inside an ArchitectureBrief.
type ComponentSummary struct {
	Path          string   `json:"path"`
	Languages     []string `json:"languages,omitempty"`
	FileCount     int      `json:"fileCount"`
	SymbolCount   int      `json:"symbolCount"`
	ExportedCount int      `json:"exportedCount"`
	InboundCount  int      `json:"inboundCount"`
	OutboundCount int      `json:"outboundCount"`
}

// ArchitectureBrief provides a repository-wide structural and semantic overview.
type ArchitectureBrief struct {
	Node            *IntelligenceNode  `json:"node"`
	TotalFiles      int                `json:"totalFiles"`
	TotalNodes      int                `json:"totalNodes"`
	TotalEdges      int                `json:"totalEdges"`
	Languages       map[string]int     `json:"languages"`
	Components      []ComponentSummary `json:"components"`
	EntryPoints     []NodeRef          `json:"entryPoints,omitempty"`
	OpenFlangeFlows []NodeRef          `json:"openFlangeFlows,omitempty"`
	SpecFeatures    []NodeRef          `json:"specFeatures,omitempty"`
	MeaningGraphs   []NodeRef          `json:"meaningGraphs,omitempty"`
}

// SemanticChangeLevels organizes impact across the 5 semantic intelligence levels.
type SemanticChangeLevels struct {
	Syntactic   []string                          `json:"syntactic,omitempty"`
	Structural  []NodeRef                         `json:"structural,omitempty"`
	Contractual []openflange.CompatibilityFinding `json:"contractual,omitempty"`
	Behavioral  []NodeRef                         `json:"behavioral,omitempty"`
	Meaning     []NodeRef                         `json:"meaning,omitempty"`
}

// CrossRepoFlowImpact summarizes a federated producer or consumer OpenFlange
// flow relationship verified against an explicitly mapped local checkout.
type CrossRepoFlowImpact struct {
	Direction             string               `json:"direction"`
	Repo                  string               `json:"repo"`
	FilePath              string               `json:"filePath,omitempty"`
	FlowID                string               `json:"flowId,omitempty"`
	MatchedTargets        []string             `json:"matchedTargets,omitempty"`
	PinStatus             federation.PinStatus `json:"pinStatus"`
	EdgesAnalyzed         int                  `json:"edgesAnalyzed,omitempty"`
	Compatible            bool                 `json:"compatible"`
	CriticalBreaks        int                  `json:"criticalBreaks,omitempty"`
	UndeclaredAssumptions int                  `json:"undeclaredAssumptions,omitempty"`
	Diagnostic            string               `json:"diagnostic,omitempty"`
}

// ChangeImpact reports multi-level blast radius for a symbol, file, or flow.
type ChangeImpact struct {
	Node              *IntelligenceNode      `json:"node"`
	Target            string                 `json:"target"`
	Depth             int                    `json:"depth"`
	AppliedDepth      int                    `json:"appliedDepth"`
	TotalAffected     int                    `json:"totalAffected"`
	Truncated         bool                   `json:"truncated,omitempty"`
	DepthLimitReached bool                   `json:"depthLimitReached,omitempty"`
	Alternatives      []NodeRef              `json:"alternatives,omitempty"`
	AffectedNodes     []NodeRef              `json:"affectedNodes,omitempty"`
	AffectedFiles     []string               `json:"affectedFiles,omitempty"`
	AffectedTests     []NodeRef              `json:"affectedTests,omitempty"`
	Levels            SemanticChangeLevels   `json:"levels"`
	CrossRepoFlows    []CrossRepoFlowImpact  `json:"crossRepoFlows,omitempty"`
	PinVerifications  []federation.PinStatus `json:"pinVerifications,omitempty"`
	RiskSummary       string                 `json:"riskSummary"`
}

// TaskContext returns a budget-capped progressive bundle tailored to a task query.
type TaskContext struct {
	Node            *IntelligenceNode `json:"node"`
	Query           string            `json:"query"`
	BudgetTokens    int               `json:"budgetTokens"`
	SelectedSymbols []SymbolBrief     `json:"selectedSymbols,omitempty"`
	RelatedFlows    []NodeRef         `json:"relatedFlows,omitempty"`
	RelatedSpecs    []NodeRef         `json:"relatedSpecs,omitempty"`
	Omitted         []string          `json:"omitted,omitempty"`
}

// ExpandedNode provides deep inspection for an expandable ID surfaced by a brief.
type ExpandedNode struct {
	Node       *IntelligenceNode `json:"node"`
	Target     NodeRef           `json:"target"`
	FullSource string            `json:"fullSource,omitempty"`
	Incoming   []EdgeRef         `json:"incoming,omitempty"`
	Outgoing   []EdgeRef         `json:"outgoing,omitempty"`
	Metadata   map[string]any    `json:"metadata,omitempty"`
}
