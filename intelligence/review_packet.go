package intelligence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	meaning "github.com/meaninggraph/cli/pkg/meaning"
	modelspec "github.com/modelspec-org/cli/pkg/modelspec"
	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/openflange"
	"github.com/specscore/codegrapher/specdoc"
)

const defaultReviewPacketReportPath = ".specscore/rehearse/latest.json"

// ReviewPacketOptions configures GetReviewPacket compilation.
type ReviewPacketOptions struct {
	Target   string `json:"target,omitempty"`
	Depth    int    `json:"depth,omitempty"`
	MaxFiles int    `json:"maxFiles,omitempty"`
}

// ChangedFileDiff describes one file changed between baseRef and headRef.
type ChangedFileDiff struct {
	Status         string         `json:"status"` // A, M, D, R, W (dirty working tree)
	Path           string         `json:"path"`
	OldPath        string         `json:"oldPath,omitempty"`
	Language       model.Language `json:"language,omitempty"`
	Indexed        bool           `json:"indexed"`
	ChangedSymbols []NodeRef      `json:"changedSymbols,omitempty"`
}

// ReviewImpactSummary is Part 1 of the DEC-08 4-part review packet: five-level
// semantic change impact plus explicit S2 static-analysis coverage boundaries.
type ReviewImpactSummary struct {
	Targets            []string             `json:"targets,omitempty"`
	Depth              int                  `json:"depth"`
	Levels             SemanticChangeLevels `json:"levels"`
	AffectedFiles      []string             `json:"affectedFiles,omitempty"`
	AffectedTests      []NodeRef            `json:"affectedTests,omitempty"`
	CoverageBoundaries []string             `json:"coverageBoundaries"`
}

// FlowFileDiff captures an OpenFlange flow/pipe semantic diff between base and head.
type FlowFileDiff struct {
	Path       string                          `json:"path"`
	Status     string                          `json:"status"`
	FlowID     string                          `json:"flowId,omitempty"`
	Provenance string                          `json:"provenance,omitempty"`
	Diff       *openflange.FlowDiffReport      `json:"diff,omitempty"`
	HeadCompat *openflange.CompatibilityReport `json:"headCompat,omitempty"`
	ParseError string                          `json:"parseError,omitempty"`
}

// SpecFileDiff captures a SpecsCore artifact change between base and head.
type SpecFileDiff struct {
	Path         string   `json:"path"`
	Status       string   `json:"status"`
	Kind         string   `json:"kind,omitempty"`
	Slug         string   `json:"slug,omitempty"`
	Title        string   `json:"title,omitempty"`
	BaseStatus   string   `json:"baseStatus,omitempty"`
	HeadStatus   string   `json:"headStatus,omitempty"`
	AddedItems   []string `json:"addedItems,omitempty"`
	RemovedItems []string `json:"removedItems,omitempty"`
	AddedRefs    []string `json:"addedRefs,omitempty"`
	RemovedRefs  []string `json:"removedRefs,omitempty"`
	ParseError   string   `json:"parseError,omitempty"`
}

// MeaningFileDiff captures a MeaningGraph or ModelSpec change between base and head.
type MeaningFileDiff struct {
	Path            string   `json:"path"`
	Status          string   `json:"status"`
	Kind            string   `json:"kind"` // "meaninggraph" | "modelspec"
	Summary         string   `json:"summary"`
	AddedConcepts   []string `json:"addedConcepts,omitempty"`
	RemovedConcepts []string `json:"removedConcepts,omitempty"`
	ChangedConcepts []string `json:"changedConcepts,omitempty"`
	ParseError      string   `json:"parseError,omitempty"`
}

// ReviewContractSummary is Part 2 of the DEC-08 review packet: OpenFlange,
// SpecsCore, MeaningGraph/ModelSpec diffs, and cross-repo federation pins.
type ReviewContractSummary struct {
	FlowDiffs        []FlowFileDiff         `json:"flowDiffs,omitempty"`
	SpecDiffs        []SpecFileDiff         `json:"specDiffs,omitempty"`
	MeaningDiffs     []MeaningFileDiff      `json:"meaningDiffs,omitempty"`
	CrossRepoFlows   []CrossRepoFlowImpact  `json:"crossRepoFlows,omitempty"`
	PinVerifications []federation.PinStatus `json:"pinVerifications,omitempty"`
	Disclaimer       string                 `json:"disclaimer"`
}

// RehearseScenarioStatus reports discovery and provenance-verified execution status
// for one Rehearsal markdown scenario.
type RehearseScenarioStatus struct {
	File              string   `json:"file"`
	Verifies          []string `json:"verifies,omitempty"`
	MatchedBy         []string `json:"matchedBy,omitempty"`
	ReportedStatus    string   `json:"reportedStatus"`
	EffectiveStatus   string   `json:"effectiveStatus"`
	EvidenceClass     string   `json:"evidenceClass,omitempty"`
	EvidenceAuthority string   `json:"evidenceAuthority,omitempty"`
	// Formal is the scenario's reported formal kind ("model" or "conformance"), if any.
	Formal string `json:"formal,omitempty"`
	// Case is the nested "### When" case label; (File, Case) is the identity of
	// a reported row. Empty for a flat scenario.
	Case string `json:"case,omitempty"`
	// Note explains a rule applied to this entry (e.g. no changed-file credit).
	Note string `json:"note,omitempty"`
	// ModelEvidence marks a scenario that is evidence about a formal model
	// (evidence_class model_proved or formal=model). It is listed with its
	// reported status but never counts as code verification.
	ModelEvidence bool `json:"modelEvidence,omitempty"`
	Stale         bool `json:"stale"`
}

// ReviewRehearseSummary is Part 3 of the DEC-08 review packet: Rehearse scenario
// discovery and strict provenance-checked execution status.
type ReviewRehearseSummary struct {
	OverallStatus    string                   `json:"overallStatus"` // "fresh" | "stale" | "missing" | "inconclusive" | "failing"
	ReportPath       string                   `json:"reportPath,omitempty"`
	ReportGitSHA     string                   `json:"reportGitSha,omitempty"`
	ReportGitDirty   bool                     `json:"reportGitDirty,omitempty"`
	ReportStartedAt  string                   `json:"reportStartedAt,omitempty"`
	StalenessReasons []string                 `json:"stalenessReasons,omitempty"`
	DiscoveredFiles  []string                 `json:"discoveredFiles,omitempty"`
	MatchedScenarios []RehearseScenarioStatus `json:"matchedScenarios,omitempty"`
	// ModelEvidenceFiles names matched scenarios that are model evidence, kept
	// separate from code verification.
	ModelEvidenceFiles []string `json:"modelEvidenceFiles,omitempty"`
	// IgnoredReportRows lists report rows whose path did not resolve to a file
	// inside the repository. They match no scenario and affect no verdict.
	IgnoredReportRows []string `json:"ignoredReportRows,omitempty"`
}

// ReviewGapsSummary is Part 4 of the DEC-08 review packet: explicit unknowns,
// unapproved AI findings, implicit assumptions, and verification gaps.
type ReviewGapsSummary struct {
	UnverifiedModifiedFiles  []string  `json:"unverifiedModifiedFiles,omitempty"`
	UnverifiedSymbols        []NodeRef `json:"unverifiedSymbols,omitempty"`
	UnapprovedAIFindings     []string  `json:"unapprovedAiFindings,omitempty"`
	StaticAnalysisBoundaries []string  `json:"staticAnalysisBoundaries"`
	ImplicitAssumptions      []string  `json:"implicitAssumptions,omitempty"`
	RecommendedNextSteps     []string  `json:"recommendedNextSteps"`
}

// ReviewPacket is the DEC-08 4-part risky-change PR review packet.
type ReviewPacket struct {
	Node            *IntelligenceNode     `json:"node"`
	BaseRef         string                `json:"baseRef"`
	HeadRef         string                `json:"headRef"`
	BaseSHA         string                `json:"baseSha"`
	HeadSHA         string                `json:"headSha"`
	GitDirty        bool                  `json:"gitDirty"`
	ChangedFiles    []ChangedFileDiff     `json:"changedFiles"`
	Impact          ReviewImpactSummary   `json:"impact"`
	Contracts       ReviewContractSummary `json:"contracts"`
	Rehearse        ReviewRehearseSummary `json:"rehearse"`
	UnknownsAndGaps ReviewGapsSummary     `json:"unknownsAndGaps"`
}

type rehearseFormalReport struct {
	GitSHA            string              `json:"git_sha"`
	GitDirty          bool                `json:"git_dirty"`
	EvidenceClass     string              `json:"evidence_class,omitempty"`
	EvidenceAuthority string              `json:"evidence_authority,omitempty"`
	Formal            string              `json:"formal,omitempty"`
	ModelEvidence     json.RawMessage     `json:"model_evidence,omitempty"`
	StartedAt         string              `json:"started_at"`
	Scenarios         []rehearseFormalRow `json:"scenarios"`
}

type rehearseFormalRow struct {
	File              string   `json:"file"`
	Status            string   `json:"status"`
	Verifies          []string `json:"verifies"`
	EvidenceClass     string   `json:"evidence_class,omitempty"`
	EvidenceAuthority string   `json:"evidence_authority,omitempty"`
	Formal            string   `json:"formal,omitempty"`
	Case              string   `json:"case,omitempty"`
	// ModelEvidence is the model evidence record of a formal model scenario.
	ModelEvidence json.RawMessage `json:"model_evidence,omitempty"`
	// ConformanceEvidence carries the commit a conformance check ran against.
	ConformanceEvidence *struct {
		Commit string `json:"commit"`
	} `json:"conformance_evidence,omitempty"`
}

type discoveredScenario struct {
	File     string
	Verifies []string
	Body     string
}

var (
	reVerifiesLine = regexp.MustCompile(`(?im)\*\*Verifies:\*\*\s*(.+)$`)
	reBacktickRef  = regexp.MustCompile("`([^`]+)`")
)

// GetReviewPacket compiles the DEC-08 4-part risky-change PR review packet across
// baseRef..headRef using git diffs, CodeGrapher multi-level intelligence,
// OpenFlange/SpecsCore/MeaningGraph contract diffs, federation pin checks, and
// provenance-verified Rehearsal status.
func (c *Compiler) GetReviewPacket(baseRef, headRef string, opts ReviewPacketOptions) (*ReviewPacket, error) {
	if strings.TrimSpace(c.projectRoot) == "" {
		return nil, fmt.Errorf("intelligence: projectRoot is required for GetReviewPacket")
	}
	if strings.TrimSpace(baseRef) == "" {
		baseRef = "HEAD~1"
	}
	if strings.TrimSpace(headRef) == "" {
		headRef = "HEAD"
	}
	if opts.Depth <= 0 {
		opts.Depth = 2
	}
	if opts.Depth > 6 {
		opts.Depth = 6
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = 50
	}

	isRepo, isDirty := inspectGitCleanDirty(c.projectRoot)
	if !isRepo {
		return nil, fmt.Errorf("intelligence: %s is not a git repository", c.projectRoot)
	}

	baseSHA, err := resolveGitCommitRef(c.projectRoot, baseRef)
	if err != nil {
		return nil, fmt.Errorf("intelligence: resolve base ref %q: %w", baseRef, err)
	}
	headSHA, err := resolveGitCommitRef(c.projectRoot, headRef)
	if err != nil {
		return nil, fmt.Errorf("intelligence: resolve head ref %q: %w", headRef, err)
	}
	currentHEAD, _ := resolveGitCommitRef(c.projectRoot, "HEAD")

	fedFP := ""
	if c.federation != nil {
		fedFP = c.federation.Fingerprint()
	}
	// Dispatch: a report with no formal evidence runs origin/main's evaluator and
	// cache code verbatim (v2 key); a formal-aware report uses file identity, one
	// model predicate and no cache (its verdict depends on on-disk identity that
	// no cache key can see).
	reportData, reportErr := readRehearseReport(c.projectRoot)
	formalAware := reportBytesFormalAware(reportData, reportErr)
	var cacheKey string
	if formalAware {
		cacheKey = reviewPacketCacheKey(c.projectRoot, baseSHA, headSHA, currentHEAD, isDirty, fedFP, opts.Depth, opts.Target)
	} else {
		cacheKey = reviewPacketCacheKeyLegacy(baseSHA, headSHA, isDirty, fedFP, opts.Depth, opts.Target)
	}
	obs := c.beginObservation(true)
	skipCache := formalAware
	if !skipCache {
		if cached, ok := c.lookupCachedWithObs(cacheKey, &obs); ok {
			var pkt ReviewPacket
			if err := json.Unmarshal(cached.Payload, &pkt); err == nil {
				pkt.Node = cached.Node
				c.finishObservation(&obs, cacheKey, cached, true)
				return &pkt, nil
			}
		}
	}

	rawDiffs, err := gitDiffNameStatus(c.projectRoot, baseSHA, headSHA)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, fmt.Errorf("intelligence: git diff %s..%s: %w", baseRef, headRef, err)
	}
	if isDirty && headSHA == currentHEAD {
		rawDiffs = mergeWorkingTreeDiffs(c.projectRoot, rawDiffs)
	}

	nodes, edges, files, err := c.snapshotAll()
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	nodesByFile := make(map[string][]model.Node)
	indexedFiles := make(map[string]bool, len(files))
	for _, f := range files {
		indexedFiles[filepath.ToSlash(f.Path)] = true
	}
	for _, n := range nodes {
		fp := filepath.ToSlash(n.FilePath)
		if fp == "" {
			continue
		}
		if n.Kind == model.KindFile || n.Kind == model.KindImport || n.Kind == model.KindParameter || n.Kind == model.KindExport {
			continue
		}
		nodesByFile[fp] = append(nodesByFile[fp], n)
	}
	for fp := range nodesByFile {
		sort.Slice(nodesByFile[fp], func(i, j int) bool {
			if nodesByFile[fp][i].StartLine != nodesByFile[fp][j].StartLine {
				return nodesByFile[fp][i].StartLine < nodesByFile[fp][j].StartLine
			}
			return nodesByFile[fp][i].ID < nodesByFile[fp][j].ID
		})
	}

	changedFiles := make([]ChangedFileDiff, 0, len(rawDiffs))
	depFiles := map[string]struct{}{}
	var unindexedChanged []string
	var unknownLangChanged []string

	for i, d := range rawDiffs {
		if i >= opts.MaxFiles {
			break
		}
		normPath := filepath.ToSlash(d.Path)
		lang := extract.DetectLanguage(normPath)
		fileNodes := nodesByFile[normPath]
		var symRefs []NodeRef
		for _, n := range fileNodes {
			symRefs = append(symRefs, toNodeRef(n))
		}
		isIndexed := indexedFiles[normPath] || len(fileNodes) > 0
		if d.Status != "D" {
			depFiles[normPath] = struct{}{}
			if !isIndexed {
				unindexedChanged = append(unindexedChanged, normPath)
			} else if lang == model.LangUnknown && len(fileNodes) == 0 && !isSpecCandidatePath(normPath) && !isOpenFlangeReviewPath(normPath) {
				unknownLangChanged = append(unknownLangChanged, normPath)
			}
		}
		changedFiles = append(changedFiles, ChangedFileDiff{
			Status:         d.Status,
			Path:           normPath,
			OldPath:        filepath.ToSlash(d.OldPath),
			Language:       lang,
			Indexed:        isIndexed,
			ChangedSymbols: symRefs,
		})
	}

	// Build adjacency for fast 5-level impact aggregation across all changed targets.
	byID := make(map[string]model.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	incoming := map[string][]model.Edge{}
	outgoing := map[string][]model.Edge{}
	for _, e := range edges {
		if e.Kind == model.EdgeContains {
			continue
		}
		incoming[e.Target] = append(incoming[e.Target], e)
		outgoing[e.Source] = append(outgoing[e.Source], e)
	}

	changedLineRanges := gitDiffChangedLineRanges(c.projectRoot, baseSHA, headSHA, isDirty && headSHA == currentHEAD)
	hunkChangedIDs := make(map[string]bool)
	for _, cf := range changedFiles {
		ranges := changedLineRanges[cf.Path]
		for _, n := range nodesByFile[cf.Path] {
			if nodeOverlapsChangedLines(n, ranges) {
				hunkChangedIDs[n.ID] = true
			}
		}
	}

	var targetNodes []model.Node
	var impactTargets []string
	seenTargetID := map[string]bool{}
	addTargetNode := func(n model.Node) {
		if seenTargetID[n.ID] {
			return
		}
		seenTargetID[n.ID] = true
		targetNodes = append(targetNodes, n)
		impactTargets = append(impactTargets, firstNonEmpty(n.QualifiedName, n.Name, n.ID))
	}

	if strings.TrimSpace(opts.Target) != "" {
		sym, err := c.findBestSymbol(opts.Target)
		if err != nil {
			c.finishObservation(&obs, cacheKey, nil, false)
			return nil, err
		}
		if sym != nil {
			addTargetNode(*sym)
		} else {
			impactTargets = append(impactTargets, opts.Target)
		}
	} else {
		var nonTestCands []model.Node
		var testCands []model.Node
		for _, cf := range changedFiles {
			for _, n := range nodesByFile[cf.Path] {
				if !isReviewableRepoSymbol(n) {
					continue
				}
				if isTestSymbol(n) {
					testCands = append(testCands, n)
				} else {
					nonTestCands = append(nonTestCands, n)
				}
			}
		}
		cands := nonTestCands
		if len(cands) == 0 {
			cands = testCands
		}
		sortReviewTargetCandidates(cands, hunkChangedIDs, incoming)
		for _, n := range cands {
			addTargetNode(n)
			if len(targetNodes) >= 25 {
				break
			}
		}
	}

	// Aggregate Part 1 (5-level impact) across targetNodes.
	var levels SemanticChangeLevels
	affectedFileSet := map[string]struct{}{}
	var affectedTestRefs []NodeRef
	var depNodeIDs []string
	var expandIDs []string
	var evidence []EvidenceRef
	var crossRepoFlows []CrossRepoFlowImpact
	var pinVerifications []federation.PinStatus
	localTargetIDs := []string{}
	flowFiles := map[string]struct{}{}
	coverageBoundaries := []string{
		"S2 static-analysis boundary: call/import graph cannot observe dynamic dispatch beyond heuristic interface edges, reflection, closures, or runtime-only consumers.",
		"S2 static-analysis boundary: external runtime state (database contents, environment variables, feature flags, network payloads) is outside static AST scope.",
	}
	if len(rawDiffs) > opts.MaxFiles {
		coverageBoundaries = append(coverageBoundaries, fmt.Sprintf("Diff truncated to %d of %d changed files (MaxFiles=%d); remaining files were not expanded.", opts.MaxFiles, len(rawDiffs), opts.MaxFiles))
	}
	if isDirty {
		coverageBoundaries = append(coverageBoundaries, "Working tree has uncommitted changes; git diff reflects committed base..head plus dirty working-tree paths where applicable.")
	}
	if len(unindexedChanged) > 0 {
		coverageBoundaries = append(coverageBoundaries, fmt.Sprintf("Unindexed modified files (%d) lack CodeGraph AST edges: %s (run `codegrapher sync`).", len(unindexedChanged), strings.Join(unindexedChanged, ", ")))
	}
	if len(unknownLangChanged) > 0 {
		coverageBoundaries = append(coverageBoundaries, fmt.Sprintf("File-level-only files (%d) have no AST symbol extraction: %s.", len(unknownLangChanged), strings.Join(unknownLangChanged, ", ")))
	}

	addPinStatus := func(st federation.PinStatus) {
		for _, existing := range pinVerifications {
			if existing.Repo == st.Repo && existing.ExpectedPin == st.ExpectedPin && existing.Status == st.Status && existing.Reason == st.Reason {
				return
			}
		}
		pinVerifications = append(pinVerifications, st)
	}
	addCrossRepoFlow := func(cf CrossRepoFlowImpact) {
		for _, existing := range crossRepoFlows {
			if existing.Direction == cf.Direction && existing.Repo == cf.Repo && existing.FlowID == cf.FlowID && existing.FilePath == cf.FilePath && existing.PinStatus.Status == cf.PinStatus.Status {
				return
			}
		}
		crossRepoFlows = append(crossRepoFlows, cf)
	}

	var unverifiedSymbols []NodeRef
	var unapprovedAI []string
	var implicitAssumptions []string

	for _, sym := range targetNodes {
		levels.Syntactic = appendUniqueString(levels.Syntactic, fmt.Sprintf("%s %s (%s:%d-%d)", sym.Kind, sym.Name, sym.FilePath, sym.StartLine, sym.EndLine))
		if sym.Signature != "" {
			levels.Syntactic = appendUniqueString(levels.Syntactic, "signature: "+sym.Signature)
		}
		if sym.FilePath != "" {
			affectedFileSet[sym.FilePath] = struct{}{}
			depFiles[sym.FilePath] = struct{}{}
		}
		depNodeIDs = append(depNodeIDs, sym.ID)
		ref, err := c.evidenceForNode(sym)
		if err != nil {
			c.finishObservation(&obs, cacheKey, nil, false)
			return nil, err
		}
		evidence = append(evidence, ref)
		localTargetIDs = append(localTargetIDs, sym.Name, sym.QualifiedName)

		visited := map[string]bool{sym.ID: true}
		frontier := []string{sym.ID}
		symHasTest := isTestSymbol(sym)
		symHasSpec := isSpecKind(sym.Kind)

		for d := 0; d < opts.Depth && len(frontier) > 0; d++ {
			var next []string
			for _, curr := range frontier {
				for _, e := range incoming[curr] {
					if !visited[e.Source] {
						visited[e.Source] = true
						if n, ok := byID[e.Source]; ok {
							ref := toNodeRef(n)
							if n.FilePath != "" {
								affectedFileSet[n.FilePath] = struct{}{}
								depFiles[n.FilePath] = struct{}{}
							}
							depNodeIDs = append(depNodeIDs, n.ID)
							expandIDs = append(expandIDs, n.ID)
							if isTestSymbol(n) {
								symHasTest = true
								affectedTestRefs = appendUniqueRef(affectedTestRefs, ref)
								levels.Behavioral = appendUniqueRef(levels.Behavioral, ref)
							} else if isSpecKind(n.Kind) {
								symHasSpec = true
								levels.Behavioral = appendUniqueRef(levels.Behavioral, ref)
							} else if isMeaningOrModelKind(n.Kind) {
								levels.Meaning = appendUniqueRef(levels.Meaning, ref)
							} else {
								levels.Structural = appendUniqueRef(levels.Structural, ref)
							}
							next = append(next, n.ID)
						}
					}
				}
			}
			frontier = next
		}

		for _, e := range outgoing[sym.ID] {
			if n, ok := byID[e.Target]; ok {
				isFed, _ := n.Metadata["federated"].(bool)
				if pst, ok := pinStatusFromMetadata(n.Metadata["pinVerification"]); ok {
					addPinStatus(pst)
				}
				if !isFed && n.FilePath != "" {
					affectedFileSet[n.FilePath] = struct{}{}
					depFiles[n.FilePath] = struct{}{}
					depNodeIDs = append(depNodeIDs, n.ID)
				}
				if isSpecKind(n.Kind) {
					symHasSpec = true
					levels.Behavioral = appendUniqueRef(levels.Behavioral, toNodeRef(n))
				} else if isMeaningOrModelKind(n.Kind) {
					levels.Meaning = appendUniqueRef(levels.Meaning, toNodeRef(n))
				} else if isOpenFlangeKind(n.Kind) {
					if isFed {
						addCrossRepoFlow(crossRepoFlowFromFederatedNode(n))
					} else if n.FilePath != "" {
						flowFiles[n.FilePath] = struct{}{}
					}
					localTargetIDs = appendOpenFlangeTargetIDs(localTargetIDs, n)
				}
			}
		}

		openFlangeLinks, fedLinks, pinDiags, err := c.crossStoreOpenFlangeLinksDetailed(sym)
		if err != nil {
			c.finishObservation(&obs, cacheKey, nil, false)
			return nil, err
		}
		for _, st := range pinDiags {
			addPinStatus(st)
		}
		for _, fn := range openFlangeLinks {
			if fn.FilePath != "" {
				affectedFileSet[fn.FilePath] = struct{}{}
				depFiles[fn.FilePath] = struct{}{}
				flowFiles[fn.FilePath] = struct{}{}
			}
			depNodeIDs = append(depNodeIDs, fn.ID)
			localTargetIDs = appendOpenFlangeTargetIDs(localTargetIDs, fn)
		}
		for _, fn := range fedLinks {
			if pst, ok := pinStatusFromMetadata(fn.Metadata["pinVerification"]); ok {
				addPinStatus(pst)
			}
			if isOpenFlangeKind(fn.Kind) {
				addCrossRepoFlow(crossRepoFlowFromFederatedNode(fn))
			} else if isSpecKind(fn.Kind) {
				symHasSpec = true
				levels.Behavioral = appendUniqueRef(levels.Behavioral, toNodeRef(fn))
			} else if isMeaningOrModelKind(fn.Kind) {
				levels.Meaning = appendUniqueRef(levels.Meaning, toNodeRef(fn))
			}
		}

		if isOpenFlangeKind(sym.Kind) {
			if sym.FilePath != "" {
				flowFiles[sym.FilePath] = struct{}{}
			}
			localTargetIDs = appendOpenFlangeTargetIDs(localTargetIDs, sym)
		}

		if !symHasSpec && !symHasTest && !isTestSymbol(sym) && !isSpecKind(sym.Kind) {
			unverifiedSymbols = appendUniqueRef(unverifiedSymbols, toNodeRef(sym))
		}
	}

	// Part 2: OpenFlange, SpecsCore, MeaningGraph/ModelSpec diffs between baseSHA and headSHA.
	var flowDiffs []FlowFileDiff
	var specDiffs []SpecFileDiff
	var meaningDiffs []MeaningFileDiff
	var flowUncertainty []string
	var impactedSlugs []string
	var impactedACRefs []string
	var impactedFlowIDs []string

	for _, cf := range changedFiles {
		var baseBytes, headBytes []byte
		var hasBase, hasHead bool
		if cf.Status != "A" && cf.Status != "W" {
			oldP := cf.Path
			if cf.OldPath != "" {
				oldP = cf.OldPath
			}
			if b, ok := readGitBlob(c.projectRoot, baseSHA, oldP); ok {
				baseBytes = b
				hasBase = true
			}
		}
		if cf.Status != "D" {
			if cf.Status == "W" || (isDirty && headSHA == currentHEAD) {
				if disk, ok := c.readRepoFile(cf.Path); ok {
					headBytes = disk
					hasHead = true
				}
			}
			if !hasHead {
				if b, ok := readGitBlob(c.projectRoot, headSHA, cf.Path); ok {
					headBytes = b
					hasHead = true
				}
			}
		}

		switch {
		case isOpenFlangeReviewPath(cf.Path) && (looksLikeOpenFlange(baseBytes) || looksLikeOpenFlange(headBytes)):
			fd := buildFlowFileDiff(cf.Path, cf.Status, baseBytes, hasBase, headBytes, hasHead)
			if fd.FlowID != "" {
				impactedFlowIDs = appendUniqueString(impactedFlowIDs, fd.FlowID)
				localTargetIDs = append(localTargetIDs, fd.FlowID)
			}
			if fd.Provenance == openflange.ProvenanceDiscovered || fd.Provenance == openflange.ProvenanceProposed {
				unapprovedAI = appendUniqueString(unapprovedAI, fmt.Sprintf("OpenFlange %s (%s) has unapproved provenance=%q", cf.Path, fd.FlowID, fd.Provenance))
			}
			if fd.HeadCompat != nil {
				levels.Contractual = append(levels.Contractual, fd.HeadCompat.Findings...)
			}
			if hasHead {
				if doc, derr := openflange.ParseFile(cf.Path, headBytes); derr == nil && doc != nil {
					localTargetIDs = appendOpenFlangeDocTargetIDs(localTargetIDs, doc)
					c.analyzeOpenFlangeDocFederation(doc, addPinStatus, &crossRepoFlows, &levels, &flowUncertainty)
				}
			}
			flowDiffs = append(flowDiffs, fd)

		case isSpecCandidatePath(cf.Path) && (hasBase || hasHead):
			sd := buildSpecFileDiff(cf.Path, cf.Status, baseBytes, hasBase, headBytes, hasHead)
			if sd.Slug != "" {
				impactedSlugs = appendUniqueString(impactedSlugs, sd.Slug)
			}
			specDiffs = append(specDiffs, sd)

		case isMeaningOrModelPath(cf.Path):
			md := buildMeaningFileDiff(cf.Path, cf.Status, baseBytes, hasBase, headBytes, hasHead)
			meaningDiffs = append(meaningDiffs, md)
		}
	}

	// Analyze touched (unchanged) local OpenFlange flows referenced by changed symbols.
	for _, fp := range sortedKeys(flowFiles) {
		alreadyInDiff := false
		for _, fd := range flowDiffs {
			if fd.Path == fp {
				alreadyInDiff = true
				break
			}
		}
		if alreadyInDiff {
			continue
		}
		data, ok := c.readRepoFile(fp)
		if !ok {
			continue
		}
		doc, derr := openflange.ParseFile(fp, data)
		if derr != nil || doc == nil {
			continue
		}
		localTargetIDs = appendOpenFlangeDocTargetIDs(localTargetIDs, doc)
		if doc.ID != "" {
			impactedFlowIDs = appendUniqueString(impactedFlowIDs, doc.ID)
		}
		if doc.Flow != nil {
			rep := openflange.AnalyzeFlowCompatibility(doc.Flow)
			levels.Contractual = append(levels.Contractual, rep.Findings...)
		}
		c.analyzeOpenFlangeDocFederation(doc, addPinStatus, &crossRepoFlows, &levels, &flowUncertainty)
	}

	// Federated inbound cross-repo consumer flows.
	if c.federation != nil && c.projectRoot != "" {
		localRepoID, localHEAD := c.federation.RepoIdentityForDir(c.projectRoot)
		if localRepoID != "" {
			consumers := c.federation.FindConsumerFlows(localRepoID, localHEAD, dedupeStrings(localTargetIDs))
			for _, m := range consumers {
				addPinStatus(m.PinStatus)
				cf := CrossRepoFlowImpact{
					Direction:      "inbound_consumer",
					Repo:           m.Repo,
					FilePath:       m.FilePath,
					FlowID:         m.FlowID,
					MatchedTargets: m.MatchedTargets,
					PinStatus:      m.PinStatus,
				}
				if m.PinStatus.Status == federation.StatusVerified && m.Compat != nil {
					cf.EdgesAnalyzed = m.Compat.EdgesAnalyzed
					cf.Compatible = m.Compat.Compatible
					cf.CriticalBreaks = m.Compat.CriticalBreaks
					cf.UndeclaredAssumptions = m.Compat.UndeclaredAssumptions
					for _, f := range m.Compat.Findings {
						prefixed := f
						prefixed.ID = fmt.Sprintf("%s/%s:%s", m.Repo, m.FlowID, f.ID)
						prefixed.Message = fmt.Sprintf("[%s flow %s] %s", m.Repo, m.FlowID, f.Message)
						levels.Contractual = append(levels.Contractual, prefixed)
					}
				} else if m.PinStatus.Status != federation.StatusVerified {
					cf.Diagnostic = m.PinStatus.Reason
					if m.PinStatus.Reason != "" {
						flowUncertainty = appendUniqueString(flowUncertainty, m.PinStatus.Reason)
					}
					levels.Contractual = append(levels.Contractual, openflange.CompatibilityFinding{
						ID:        fmt.Sprintf("federation_pin:%s:%s", m.Repo, m.FlowID),
						Severity:  openflange.SeverityUncertain,
						Dimension: "federation_pin",
						Message:   m.PinStatus.Reason,
					})
				}
				addCrossRepoFlow(cf)
			}
		}
	}

	for _, f := range levels.Contractual {
		if f.Severity == openflange.SeverityWarningAssumption {
			implicitAssumptions = appendUniqueString(implicitAssumptions, f.Message)
		}
	}
	for _, pst := range pinVerifications {
		if pst.Status != federation.StatusVerified {
			msg := fmt.Sprintf("Federation pin %s (%s): %s", pst.Repo, pst.Status, firstNonEmpty(pst.Reason, pst.ExpectedPin))
			implicitAssumptions = appendUniqueString(implicitAssumptions, msg)
			coverageBoundaries = appendUniqueString(coverageBoundaries, msg)
		}
	}
	for _, msg := range flowUncertainty {
		coverageBoundaries = appendUniqueString(coverageBoundaries, msg)
	}

	// Collect behavioral AC refs & feature slugs from impacted nodes.
	for _, ref := range levels.Behavioral {
		if ref.Layer == LayerAuthoritativeSpec {
			if ref.Name != "" {
				impactedACRefs = appendUniqueString(impactedACRefs, ref.Name)
			}
			if ref.QualifiedName != "" {
				impactedACRefs = appendUniqueString(impactedACRefs, ref.QualifiedName)
			}
			if slug := featureSlugFromSpecPath(ref.FilePath); slug != "" {
				impactedSlugs = appendUniqueString(impactedSlugs, slug)
			}
		}
	}

	// Part 3: Rehearse scenario discovery & verification status.
	discovered := discoverRehearseScenarios(c.projectRoot)
	for _, sc := range discovered {
		depFiles[sc.File] = struct{}{}
	}
	depFiles[defaultReviewPacketReportPath] = struct{}{}

	rehearseSummary, rehearseUnapproved := evaluateRehearseStatusEntry(
		c.projectRoot,
		reportData, reportErr,
		headSHA,
		currentHEAD,
		isDirty,
		discovered,
		changedFiles,
		impactedSlugs,
		impactedACRefs,
		impactedFlowIDs,
	)
	for _, msg := range rehearseUnapproved {
		unapprovedAI = appendUniqueString(unapprovedAI, msg)
	}

	// Part 4: Unverified modified files & recommended next steps.
	verifiedFiles := map[string]bool{}
	if rehearseSummary.OverallStatus == "fresh" {
		for _, ms := range rehearseSummary.MatchedScenarios {
			if ms.EffectiveStatus == "pass" {
				for _, mb := range ms.MatchedBy {
					if strings.HasPrefix(mb, "file:") {
						verifiedFiles[strings.TrimPrefix(mb, "file:")] = true
					}
				}
			}
		}
	}
	var unverifiedFiles []string
	for _, cf := range changedFiles {
		if cf.Status == "D" || isTestFilePath(cf.Path) {
			continue
		}
		if verifiedFiles[cf.Path] {
			continue
		}
		unverifiedFiles = append(unverifiedFiles, cf.Path)
	}

	sortNodeRefs(affectedTestRefs)
	sortNodeRefs(levels.Structural)
	sortNodeRefs(levels.Behavioral)
	sortNodeRefs(levels.Meaning)
	sortNodeRefs(unverifiedSymbols)
	affectedFiles := sortedKeys(affectedFileSet)

	// The report's dependency hash and staleness describe the bytes this
	// verdict was computed from, never a second read of the file; the format
	// (disk/store suffix, IndexStale) is main's.
	depHashes, depList, indexStale, err := c.resolveDependencyHashesCaptured(depFiles, map[string]*capturedDisk{
		defaultReviewPacketReportPath: {data: reportData, err: reportErr},
	})
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	if indexStale {
		coverageBoundaries = appendUniqueString(coverageBoundaries, "Disk content differs from CodeGraph index for one or more dependency files; run `codegrapher sync` before relying on static graph edges.")
	}

	targetHint := selectRecommendedImpactTarget(opts.Target, targetNodes, hunkChangedIDs, incoming)
	nextSteps := buildRecommendedNextSteps(baseRef, headRef, indexStale, targetHint, rehearseSummary, pinVerifications, unapprovedAI)

	snap := c.computeSnapshotDigest()
	digest := computeFreshnessDigest("GetReviewPacket", cacheKey, snap, depHashes, depNodeIDs)

	var uncertaintyNotes []string
	uncertaintyNotes = append(uncertaintyNotes, coverageBoundaries...)
	for _, sr := range rehearseSummary.StalenessReasons {
		uncertaintyNotes = appendUniqueString(uncertaintyNotes, "Rehearsal: "+sr)
	}
	uncertaintyNotes = dedupeStrings(uncertaintyNotes)

	summary := fmt.Sprintf("review %s..%s (%d files changed): %d structural, %d contractual, %d behavioral, %d meaning; rehearse=%s (%d matched)",
		shortSHA(baseSHA), shortSHA(headSHA), len(changedFiles),
		len(levels.Structural), len(levels.Contractual), len(levels.Behavioral), len(levels.Meaning),
		rehearseSummary.OverallStatus, len(rehearseSummary.MatchedScenarios))

	node := &IntelligenceNode{
		ID:               "intel:review-packet:" + shortHash(cacheKey),
		Operation:        "GetReviewPacket",
		Target:           fmt.Sprintf("%s..%s", baseRef, headRef),
		Layer:            LayerDerivedIntelligence,
		Authority:        AuthorityDerived,
		Provenance:       "codegrapher_compiler",
		SharingScope:     c.sharingScope,
		SnapshotDigest:   snap,
		FreshnessDigest:  digest,
		DependencyFiles:  depList,
		DependencyHashes: depHashes,
		CompilerVersion:  CompilerVersion,
		Summary:          summary,
		EvidenceRefs:     dedupeEvidenceRefs(evidence),
		UncertaintyNotes: uncertaintyNotes,
		ExpandableIDs:    dedupeStrings(expandIDs),
		IndexStale:       indexStale,
		CompiledAtMs:     c.now(),
	}

	pkt := &ReviewPacket{
		Node:         node,
		BaseRef:      baseRef,
		HeadRef:      headRef,
		BaseSHA:      baseSHA,
		HeadSHA:      headSHA,
		GitDirty:     isDirty,
		ChangedFiles: changedFiles,
		Impact: ReviewImpactSummary{
			Targets:            impactTargets,
			Depth:              opts.Depth,
			Levels:             levels,
			AffectedFiles:      affectedFiles,
			AffectedTests:      affectedTestRefs,
			CoverageBoundaries: coverageBoundaries,
		},
		Contracts: ReviewContractSummary{
			FlowDiffs:        flowDiffs,
			SpecDiffs:        specDiffs,
			MeaningDiffs:     meaningDiffs,
			CrossRepoFlows:   crossRepoFlows,
			PinVerifications: pinVerifications,
			Disclaimer:       openflange.StaticAnalysisDisclaimer,
		},
		Rehearse: rehearseSummary,
		UnknownsAndGaps: ReviewGapsSummary{
			UnverifiedModifiedFiles:  unverifiedFiles,
			UnverifiedSymbols:        unverifiedSymbols,
			UnapprovedAIFindings:     unapprovedAI,
			StaticAnalysisBoundaries: coverageBoundaries,
			ImplicitAssumptions:      implicitAssumptions,
			RecommendedNextSteps:     nextSteps,
		},
	}

	finalizeNodeSize(node, pkt)
	entry, err := c.buildCachedEntry(cacheKey, "GetReviewPacket", node, pkt)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	cachedPut := false
	if !indexStale && !hasUnverifiedPins(pinVerifications) && entry != nil && !skipCache {
		c.remember(cacheKey, entry)
		cachedPut = true
	}
	c.finishObservation(&obs, cacheKey, entry, cachedPut)
	return pkt, nil
}

// readRehearseReport reads latest.json exactly once per request; dispatch,
// cache choice and evaluation all use these bytes.
func readRehearseReport(projectRoot string) ([]byte, error) {
	return os.ReadFile(filepath.Join(projectRoot, filepath.FromSlash(defaultReviewPacketReportPath)))
}

// reportBytesFormalAware is the dispatch predicate. Only JSON that is invalid
// at the syntax level (or not an object) goes to legacy, as on origin/main; any
// other decode problem fails closed to the formal path. Numbers are kept as
// json.Number so a valid number can never fail the probe, and keys match
// case-insensitively exactly as Go's struct decoder does; two keys that differ
// only in case make the report formal-aware.
//
// True if, at report level or in any row: a "formal" key is present and neither
// null nor the empty string, a "model_evidence" key is present and non-null, or
// evidence_class / evidence_authority equals model_proved.
func reportBytesFormalAware(data []byte, readErr error) bool {
	if readErr != nil || !json.Valid(data) {
		return false
	}
	if reportHasDuplicateKeys(data) {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var any0 any
	if dec.Decode(&any0) != nil {
		return true // valid JSON the probe cannot read: fail closed
	}
	top, ok := any0.(map[string]any)
	if !ok {
		return false
	}
	// lookup returns the values of every key that equals name case-insensitively.
	lookup := func(m map[string]any, name string) []any {
		var out []any
		for k, v := range m {
			if strings.EqualFold(k, name) {
				out = append(out, v)
			}
		}
		return out
	}
	marked := func(m map[string]any) bool {
		for _, name := range []string{"formal", "model_evidence", "evidence_class", "evidence_authority", "scenarios"} {
			if len(lookup(m, name)) > 1 {
				return true // case-only duplicates: fail closed
			}
		}
		for _, v := range lookup(m, "formal") {
			if v != nil && v != "" {
				return true
			}
		}
		for _, v := range lookup(m, "model_evidence") {
			if v != nil {
				return true
			}
		}
		for _, name := range []string{"evidence_class", "evidence_authority"} {
			for _, v := range lookup(m, name) {
				if str, ok := v.(string); ok && str == modelProvedToken {
					return true
				}
			}
		}
		return false
	}
	if marked(top) {
		return true
	}
	for _, v := range lookup(top, "scenarios") {
		rows, _ := v.([]any)
		for _, r := range rows {
			if m, ok := r.(map[string]any); ok && marked(m) {
				return true
			}
		}
	}
	return false
}

// reportHasDuplicateKeys reports whether the report object or any scenario row
// repeats a key, compared case-insensitively as Go's struct decoder does (the
// last spelling silently wins there, which can erase a model marker). Only the
// report object and its rows are checked; nested values are skipped.
func reportHasDuplicateKeys(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	dup := false
	// The input is valid JSON (checked by the caller), so token errors cannot
	// occur; any that did would simply end the walk.
	next := func() json.Token {
		t, _ := dec.Token()
		return t
	}
	// skip consumes the rest of a value whose first token t is already read.
	var skip func(t json.Token)
	skip = func(t json.Token) {
		d, ok := t.(json.Delim)
		if !ok {
			return
		}
		for dec.More() {
			if d == '{' {
				next() // key
			}
			skip(next())
		}
		next() // closing delimiter
	}
	// object walks one object whose '{' is read; onValue consumes each value.
	object := func(onValue func(key string, first json.Token)) {
		// Pairwise EqualFold applies the same simple folding (long s, Kelvin
		// sign) as encoding/json's field matching.
		var seen []string
		for dec.More() {
			key, _ := next().(string)
			for _, k := range seen {
				if strings.EqualFold(k, key) {
					dup = true
				}
			}
			seen = append(seen, key)
			onValue(key, next())
		}
		next() // closing }
	}
	if next() != json.Delim('{') {
		return false
	}
	object(func(key string, v json.Token) {
		if !strings.EqualFold(key, "scenarios") || v != json.Delim('[') {
			skip(v)
			return
		}
		for dec.More() {
			rt := next()
			if rt != json.Delim('{') {
				skip(rt)
				continue
			}
			object(func(_ string, first json.Token) { skip(first) })
		}
		next() // closing ]
	})
	return dup
}

// evaluateRehearseStatusEntry is the single entry point used by GetReviewPacket.
func evaluateRehearseStatusEntry(
	projectRoot string,
	reportData []byte, reportErr error,
	headSHA, currentHEAD string,
	worktreeDirty bool,
	discovered []discoveredScenario,
	changedFiles []ChangedFileDiff,
	impactedSlugs, impactedACRefs, impactedFlowIDs []string,
) (ReviewRehearseSummary, []string) {
	if reportBytesFormalAware(reportData, reportErr) {
		return evaluateRehearseStatus(projectRoot, reportData, reportErr, headSHA, currentHEAD, worktreeDirty, discovered, changedFiles, impactedSlugs, impactedACRefs, impactedFlowIDs)
	}
	return evaluateRehearseStatusLegacy(projectRoot, reportData, reportErr, headSHA, currentHEAD, worktreeDirty, discovered, changedFiles, impactedSlugs, impactedACRefs, impactedFlowIDs)
}

// resolveRepoRoot is the one root resolution used by the cache key and the
// report evaluator: absolute, symlinks followed.
func resolveRepoRoot(projectRoot string) (string, error) {
	abs, err := filepath.Abs(projectRoot)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// repoRootID identifies the absolute, symlink-resolved repository root: the
// report-path validation depends on it, so cached verdicts are per root.
func repoRootID(projectRoot string) string {
	root, err := resolveRepoRoot(projectRoot)
	if err != nil {
		root = projectRoot
	}
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:8])
}

func reviewPacketCacheKey(projectRoot, baseSHA, headSHA, currentHEAD string, dirty bool, fedFP string, depth int, target string) string {
	dirtyTag := "clean"
	if dirty {
		dirtyTag = "dirty"
	}
	if fedFP == "" {
		fedFP = "none"
	}
	return fmt.Sprintf("review-packet:v5:%s:%s:cur-%s:root-%s:%s:%s:%d:%s", baseSHA, headSHA, currentHEAD, repoRootID(projectRoot), dirtyTag, fedFP, depth, strings.TrimSpace(target))
}

func (c *Compiler) reviewPacketNeighborhoodDigest(cacheKey string) string {
	h := sha256.New()
	h.Write([]byte(cacheKey))
	h.Write([]byte{'\n'})
	for _, sc := range discoverRehearseScenarios(c.projectRoot) {
		h.Write([]byte("scenario:" + sc.File))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

type rawGitDiff struct {
	Status  string
	Path    string
	OldPath string
}

func resolveGitCommitRef(projectRoot, ref string) (string, error) {
	cmd := exec.Command("git", "-C", projectRoot, "rev-parse", "--verify", ref+"^{commit}")
	out, err := cmd.Output()
	if err != nil {
		// Allow empty tree hash directly if passed.
		cmd2 := exec.Command("git", "-C", projectRoot, "rev-parse", "--verify", ref)
		out2, err2 := cmd2.Output()
		if err2 != nil {
			return "", fmt.Errorf("git rev-parse %s: %w", ref, err)
		}
		return strings.TrimSpace(string(out2)), nil
	}
	return strings.TrimSpace(string(out)), nil
}

func gitDiffNameStatus(projectRoot, baseSHA, headSHA string) ([]rawGitDiff, error) {
	cmd := exec.Command("git", "-C", projectRoot, "diff", "--name-status", "-M", "-z", baseSHA, headSHA)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseGitNameStatusZ(out), nil
}

func parseGitNameStatusZ(data []byte) []rawGitDiff {
	if len(data) == 0 {
		return nil
	}
	tokens := bytes.Split(data, []byte{0})
	var diffs []rawGitDiff
	for i := 0; i < len(tokens); {
		status := string(tokens[i])
		i++
		if status == "" || i >= len(tokens) {
			break
		}
		code := status[:1]
		if (code == "R" || code == "C") && i+1 < len(tokens) {
			oldP := string(tokens[i])
			newP := string(tokens[i+1])
			i += 2
			diffs = append(diffs, rawGitDiff{Status: code, OldPath: oldP, Path: newP})
		} else {
			p := string(tokens[i])
			i++
			diffs = append(diffs, rawGitDiff{Status: code, Path: p})
		}
	}
	return diffs
}

func mergeWorkingTreeDiffs(projectRoot string, committed []rawGitDiff) []rawGitDiff {
	cmd := exec.Command("git", "-C", projectRoot, "status", "--porcelain", "-z")
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return committed
	}
	seen := make(map[string]bool, len(committed))
	for _, d := range committed {
		seen[filepath.ToSlash(d.Path)] = true
	}
	merged := append([]rawGitDiff(nil), committed...)
	entries := bytes.Split(out, []byte{0})
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		if len(entry) < 4 {
			continue
		}
		code := string(entry[:2])
		p := filepath.ToSlash(string(entry[3:]))
		if strings.HasPrefix(code, "R") || strings.HasPrefix(code, "C") {
			i++ // skip rename source entry
		}
		if p == "" || strings.HasPrefix(p, ".codegraph/") || strings.HasPrefix(p, ".specscore/rehearse/") {
			continue
		}
		if !seen[p] {
			seen[p] = true
			merged = append(merged, rawGitDiff{Status: "W", Path: p})
		}
	}
	return merged
}

func readGitBlob(projectRoot, sha, relPath string) ([]byte, bool) {
	if projectRoot == "" || sha == "" || relPath == "" {
		return nil, false
	}
	cmd := exec.Command("git", "-C", projectRoot, "show", sha+":"+filepath.ToSlash(relPath))
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	return out, true
}

func isOpenFlangeReviewPath(rel string) bool {
	base := filepath.Base(filepath.FromSlash(rel))
	if base == "OPENFLANGE.md" || strings.HasSuffix(base, ".openflange.md") || base == "pipeline.yaml" {
		return true
	}
	ext := strings.ToLower(filepath.Ext(base))
	return ext == ".yaml" || ext == ".yml"
}

func looksLikeOpenFlange(data []byte) bool {
	return bytes.Contains(data, []byte("openflange.org/"))
}

func isSpecCandidatePath(rel string) bool {
	norm := filepath.ToSlash(rel)
	return (strings.HasPrefix(norm, "spec/") || strings.Contains(norm, "/spec/")) && strings.HasSuffix(strings.ToLower(norm), ".md")
}

func isMeaningOrModelPath(rel string) bool {
	base := filepath.Base(filepath.FromSlash(rel))
	return strings.HasSuffix(base, meaning.FileSuffix) || modelspec.IsModelFile(base)
}

func buildFlowFileDiff(path, status string, baseBytes []byte, hasBase bool, headBytes []byte, hasHead bool) FlowFileDiff {
	fd := FlowFileDiff{
		Path:   path,
		Status: status,
	}
	var baseDoc, headDoc *openflange.Document
	var errs []string
	if hasBase {
		d, err := openflange.ParseFile(path, baseBytes)
		if err != nil {
			errs = append(errs, "base: "+err.Error())
		} else {
			baseDoc = d
			fd.FlowID = firstNonEmpty(fd.FlowID, d.ID)
		}
	}
	if hasHead {
		d, err := openflange.ParseFile(path, headBytes)
		if err != nil {
			errs = append(errs, "head: "+err.Error())
		} else {
			headDoc = d
			fd.FlowID = firstNonEmpty(d.ID, fd.FlowID)
			fd.Provenance = d.Provenance
		}
	}
	if len(errs) > 0 {
		fd.ParseError = strings.Join(errs, "; ")
	}
	if headDoc != nil && headDoc.Flow != nil {
		fd.HeadCompat = openflange.AnalyzeFlowCompatibility(headDoc.Flow)
	}
	var baseFlow, headFlow *openflange.FlowDocument
	if baseDoc != nil {
		baseFlow = baseDoc.Flow
	}
	if headDoc != nil {
		headFlow = headDoc.Flow
	}
	if baseFlow != nil || headFlow != nil {
		fd.Diff = openflange.CompareFlows(baseFlow, headFlow)
	}
	return fd
}

func buildSpecFileDiff(path, status string, baseBytes []byte, hasBase bool, headBytes []byte, hasHead bool) SpecFileDiff {
	sd := SpecFileDiff{
		Path:   path,
		Status: status,
	}
	var baseDoc, headDoc *specdoc.Doc
	var errs []string
	if hasBase {
		d, err := specdoc.ParseContent(path, baseBytes)
		if err != nil {
			errs = append(errs, "base: "+err.Error())
		} else {
			baseDoc = d
			sd.Kind = string(d.Kind)
			sd.Slug = d.Slug
			sd.Title = d.Title
			sd.BaseStatus = d.Status
		}
	}
	if hasHead {
		d, err := specdoc.ParseContent(path, headBytes)
		if err != nil {
			errs = append(errs, "head: "+err.Error())
		} else {
			headDoc = d
			sd.Kind = string(d.Kind)
			sd.Slug = firstNonEmpty(d.Slug, sd.Slug)
			sd.Title = firstNonEmpty(d.Title, sd.Title)
			sd.HeadStatus = d.Status
		}
	}
	if len(errs) > 0 {
		sd.ParseError = strings.Join(errs, "; ")
	}
	sd.AddedItems, sd.RemovedItems = diffStringSets(specItemLabels(baseDoc), specItemLabels(headDoc))
	sd.AddedRefs, sd.RemovedRefs = diffStringSets(specRefLabels(baseDoc), specRefLabels(headDoc))
	return sd
}

func specItemLabels(d *specdoc.Doc) []string {
	if d == nil {
		return nil
	}
	out := make([]string, 0, len(d.Items))
	for _, it := range d.Items {
		out = append(out, firstNonEmpty(it.ID, it.Title))
	}
	return out
}

func specRefLabels(d *specdoc.Doc) []string {
	if d == nil {
		return nil
	}
	out := make([]string, 0, len(d.Refs))
	for _, r := range d.Refs {
		out = append(out, r.Kind+":"+r.Target)
	}
	return out
}

func buildMeaningFileDiff(path, status string, baseBytes []byte, hasBase bool, headBytes []byte, hasHead bool) MeaningFileDiff {
	base := filepath.Base(filepath.FromSlash(path))
	kind := "meaninggraph"
	if modelspec.IsModelFile(base) {
		kind = "modelspec"
	}
	md := MeaningFileDiff{
		Path:   path,
		Status: status,
		Kind:   kind,
	}
	if kind == "meaninggraph" {
		baseConcepts := extractMeaningConceptDigests(baseBytes, hasBase)
		headConcepts := extractMeaningConceptDigests(headBytes, hasHead)
		for k, hv := range headConcepts {
			if bv, ok := baseConcepts[k]; !ok {
				md.AddedConcepts = append(md.AddedConcepts, k)
			} else if bv != hv {
				md.ChangedConcepts = append(md.ChangedConcepts, k)
			}
		}
		for k := range baseConcepts {
			if _, ok := headConcepts[k]; !ok {
				md.RemovedConcepts = append(md.RemovedConcepts, k)
			}
		}
		sort.Strings(md.AddedConcepts)
		sort.Strings(md.RemovedConcepts)
		sort.Strings(md.ChangedConcepts)
		md.Summary = fmt.Sprintf("meaninggraph %s: +%d -%d ~%d concepts", path, len(md.AddedConcepts), len(md.RemovedConcepts), len(md.ChangedConcepts))
		return md
	}

	baseEnts := extractModelSpecEntityDigests(baseBytes, hasBase)
	headEnts := extractModelSpecEntityDigests(headBytes, hasHead)
	for k, hv := range headEnts {
		if bv, ok := baseEnts[k]; !ok {
			md.AddedConcepts = append(md.AddedConcepts, k)
		} else if bv != hv {
			md.ChangedConcepts = append(md.ChangedConcepts, k)
		}
	}
	for k := range baseEnts {
		if _, ok := headEnts[k]; !ok {
			md.RemovedConcepts = append(md.RemovedConcepts, k)
		}
	}
	sort.Strings(md.AddedConcepts)
	sort.Strings(md.RemovedConcepts)
	sort.Strings(md.ChangedConcepts)
	md.Summary = fmt.Sprintf("modelspec %s: +%d -%d ~%d entities", path, len(md.AddedConcepts), len(md.RemovedConcepts), len(md.ChangedConcepts))
	return md
}

func extractMeaningConceptDigests(data []byte, ok bool) map[string]string {
	out := map[string]string{}
	if !ok || len(data) == 0 {
		return out
	}
	tmpDir, err := os.MkdirTemp("", "cg-meaning-*")
	if err != nil {
		return out
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	tmpPath := filepath.Join(tmpDir, "doc.meaning.yaml")
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return out
	}
	g, err := meaning.LoadFiles(meaning.OSFS{}, []string{tmpPath})
	if err != nil || g == nil {
		return out
	}
	for id, entry := range g.Concepts {
		raw, _ := json.Marshal(entry.Concept)
		out[id] = sha256HexString(string(raw))
	}
	return out
}

func extractModelSpecEntityDigests(data []byte, ok bool) map[string]string {
	out := map[string]string{}
	if !ok || len(data) == 0 {
		return out
	}
	tmpDir, err := os.MkdirTemp("", "cg-modelspec-*")
	if err != nil {
		return out
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	tmpPath := filepath.Join(tmpDir, "model.modelspec.hcl")
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		tmpPath = filepath.Join(tmpDir, "model.modelspec.json")
	}
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return out
	}
	mods, _, err := modelspec.Load(modelspec.OSFS{}, []modelspec.Source{{Path: tmpPath, Abs: tmpPath}}, nil)
	if err != nil {
		return out
	}
	for _, m := range mods {
		if m == nil {
			continue
		}
		for _, c := range m.Concepts {
			if c == nil {
				continue
			}
			raw, _ := json.Marshal(c)
			out[string(c.Kind)+":"+c.Name] = sha256HexString(string(raw))
		}
	}
	return out
}

// statInsideRoot resolves a report row's path against the repository root,
// follows symlinks, and returns its file info only when the resolved real path
// lies inside the symlink-resolved root. Anything unresolvable or outside fails.
func statInsideRoot(rootReal string, rootErr error, file string) (os.FileInfo, bool) {
	if rootErr != nil || file == "" {
		return nil, false
	}
	p := filepath.FromSlash(file)
	if !filepath.IsAbs(p) {
		// Raw concatenation, no Clean/Join: ".." must apply after symlinks, as
		// the OS does.
		p = rootReal + string(filepath.Separator) + p
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, false
	}
	rel, err := filepath.Rel(rootReal, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, false
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, false
	}
	return info, true
}

func discoverRehearseScenarios(projectRoot string) []discoveredScenario {
	if projectRoot == "" {
		return nil
	}
	var out []discoveredScenario
	seen := map[string]bool{}

	scanTree := func(rootDir string, requireTestsParent bool) {
		if _, err := os.Stat(rootDir); err != nil {
			return
		}
		_ = filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == ".codegraph" || name == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			base := d.Name()
			if !strings.HasSuffix(strings.ToLower(base), ".md") || strings.EqualFold(base, "README.md") {
				return nil
			}
			rel, rerr := filepath.Rel(projectRoot, path)
			if rerr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if requireTestsParent && !strings.Contains(relSlash, "/_tests/") {
				return nil
			}
			if seen[relSlash] {
				return nil
			}
			seen[relSlash] = true
			data, rerr := os.ReadFile(path)
			if rerr != nil {
				return nil
			}
			body := string(data)
			out = append(out, discoveredScenario{
				File:     relSlash,
				Verifies: parseScenarioVerifies(body),
				Body:     body,
			})
			return nil
		})
	}

	scanTree(filepath.Join(projectRoot, "spec", "features"), true)
	scanTree(filepath.Join(projectRoot, "rehearse"), false)

	sort.Slice(out, func(i, j int) bool {
		return out[i].File < out[j].File
	})
	return out
}

func parseScenarioVerifies(body string) []string {
	var refs []string
	for _, m := range reVerifiesLine.FindAllStringSubmatch(body, -1) {
		if len(m) < 2 {
			continue
		}
		line := strings.TrimSpace(m[1])
		btMatches := reBacktickRef.FindAllStringSubmatch(line, -1)
		if len(btMatches) > 0 {
			for _, bm := range btMatches {
				if len(bm) >= 2 && strings.TrimSpace(bm[1]) != "" {
					refs = appendUniqueString(refs, strings.TrimSpace(bm[1]))
				}
			}
			continue
		}
		for part := range strings.SplitSeq(line, ",") {
			trimmed := strings.TrimSpace(strings.Trim(part, "`"))
			if trimmed != "" {
				refs = appendUniqueString(refs, trimmed)
			}
		}
	}
	return refs
}

func evaluateRehearseStatus(
	projectRoot string,
	reportData []byte, reportErr error,
	headSHA, currentHEAD string,
	worktreeDirty bool,
	discovered []discoveredScenario,
	changedFiles []ChangedFileDiff,
	impactedSlugs, impactedACRefs, impactedFlowIDs []string,
) (ReviewRehearseSummary, []string) {
	discoveredPaths := make([]string, 0, len(discovered))
	for _, sc := range discovered {
		discoveredPaths = append(discoveredPaths, sc.File)
	}

	summary := ReviewRehearseSummary{
		OverallStatus:   "missing",
		DiscoveredFiles: discoveredPaths,
	}

	var matched []discoveredScenario
	matchedByMap := map[string][]string{}
	for _, sc := range discovered {
		var reasons []string
		for _, v := range sc.Verifies {
			for _, slug := range impactedSlugs {
				if strings.Contains(v, slug) {
					reasons = appendUniqueString(reasons, "slug:"+slug)
				}
			}
			for _, ac := range impactedACRefs {
				if strings.Contains(v, ac) || strings.HasSuffix(v, "#"+ac) {
					reasons = appendUniqueString(reasons, "ac:"+ac)
				}
			}
		}
		for _, slug := range impactedSlugs {
			if strings.Contains(sc.File, "/"+slug+"/_tests/") {
				reasons = appendUniqueString(reasons, "feature_dir:"+slug)
			}
		}
		for _, fid := range impactedFlowIDs {
			if fid != "" && strings.Contains(sc.Body, fid) {
				reasons = appendUniqueString(reasons, "flow:"+fid)
			}
		}
		for _, cf := range changedFiles {
			if cf.Path != "" && (sc.File == cf.Path || strings.Contains(sc.Body, cf.Path)) {
				reasons = appendUniqueString(reasons, "file:"+cf.Path)
			}
		}
		if len(reasons) > 0 {
			matched = append(matched, sc)
			matchedByMap[sc.File] = reasons
		}
	}

	data, err := reportData, reportErr
	var report *rehearseFormalReport
	var staleness []string
	var unapprovedAI []string
	reportKind := evidenceCode

	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			staleness = append(staleness, "missing_report (.specscore/rehearse/latest.json not found)")
		} else {
			summary.OverallStatus = "inconclusive"
			staleness = append(staleness, fmt.Sprintf("unreadable_report (%v)", err))
		}
	} else {
		summary.ReportPath = defaultReviewPacketReportPath
		var rep rehearseFormalReport
		if reportHasDuplicateKeys(data) {
			// Deliberate difference from origin/main for hand-edited reports:
			// Go's decoder keeps the last of repeated (case-insensitive) keys,
			// which can erase a model marker, so such a report fails closed.
			summary.OverallStatus = "inconclusive"
			staleness = append(staleness, "duplicate_report_keys (a key repeats in the report or a scenario row)")
		} else if uerr := json.Unmarshal(data, &rep); uerr != nil {
			summary.OverallStatus = "inconclusive"
			staleness = append(staleness, fmt.Sprintf("invalid_report_json (%v)", uerr))
		} else {
			report = &rep
			summary.ReportGitSHA = rep.GitSHA
			summary.ReportGitDirty = rep.GitDirty
			summary.ReportStartedAt = rep.StartedAt

			if rep.GitDirty {
				staleness = append(staleness, "recorded_from_dirty_worktree (git_dirty=true)")
			}
			if worktreeDirty {
				staleness = append(staleness, "worktree_dirty (current working tree has uncommitted edits)")
			}
			if rep.GitSHA == "" {
				staleness = append(staleness, "missing_report_git_sha")
			} else if currentHEAD == "" {
				staleness = append(staleness, "unknown_current_head")
			} else if rep.GitSHA != currentHEAD {
				staleness = append(staleness, fmt.Sprintf("head_advanced (report=%s current=%s)", shortSHA(rep.GitSHA), shortSHA(currentHEAD)))
			}
			if headSHA != "" && currentHEAD != "" && headSHA != currentHEAD {
				staleness = append(staleness, fmt.Sprintf("head_ref_not_current_head (target=%s current=%s)", shortSHA(headSHA), shortSHA(currentHEAD)))
			}
			if isUnapprovedEvidence(rep.EvidenceClass, rep.EvidenceAuthority) {
				msg := fmt.Sprintf("Rehearsal report %s uses unapproved evidence (class=%q authority=%q)", defaultReviewPacketReportPath, rep.EvidenceClass, rep.EvidenceAuthority)
				unapprovedAI = append(unapprovedAI, msg)
				staleness = append(staleness, "unapproved_ai_inferred_evidence")
			}
			reportKind = classifyEvidence(rep.EvidenceClass, rep.EvidenceAuthority, rep.Formal)
			if hasModelRecord(rep.ModelEvidence) {
				reportKind = evidenceModel
			}
			if reportKind == evidenceModel || reportKind == evidenceUnknown {
				staleness = append(staleness, fmt.Sprintf("report_evidence_not_code_verification (class=%q authority=%q formal=%q)", rep.EvidenceClass, rep.EvidenceAuthority, rep.Formal))
			}
		}
	}

	// Rows and discovered scenarios are matched by on-disk file identity
	// (os.SameFile after symlink resolution), never by path string: this covers
	// case aliases, symlinks, "./", ".." and root spellings, and keeps distinct
	// files distinct on case-sensitive filesystems.
	type identifiedRow struct {
		info os.FileInfo
		row  rehearseFormalRow
	}
	var identified []identifiedRow
	var badRowPaths []string
	var unmatchedModelRows []string
	var unplacedFailRows []string // failing rows that cannot be placed in the root
	var staleCommitRows []string  // conformance rows recorded at another commit
	// Resolve the root once: absolute, symlinks followed.
	rootReal, rootErr := resolveRepoRoot(projectRoot)
	var discoveredInfos []os.FileInfo
	for _, sc := range discovered {
		if info, err := os.Stat(filepath.Join(rootReal, filepath.FromSlash(sc.File))); err == nil {
			discoveredInfos = append(discoveredInfos, info)
		}
	}
	if report != nil {
		for _, sr := range report.Scenarios {
			// A row with no evidence fields of its own inherits the report-level
			// fields so the report can never launder it into code evidence.
			if sr.EvidenceClass == "" && sr.EvidenceAuthority == "" && sr.Formal == "" && !hasModelEvidenceRecord(sr) {
				sr.EvidenceClass, sr.EvidenceAuthority, sr.Formal, sr.ModelEvidence = report.EvidenceClass, report.EvidenceAuthority, report.Formal, report.ModelEvidence
			}
			if ce := sr.ConformanceEvidence; ce != nil && ce.Commit != "" && report.GitSHA != "" && ce.Commit != report.GitSHA {
				staleCommitRows = append(staleCommitRows, fmt.Sprintf("%s@%s", sr.File, shortSHA(ce.Commit)))
			}
			info, ok := statInsideRoot(rootReal, rootErr, sr.File)
			if !ok {
				badRowPaths = append(badRowPaths, sr.File)
				if sr.Status == "fail" {
					unplacedFailRows = append(unplacedFailRows, sr.File)
				}
				if rowHasFormalMarker(sr) {
					unmatchedModelRows = append(unmatchedModelRows, sr.File)
				}
				continue
			}
			identified = append(identified, identifiedRow{info: info, row: sr})
			if rowHasFormalMarker(sr) {
				found := false
				for _, di := range discoveredInfos {
					if os.SameFile(di, info) {
						found = true
						break
					}
				}
				if !found {
					unmatchedModelRows = append(unmatchedModelRows, sr.File)
				}
			}
		}
	}
	rowsFor := func(sc discoveredScenario) []rehearseFormalRow {
		scInfo, err := os.Stat(filepath.Join(rootReal, filepath.FromSlash(sc.File)))
		if err != nil {
			return nil
		}
		var out []rehearseFormalRow
		for _, ir := range identified {
			if os.SameFile(scInfo, ir.info) {
				out = append(out, ir.row)
			}
		}
		return out
	}

	isReportStale := len(staleness) > 0
	anyFail := false
	anyMissingScenario := false
	anyUnapprovedScenario := false

	rowKind := rowKindOf

	for _, sc := range matched {
		base := RehearseScenarioStatus{
			File:      sc.File,
			Verifies:  sc.Verifies,
			MatchedBy: matchedByMap[sc.File],
		}
		// Row identity is (file, case): one row per nested "### When" case.
		// Only true duplicates of the same (file, case) are conflicts.
		var caseOrder []string
		byCase := map[string][]rehearseFormalRow{}
		for _, row := range rowsFor(sc) {
			if _, seen := byCase[row.Case]; !seen {
				caseOrder = append(caseOrder, row.Case)
			}
			byCase[row.Case] = append(byCase[row.Case], row)
		}
		// Rows are never reduced on the formal path: every row is a distinct
		// execution of one run, so all of them count and the worst verdict wins.
		if len(caseOrder) == 0 {
			item := base
			anyMissingScenario = true
			item.ReportedStatus = "missing"
			item.EffectiveStatus = "unrun"
			item.Stale = isReportStale
			summary.MatchedScenarios = append(summary.MatchedScenarios, item)
			continue
		}
		fileModel := fileHasModelRow(rowsFor(sc))
		if fileModel {
			summary.ModelEvidenceFiles = appendUniqueString(summary.ModelEvidenceFiles, sc.File)
		}
		for _, cs := range caseOrder {
			rows := byCase[cs]
			sr := rows[0]
			for _, row := range rows[1:] {
				if rowWorse(row, sr) {
					sr = row
				}
			}
			// The code verdict must show the failing code row whenever one exists.
			for _, row := range rows {
				if rowKind(row) == evidenceCode && row.Status == "fail" {
					sr = row
					break
				}
			}
			item := base
			item.Case = cs
			item.ReportedStatus = sr.Status
			item.EvidenceClass = sr.EvidenceClass
			item.EvidenceAuthority = sr.EvidenceAuthority
			item.Formal = sr.Formal
			if len(item.Verifies) == 0 && len(sr.Verifies) > 0 {
				item.Verifies = sr.Verifies
			}
			kind := rowKind(sr)
			if rowIsModel(sr) {
				item.ModelEvidence = true
			}
			hasModelRow, hasCodeRow := false, false
			for _, row := range rows {
				if rowIsModel(row) {
					hasModelRow = true
				} else if rowKind(row) == evidenceCode {
					hasCodeRow = true
				}
			}
			if hasModelRow && hasCodeRow {
				// Conflicting duplicate rows for one (file, case): fail closed.
				anyMissingScenario = true
			}
			for _, row := range rows {
				rk := rowKind(row)
				switch {
				case rk == evidenceUnapproved:
					anyUnapprovedScenario = true
					unapprovedAI = appendUniqueString(unapprovedAI, fmt.Sprintf("Rehearsal scenario %s uses unapproved evidence (class=%q authority=%q)", sc.File, row.EvidenceClass, row.EvidenceAuthority))
				case rk == evidenceUnknown:
					anyMissingScenario = true
				case rk == evidenceCode && !isReportStale:
					if row.Status == "fail" {
						anyFail = true
					} else if row.Status != "pass" {
						anyMissingScenario = true
					}
				}
			}
			switch {
			case kind == evidenceUnapproved:
				item.Stale = true
				item.EffectiveStatus = "inconclusive (unapproved_ai_evidence)"
			case kind == evidenceModel:
				item.ModelEvidence = true
				item.Stale = isReportStale
				item.EffectiveStatus = "model evidence, not code verification"
			case kind == evidenceUnknown:
				item.Stale = true
				item.EffectiveStatus = "inconclusive (unknown_evidence_class)"
			case isReportStale:
				item.Stale = true
				item.EffectiveStatus = sr.Status + " (stale)"
			default:
				item.EffectiveStatus = sr.Status
			}
			summary.MatchedScenarios = append(summary.MatchedScenarios, item)
		}
	}
	// One place, after matching and before the verdict: a scenario file with any
	// model row gets no match credit of any kind (file, flow, Verifies, ...). Its
	// code rows can still make the packet failing or missing, never fresh.
	codeCount := 0 // entries that may earn credit
	for i := range summary.MatchedScenarios {
		ms := &summary.MatchedScenarios[i]
		if slices.Contains(summary.ModelEvidenceFiles, ms.File) {
			ms.MatchedBy = nil
			ms.Note = noChangedFileCreditNote
		} else {
			codeCount++
		}
	}
	if len(unmatchedModelRows) > 0 {
		// A model-marked row that matches no discovered scenario by file identity
		// cannot be ignored: the model evidence it carries may belong to a file
		// we cannot see. Fail closed. Ordinary unmatched rows stay ignored.
		anyMissingScenario = true
		staleness = append(staleness, fmt.Sprintf("model_row_matches_no_discovered_scenario (%s)", strings.Join(unmatchedModelRows, ", ")))
	}
	if len(unplacedFailRows) > 0 {
		// A failing row that cannot be placed or resolved can never be ignored.
		anyMissingScenario = true
		staleness = append(staleness, fmt.Sprintf("failing_row_not_placed_in_repository (%s)", strings.Join(unplacedFailRows, ", ")))
	}
	if len(staleCommitRows) > 0 {
		// A conformance result recorded at another commit says nothing about this one.
		anyMissingScenario = true
		staleness = append(staleness, fmt.Sprintf("conformance_commit_differs_from_report (%s)", strings.Join(staleCommitRows, ", ")))
	}
	if len(badRowPaths) > 0 {
		// A row that cannot be resolved inside the repository can never be the
		// same file as a discovered scenario, so it cannot credit or taint
		// anything. It is ignored (as before) and only noted, non-blocking.
		summary.IgnoredReportRows = badRowPaths
	}
	if len(summary.ModelEvidenceFiles) > 0 && codeCount == 0 {
		// Every matched scenario is model-only: no code evidence at all.
		anyMissingScenario = true
		staleness = append(staleness, "model_evidence_only_no_code_verification")
	}

	switch {
	case report == nil:
		if summary.OverallStatus != "inconclusive" {
			summary.OverallStatus = "missing"
		}
	case anyFail:
		summary.OverallStatus = "failing"
	case isReportStale:
		// Distinguish dirty/advanced SHA staleness vs unapproved/missing SHA inconclusiveness.
		if slices.Contains(staleness, "missing_report_git_sha") || slices.Contains(staleness, "unknown_current_head") || slices.Contains(staleness, "unapproved_ai_inferred_evidence") || reportKind == evidenceModel || reportKind == evidenceUnknown {
			summary.OverallStatus = "inconclusive"
		} else {
			summary.OverallStatus = "stale"
		}
	case anyUnapprovedScenario:
		summary.OverallStatus = "inconclusive"
	case len(unmatchedModelRows) > 0, len(unplacedFailRows) > 0, len(staleCommitRows) > 0:
		summary.OverallStatus = "inconclusive"
	case len(matched) == 0:
		staleness = append(staleness, "no_matched_rehearse_scenarios")
		summary.OverallStatus = "missing"
	case anyMissingScenario:
		staleness = append(staleness, "matched_scenario_not_verified_pass")
		summary.OverallStatus = "inconclusive"
	default:
		summary.OverallStatus = "fresh"
	}

	summary.StalenessReasons = staleness
	return summary, unapprovedAI
}

func hasUnverifiedPins(pins []federation.PinStatus) bool {
	for _, p := range pins {
		if p.Status != "" && p.Status != federation.StatusVerified {
			return true
		}
	}
	return false
}

type evidenceKind int

const (
	evidenceCode evidenceKind = iota
	evidenceUnapproved
	evidenceModel
	evidenceUnknown
)

// The CLI emits two vocabularies. evidence_class holds epistemic classes;
// evidence_authority holds CCI classes. Each field is checked against its own
// closed set. The empty value is legacy and counts as ordinary evidence.
var (
	codeEvidenceClasses = map[string]bool{
		"": true, "verification_evidence": true, "deterministic_fact": true,
		"observed_runtime": true, "authoritative_spec": true,
	}
	codeEvidenceAuthorities = map[string]bool{
		"": true, "deterministically_verified": true, "empirically_attested": true,
		"runtime_observed": true,
	}
)

func classifyEvidenceField(value string, code map[string]bool, unapproved ...string) evidenceKind {
	switch {
	case slices.Contains(unapproved, value):
		return evidenceUnapproved
	case isModelMarker(value, "", "", false):
		return evidenceModel
	case !code[value]:
		return evidenceUnknown
	}
	return evidenceCode
}

// classifyEvidence takes the worst of the class and authority verdicts
// (unapproved, then unknown, then model, then code); formal=model alone also
// means model. Model evidence is about a formal model, never the
// implementation; unknown values fail closed.
func classifyEvidence(evidenceClass, evidenceAuthority, formal string) evidenceKind {
	if isModelMarker(evidenceClass, evidenceAuthority, formal, false) {
		return evidenceModel
	}
	return worstEvidence(
		classifyEvidenceField(evidenceClass, codeEvidenceClasses, "ai_inferred"),
		classifyEvidenceField(evidenceAuthority, codeEvidenceAuthorities, "discovered_candidate", "proposed_unapproved"),
		formalKind(formal),
	)
}

// formalKind accepts only empty, "model" and "conformance"; any other value
// fails closed.
// rowWorse reports whether scenario row a must win over b when a report holds
// several rows for one file: the worst classification wins, then the worst
// status (anything other than pass beats pass). Rows never erase each other.
func rowWorse(a, b rehearseFormalRow) bool {
	ka := rowKindOf(a)
	kb := rowKindOf(b)
	if ka != kb {
		return worstEvidence(ka, kb) == ka
	}
	return a.Status != "pass" && b.Status == "pass"
}

func fileHasModelRow(rows []rehearseFormalRow) bool {
	for _, r := range rows {
		if rowIsModel(r) {
			return true
		}
	}
	return false
}

// rowHasFormalMarker is true for any row that carries formal evidence of any
// kind, recognised or malformed: a non-empty formal, a model_evidence record, or
// a model_proved class or authority. An unresolved or unmatched row with such a
// marker fails closed.
func rowHasFormalMarker(r rehearseFormalRow) bool {
	return r.Formal != "" || hasModelEvidenceRecord(r) || r.EvidenceClass == modelProvedToken || r.EvidenceAuthority == modelProvedToken
}

// hasModelEvidenceRecord reports whether the row carries a model_evidence record.
func hasModelEvidenceRecord(r rehearseFormalRow) bool { return hasModelRecord(r.ModelEvidence) }

func hasModelRecord(raw json.RawMessage) bool {
	m := strings.TrimSpace(string(raw))
	return m != "" && m != "null"
}

// isModelMarker is THE model predicate: formal=model, a model_evidence record,
// or a class or authority of model_proved. proposed_unapproved alone is not
// model. Every classifier goes through it.
func isModelMarker(class, authority, formal string, record bool) bool {
	return formal == modelFormalValue || record || class == modelProvedToken || authority == modelProvedToken
}

const (
	modelProvedToken = "model_proved"
	modelFormalValue = "model"
)

// rowIsModel applies the model predicate to a report row (report-level fields
// are already inherited onto rows with none of their own).
func rowIsModel(r rehearseFormalRow) bool {
	return isModelMarker(r.EvidenceClass, r.EvidenceAuthority, r.Formal, hasModelEvidenceRecord(r))
}

// rowKindOf classifies one row. A model row is always evidenceModel: it never
// contributes a code pass, a code fail or a missing verdict.
func rowKindOf(r rehearseFormalRow) evidenceKind {
	if rowIsModel(r) {
		return evidenceModel
	}
	return classifyEvidence(r.EvidenceClass, r.EvidenceAuthority, r.Formal)
}

// noChangedFileCreditNote is shown on every entry of a scenario file that has
// any model row: such a file earns no match credit of any kind.
const noChangedFileCreditNote = "model case present: no match credit from this file"

// mdCodeSpan renders s as a Markdown code span whose fence is longer than any
// backtick run inside s.
func mdCodeSpan(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	pad := ""
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		pad = " "
	}
	return fence + pad + s + pad + fence
}

func formalKind(formal string) evidenceKind {
	switch {
	case isModelMarker("", "", formal, false):
		return evidenceModel
	case formal == "" || formal == "conformance":
		return evidenceCode
	}
	return evidenceUnknown
}

func worstEvidence(kinds ...evidenceKind) evidenceKind {
	rank := map[evidenceKind]int{evidenceCode: 0, evidenceModel: 1, evidenceUnknown: 2, evidenceUnapproved: 3}
	worst := evidenceCode
	for _, k := range kinds {
		if rank[k] > rank[worst] {
			worst = k
		}
	}
	return worst
}

func isUnapprovedEvidence(evidenceClass, evidenceAuthority string) bool {
	if evidenceClass == "ai_inferred" {
		return true
	}
	return evidenceAuthority == "discovered_candidate" || evidenceAuthority == "proposed_unapproved"
}

type lineRange struct {
	start int
	end   int
}

// gitDiffChangedLineRanges parses unified diff hunk headers into 1-based new-file line ranges per path.
func gitDiffChangedLineRanges(projectRoot, baseSHA, headSHA string, includeWorkingTree bool) map[string][]lineRange {
	args := []string{"-C", projectRoot, "-c", "core.quotePath=false", "diff", "-U0", "--no-color", baseSHA}
	if !includeWorkingTree {
		args = append(args, headSHA)
	}
	out, err := exec.Command("git", args...).Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	ranges := make(map[string][]lineRange)
	var curPath string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "+++ ") {
			p := strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
			if p == "/dev/null" {
				curPath = ""
				continue
			}
			curPath = filepath.ToSlash(strings.TrimPrefix(p, "b/"))
			continue
		}
		if curPath == "" || !strings.HasPrefix(line, "@@ ") {
			continue
		}
		if r, ok := parseUnifiedHunkNewRange(line); ok {
			ranges[curPath] = append(ranges[curPath], r)
		}
	}
	return ranges
}

func parseUnifiedHunkNewRange(hunkHeader string) (lineRange, bool) {
	// Format: @@ -oldStart[,oldCount] +newStart[,newCount] @@...
	plusIdx := strings.Index(hunkHeader, " +")
	if plusIdx < 0 {
		return lineRange{}, false
	}
	rest := hunkHeader[plusIdx+2:]
	endIdx := strings.IndexAny(rest, " @")
	if endIdx >= 0 {
		rest = rest[:endIdx]
	}
	startStr, countStr, hasComma := strings.Cut(rest, ",")
	start, err := strconv.Atoi(startStr)
	if err != nil {
		return lineRange{}, false
	}
	count := 1
	if hasComma {
		count, err = strconv.Atoi(countStr)
		if err != nil {
			return lineRange{}, false
		}
	}
	if count <= 0 {
		if start < 1 {
			start = 1
		}
		return lineRange{start: start, end: start + 1}, true
	}
	if start < 1 {
		start = 1
	}
	return lineRange{start: start, end: start + count - 1}, true
}

func nodeOverlapsChangedLines(n model.Node, ranges []lineRange) bool {
	if len(ranges) == 0 || n.StartLine <= 0 {
		return false
	}
	nodeEnd := n.EndLine
	if nodeEnd < n.StartLine {
		nodeEnd = n.StartLine
	}
	for _, r := range ranges {
		if n.StartLine <= r.end && nodeEnd >= r.start {
			return true
		}
	}
	return false
}

// isReviewableRepoSymbol returns true when n is an addressable repository declaration suitable for blast-radius targeting.
func isReviewableRepoSymbol(n model.Node) bool {
	if strings.TrimSpace(n.FilePath) == "" {
		return false
	}
	switch n.Kind {
	case model.KindFile, model.KindImport, model.KindParameter, model.KindExport:
		return false
	}
	return strings.TrimSpace(firstNonEmpty(n.QualifiedName, n.Name)) != ""
}

func reviewTargetPriority(n model.Node) int {
	switch n.Kind {
	case model.KindFunction, model.KindMethod, model.KindClass, model.KindStruct,
		model.KindInterface, model.KindTrait, model.KindProtocol, model.KindComponent,
		model.KindRoute, model.KindFlow, model.KindFlowPipe, model.KindFlowPort, model.KindFlowContract:
		return 0
	case model.KindModule, model.KindNamespace, model.KindExport:
		return 2
	default:
		return 1
	}
}

func lessReviewTargetCandidate(a, b model.Node, hunkChangedIDs map[string]bool, incoming map[string][]model.Edge) bool {
	aTest, bTest := isTestSymbol(a), isTestSymbol(b)
	if aTest != bTest {
		return !aTest
	}
	aHunk, bHunk := hunkChangedIDs[a.ID], hunkChangedIDs[b.ID]
	if aHunk != bHunk {
		return aHunk
	}
	aPri, bPri := reviewTargetPriority(a), reviewTargetPriority(b)
	if aPri != bPri {
		return aPri < bPri
	}
	aIn, bIn := len(incoming[a.ID]), len(incoming[b.ID])
	if aIn != bIn {
		return aIn > bIn
	}
	if a.IsExported != b.IsExported {
		return a.IsExported
	}
	aPath, bPath := filepath.ToSlash(a.FilePath), filepath.ToSlash(b.FilePath)
	if aPath != bPath {
		return aPath < bPath
	}
	if a.StartLine != b.StartLine {
		return a.StartLine < b.StartLine
	}
	return a.ID < b.ID
}

func sortReviewTargetCandidates(cands []model.Node, hunkChangedIDs map[string]bool, incoming map[string][]model.Edge) {
	sort.SliceStable(cands, func(i, j int) bool {
		return lessReviewTargetCandidate(cands[i], cands[j], hunkChangedIDs, incoming)
	})
}

func shellQuoteIfNeeded(s string) string {
	if !strings.ContainsAny(s, " \t\n") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func selectRecommendedImpactTarget(
	explicitTarget string,
	targetNodes []model.Node,
	hunkChangedIDs map[string]bool,
	incoming map[string][]model.Edge,
) string {
	if trimmed := strings.TrimSpace(explicitTarget); trimmed != "" {
		return shellQuoteIfNeeded(trimmed)
	}
	var best *model.Node
	for i := range targetNodes {
		cand := targetNodes[i]
		if !isReviewableRepoSymbol(cand) {
			continue
		}
		if best == nil || lessReviewTargetCandidate(cand, *best, hunkChangedIDs, incoming) {
			c := cand
			best = &c
		}
	}
	if best == nil {
		return "<target>"
	}
	token := strings.TrimSpace(firstNonEmpty(best.QualifiedName, best.Name, best.ID))
	if token == "" {
		return "<target>"
	}
	return shellQuoteIfNeeded(token)
}

func buildRecommendedNextSteps(
	baseRef, headRef string,
	indexStale bool,
	targetHint string,
	rehearse ReviewRehearseSummary,
	pins []federation.PinStatus,
	unapprovedAI []string,
) []string {
	var steps []string
	if indexStale {
		steps = append(steps, "codegrapher sync")
	}
	if strings.TrimSpace(targetHint) == "" {
		targetHint = "<target>"
	}
	if len(rehearse.MatchedScenarios) > 0 {
		var files []string
		for _, ms := range rehearse.MatchedScenarios {
			files = appendUniqueString(files, ms.File)
		}
		steps = append(steps, fmt.Sprintf("specscore rehearse run --compare %s..%s %s", baseRef, headRef, strings.Join(files, " ")))
	}
	steps = append(steps, fmt.Sprintf("codegrapher intel impact %s --format json > impact.json && specscore rehearse run --compare %s..%s --affected impact.json", targetHint, baseRef, headRef))
	if len(rehearse.DiscoveredFiles) == 0 || len(rehearse.MatchedScenarios) == 0 {
		steps = append(steps, "specscore rehearse new <feature-slug>#ac:<ac-slug>")
	}
	for _, pst := range pins {
		switch pst.Status {
		case federation.StatusInconclusiveOffline:
			steps = appendUniqueString(steps, fmt.Sprintf("Re-run with --repos %s=/path/to/checkout to verify cross-repo pin %s", pst.Repo, pst.ExpectedPin))
		case federation.StatusPinMismatch:
			steps = appendUniqueString(steps, fmt.Sprintf("Align %s checkout (HEAD=%s) or update pinned ?ref=%s", pst.Repo, shortSHA(pst.ActualHEAD), shortSHA(pst.ExpectedPin)))
		}
	}
	if len(unapprovedAI) > 0 {
		steps = append(steps, "Review and explicitly approve or reject unapproved AI-inferred/discovered findings before merging")
	}
	return steps
}

func diffStringSets(base, head []string) (added, removed []string) {
	baseSet := make(map[string]bool, len(base))
	headSet := make(map[string]bool, len(head))
	for _, s := range base {
		if s != "" {
			baseSet[s] = true
		}
	}
	for _, s := range head {
		if s != "" {
			headSet[s] = true
		}
	}
	for s := range headSet {
		if !baseSet[s] {
			added = append(added, s)
		}
	}
	for s := range baseSet {
		if !headSet[s] {
			removed = append(removed, s)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func featureSlugFromSpecPath(relPath string) string {
	norm := filepath.ToSlash(relPath)
	const marker = "spec/features/"
	idx := strings.Index(norm, marker)
	if idx < 0 {
		return ""
	}
	rest := norm[idx+len(marker):]
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		return ""
	}
	return parts[0]
}

func isTestFilePath(relPath string) bool {
	p := filepath.ToSlash(relPath)
	return strings.HasSuffix(p, "_test.go") || strings.Contains(p, ".test.") || strings.HasSuffix(p, "_test.py") || strings.Contains(p, "/_tests/")
}

func shortSHA(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}

func dedupeEvidenceRefs(refs []EvidenceRef) []EvidenceRef {
	seen := make(map[string]bool, len(refs))
	var out []EvidenceRef
	for _, r := range refs {
		key := fmt.Sprintf("%s:%d:%d:%s", r.FilePath, r.StartLine, r.EndLine, r.NodeID)
		if !seen[key] {
			seen[key] = true
			out = append(out, r)
		}
	}
	return out
}

// FormatReviewPacketMarkdown renders the 4-part DEC-08 review packet as human-readable Markdown.
func FormatReviewPacketMarkdown(p *ReviewPacket) string {
	if p == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Risky-Change PR Review Packet (`%s`..`%s`)\n\n", p.BaseRef, p.HeadRef)
	fmt.Fprintf(&b, "- **Commits:** `%s` .. `%s` (dirty=`%t`)\n", shortSHA(p.BaseSHA), shortSHA(p.HeadSHA), p.GitDirty)
	if p.Node != nil {
		fmt.Fprintf(&b, "- **Layer / Authority:** `%s` / `%s` | **CacheHit:** `%t` | **IndexStale:** `%t`\n", p.Node.Layer, p.Node.Authority, p.Node.CacheHit, p.Node.IndexStale)
		fmt.Fprintf(&b, "- **FreshnessDigest:** `%s`\n", p.Node.FreshnessDigest)
	}
	fmt.Fprintf(&b, "- **Changed Files:** %d\n\n", len(p.ChangedFiles))

	b.WriteString("## 1. Five-Level Change Impact & S2 Coverage Boundaries\n\n")
	fmt.Fprintf(&b, "- **Syntactic:** %d\n", len(p.Impact.Levels.Syntactic))
	fmt.Fprintf(&b, "- **Structural:** %d\n", len(p.Impact.Levels.Structural))
	fmt.Fprintf(&b, "- **Contractual:** %d\n", len(p.Impact.Levels.Contractual))
	fmt.Fprintf(&b, "- **Behavioral:** %d (tests=%d)\n", len(p.Impact.Levels.Behavioral), len(p.Impact.AffectedTests))
	fmt.Fprintf(&b, "- **Meaning:** %d\n", len(p.Impact.Levels.Meaning))
	fmt.Fprintf(&b, "- **Affected Files:** %d\n\n", len(p.Impact.AffectedFiles))
	b.WriteString("### S2 Coverage & Static-Analysis Boundaries\n")
	for _, cb := range p.Impact.CoverageBoundaries {
		fmt.Fprintf(&b, "- %s\n", cb)
	}
	b.WriteString("\n")

	b.WriteString("## 2. OpenFlange / SpecsCore / MeaningGraph Contract & Flow Diffs\n\n")
	fmt.Fprintf(&b, "- **Flow Diffs:** %d | **Spec Diffs:** %d | **Meaning/Model Diffs:** %d\n", len(p.Contracts.FlowDiffs), len(p.Contracts.SpecDiffs), len(p.Contracts.MeaningDiffs))
	fmt.Fprintf(&b, "- **Cross-Repo Flows:** %d | **Federation Pin Checks:** %d\n", len(p.Contracts.CrossRepoFlows), len(p.Contracts.PinVerifications))
	for _, fd := range p.Contracts.FlowDiffs {
		verdict := "parsed"
		if fd.Diff != nil {
			verdict = fd.Diff.Verdict
		}
		fmt.Fprintf(&b, "- Flow `%s` (%s): status=%s verdict=%s\n", fd.Path, fd.FlowID, fd.Status, verdict)
	}
	for _, sd := range p.Contracts.SpecDiffs {
		fmt.Fprintf(&b, "- Spec `%s` (%s): %s -> %s (+%d/-%d items)\n", sd.Path, sd.Slug, sd.BaseStatus, sd.HeadStatus, len(sd.AddedItems), len(sd.RemovedItems))
	}
	for _, md := range p.Contracts.MeaningDiffs {
		fmt.Fprintf(&b, "- %s\n", md.Summary)
	}
	for _, cf := range p.Contracts.CrossRepoFlows {
		fmt.Fprintf(&b, "- Cross-repo [%s] `%s` flow=`%s` pin=`%s` compatible=`%t`\n", cf.Direction, cf.Repo, cf.FlowID, cf.PinStatus.Status, cf.Compatible)
	}
	if p.Contracts.Disclaimer != "" {
		fmt.Fprintf(&b, "\n> %s\n", p.Contracts.Disclaimer)
	}
	b.WriteString("\n")

	b.WriteString("## 3. Rehearse Scenario Discovery & Verification Status\n\n")
	fmt.Fprintf(&b, "- **Overall Status:** `%s`\n", p.Rehearse.OverallStatus)
	if p.Rehearse.ReportPath != "" {
		fmt.Fprintf(&b, "- **Report:** `%s` (git_sha=`%s`, git_dirty=`%t`, started_at=`%s`)\n",
			p.Rehearse.ReportPath, shortSHA(p.Rehearse.ReportGitSHA), p.Rehearse.ReportGitDirty, p.Rehearse.ReportStartedAt)
	}
	for _, sr := range p.Rehearse.StalenessReasons {
		fmt.Fprintf(&b, "- **Staleness / Caveat:** %s\n", sr)
	}
	fmt.Fprintf(&b, "- **Discovered Scenarios:** %d | **Matched Scenarios:** %d\n", len(p.Rehearse.DiscoveredFiles), len(p.Rehearse.MatchedScenarios))
	for _, ms := range p.Rehearse.MatchedScenarios {
		label := "`" + ms.File + "`"
		if ms.Case != "" {
			label += " [case: " + mdCodeSpan(ms.Case) + "]"
		}
		fmt.Fprintf(&b, "  - %s: reported=`%s`, effective=`%s` (matchedBy=%s)\n",
			label, ms.ReportedStatus, ms.EffectiveStatus, strings.Join(ms.MatchedBy, ","))
		if ms.Note != "" {
			fmt.Fprintf(&b, "    - %s\n", ms.Note)
		}
		if ms.ModelEvidence {
			b.WriteString("    - model evidence about a formal model; not verification of the code\n")
		}
	}
	if len(p.Rehearse.IgnoredReportRows) > 0 {
		fmt.Fprintf(&b, "- Ignored report rows (path not resolvable inside the repository; no effect on the verdict): %d\n", len(p.Rehearse.IgnoredReportRows))
	}
	b.WriteString("\n")

	b.WriteString("## 4. Unknowns, Implicit Assumptions & Verification Gaps\n\n")
	fmt.Fprintf(&b, "- **Unverified Modified Files:** %d\n", len(p.UnknownsAndGaps.UnverifiedModifiedFiles))
	for _, f := range p.UnknownsAndGaps.UnverifiedModifiedFiles {
		fmt.Fprintf(&b, "  - `%s`\n", f)
	}
	fmt.Fprintf(&b, "- **Unverified Symbols:** %d\n", len(p.UnknownsAndGaps.UnverifiedSymbols))
	fmt.Fprintf(&b, "- **Unapproved AI-Inferred Findings:** %d\n", len(p.UnknownsAndGaps.UnapprovedAIFindings))
	for _, a := range p.UnknownsAndGaps.UnapprovedAIFindings {
		fmt.Fprintf(&b, "  - %s\n", a)
	}
	fmt.Fprintf(&b, "- **Implicit Assumptions:** %d\n", len(p.UnknownsAndGaps.ImplicitAssumptions))
	for _, a := range p.UnknownsAndGaps.ImplicitAssumptions {
		fmt.Fprintf(&b, "  - %s\n", a)
	}
	b.WriteString("### Recommended Next Verification Steps\n")
	for _, step := range p.UnknownsAndGaps.RecommendedNextSteps {
		fmt.Fprintf(&b, "- `%s`\n", step)
	}
	return b.String()
}
