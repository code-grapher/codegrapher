// Package poc implements reproducible benchmarks for CodeGrapher's OpenFlange
// semantic-compatibility analyzer and progressive intelligence compiler.
package poc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/openflange"
	"github.com/specscore/codegrapher/query"
	"github.com/specscore/codegrapher/store"
)

// Report is the full machine-readable output written to report.json.
type Report struct {
	GeneratedAtUTC       string                 `json:"generatedAtUtc"`
	ToolCommit           string                 `json:"toolCommit"`
	ToolDirty            bool                   `json:"toolDirty"`
	Command              string                 `json:"command"`
	GoVersion            string                 `json:"goVersion"`
	GOOS                 string                 `json:"goos"`
	GOARCH               string                 `json:"goarch"`
	NumCPU               int                    `json:"numCpu"`
	Codebases            []CodebaseBenchmark    `json:"codebases"`
	S1InvalidationStress *S1BenchmarkResult     `json:"s1InvalidationStress,omitempty"`
	SemanticBenchmark    SemanticImpactReport   `json:"semanticBenchmark"`
	MeasurementScope     MeasurementBoundaryDoc `json:"measurementScope"`
}

// RunOptions configures deterministic benchmark execution.
type RunOptions struct {
	Seed    int64
	S1Edits int
}

// MeasurementBoundaryDoc separates empirically measured signals from unmeasured ones.
type MeasurementBoundaryDoc struct {
	Measured   []string `json:"measured"`
	Unmeasured []string `json:"unmeasured"`
}

// CodebaseBenchmark captures context compaction, retrieval latency, cache hits,
// and dependency-aware invalidation over one real workspace codebase.
type CodebaseBenchmark struct {
	Name                    string                `json:"name"`
	Path                    string                `json:"path"`
	GitRevision             string                `json:"gitRevision"`
	GitDirty                bool                  `json:"gitDirty"`
	IndexedFiles            int                   `json:"indexedFiles"`
	IndexedNodes            int                   `json:"indexedNodes"`
	IndexedEdges            int                   `json:"indexedEdges"`
	TotalRepoSourceBytes    int64                 `json:"totalRepoSourceBytes"`
	TotalRepoEstTokens      int64                 `json:"totalRepoEstTokens"`
	IndexDurationMs         float64               `json:"indexDurationMs"`
	Tasks                   []TaskBenchmarkResult `json:"tasks"`
	AvgCompactionRatio      float64               `json:"avgCompactionRatio"`
	PooledCompactionRatio   float64               `json:"pooledCompactionRatio"`
	AvgTokenReductionPct    float64               `json:"avgTokenReductionPct"`
	PooledTokenReductionPct float64               `json:"pooledTokenReductionPct"`
	WarmCacheHitRate        float64               `json:"warmCacheHitRate"`
	InvalidationCheck       InvalidationResult    `json:"invalidationCheck"`
}

// RetrievalMetrics records latency and size for one retrieval mode.
type RetrievalMetrics struct {
	DurationMs float64 `json:"durationMs"`
	FilesRead  int     `json:"filesRead,omitempty"`
	Bytes      int     `json:"bytes"`
	EstTokens  int     `json:"estTokens"`
	CacheHit   bool    `json:"cacheHit,omitempty"`
}

// TaskBenchmarkResult compares all four retrieval tiers for one context task.
type TaskBenchmarkResult struct {
	TaskName             string           `json:"taskName"`
	Operation            string           `json:"operation"`
	Target               string           `json:"target"`
	RawTraversalScope    string           `json:"rawTraversalScope"`
	RawTraversal         RetrievalMetrics `json:"rawTraversal"`
	GraphQuery           RetrievalMetrics `json:"graphQuery"`
	IntelCold            RetrievalMetrics `json:"intelCold"`
	IntelWarm            RetrievalMetrics `json:"intelWarm"`
	CompactionRatioVsRaw float64          `json:"compactionRatioVsRaw"`
	TokenReductionPct    float64          `json:"tokenReductionPct"`
	WarmSpeedupVsCold    float64          `json:"warmSpeedupVsCold"`
}

// InvalidationResult verifies dependency-aware cache invalidation on real code.
type InvalidationResult struct {
	TargetSymbol          string  `json:"targetSymbol"`
	TargetFile            string  `json:"targetFile"`
	UpstreamDepFile       string  `json:"upstreamDepFile"`
	UnrelatedSymbol       string  `json:"unrelatedSymbol"`
	DependentInvalidated  bool    `json:"dependentInvalidated"`
	DigestChanged         bool    `json:"digestChanged"`
	UnrelatedRemainedHit  bool    `json:"unrelatedRemainedHit"`
	NewCallerInvalidated  bool    `json:"newCallerInvalidated"`
	NewCallerUnrelatedHit bool    `json:"newCallerUnrelatedHit"`
	CrossWorktreeHit      bool    `json:"crossWorktreeHit"`
	ChecksPassed          int     `json:"checksPassed"`
	ChecksTotal           int     `json:"checksTotal"`
	InvalidationAccuracy  float64 `json:"invalidationAccuracy"`
}

// SemanticSuiteExpectation mirrors corpus/<case>/expected.json.
type SemanticSuiteExpectation struct {
	ID                 string   `json:"id"`
	Class              string   `json:"class"`
	Title              string   `json:"title"`
	ExpectedOutcome    string   `json:"expectedOutcome"` // break | warning | benign
	ExpectedSeverity   string   `json:"expectedSeverity"`
	ExpectedDimensions []string `json:"expectedDimensions"`
	IsNegativeControl  bool     `json:"isNegativeControl"`
}

// SemanticCaseResult stores the outcome of running AnalyzeFlowCompatibility and
// CompareFlows on one corpus suite.
type SemanticCaseResult struct {
	ID                   string   `json:"id"`
	Class                string   `json:"class"`
	Title                string   `json:"title"`
	IsNegativeControl    bool     `json:"isNegativeControl"`
	ExpectedOutcome      string   `json:"expectedOutcome"`
	ExpectedSeverity     string   `json:"expectedSeverity"`
	ExpectedDimensions   []string `json:"expectedDimensions"`
	ActualCriticalBreaks int      `json:"actualCriticalBreaks"`
	ActualAssumptions    int      `json:"actualAssumptions"`
	ActualUncertain      int      `json:"actualUncertain,omitempty"`
	ActualDimensions     []string `json:"actualDimensions"`
	UnexpectedFindings   int      `json:"unexpectedFindings,omitempty"`
	UnexpectedDetails    []string `json:"unexpectedDetails,omitempty"`
	ProposedHasBreakDiff bool     `json:"proposedHasBreakDiff"`
	ProposedDiffFindings int      `json:"proposedDiffFindings"`
	Verdict              string   `json:"verdict"` // TP | TN | FP | FN
	Passed               bool     `json:"passed"`
	DisclaimerPresent    bool     `json:"disclaimerPresent"`
}

// SemanticImpactReport aggregates precision/recall over the 9 classes + controls.
type SemanticImpactReport struct {
	CorpusDir              string               `json:"corpusDir"`
	TotalCases             int                  `json:"totalCases"`
	PositiveCases          int                  `json:"positiveCases"`
	PositiveCriticalBreaks int                  `json:"positiveCriticalBreaks"`
	PositiveWarnings       int                  `json:"positiveWarnings"`
	NegativeControl        int                  `json:"negativeControls"`
	TruePositives          int                  `json:"truePositives"`
	TrueNegatives          int                  `json:"trueNegatives"`
	FalsePositives         int                  `json:"falsePositives"`
	FalseNegatives         int                  `json:"falseNegatives"`
	Precision              float64              `json:"precision"`
	Recall                 float64              `json:"recall"`
	F1                     float64              `json:"f1"`
	FalsePositiveRt        float64              `json:"falsePositiveRate"`
	Cases                  []SemanticCaseResult `json:"cases"`
}

// CodebaseTarget configures one real workspace codebase benchmark.
type CodebaseTarget struct {
	Name              string
	Path              string
	Symbol1           string
	Symbol2           string
	Component         string
	ImpactTarget      string
	TaskQuery         string
	TaskRawFileFilter string
}

// DefaultTargets returns the workspace codebase targets ($WT_CODEGRAPHER and
// $WT_SPECSCORE_CLI when available).
func DefaultTargets(repoRoot string) []CodebaseTarget {
	cgRoot := envOrDefault("WT_CODEGRAPHER", repoRoot)
	specCLI := envOrDefault("WT_SPECSCORE_CLI", filepath.Clean(filepath.Join(cgRoot, "..", "..", "specscore", "specscore-cli")))

	targets := []CodebaseTarget{
		{
			Name:              "codegrapher",
			Path:              cgRoot,
			Symbol1:           "Resolve",
			Symbol2:           "IndexAll",
			Component:         "internal/extract",
			ImpactTarget:      "ExtractFile",
			TaskQuery:         "openflange contract compatibility",
			TaskRawFileFilter: "openflange",
		},
	}
	if fi, err := os.Stat(specCLI); err == nil && fi.IsDir() {
		targets = append(targets, CodebaseTarget{
			Name:              "specscore-cli",
			Path:              specCLI,
			Symbol1:           "ParseReference",
			Symbol2:           "ScanDirective",
			Component:         "pkg/sourceref",
			ImpactTarget:      "ParseReference",
			TaskQuery:         "trace discover feature",
			TaskRawFileFilter: "pkg/trace",
		})
	}
	return targets
}

// RunAll executes the real-codebase context compaction benchmark, the S1 real-edit
// invalidation stress benchmark (with DefaultS1Seed / DefaultS1Edits), and the
// 9-class semantic impact benchmark.
func RunAll(repoRoot string, targets []CodebaseTarget) (*Report, error) {
	return RunAllWithOptions(repoRoot, targets, RunOptions{
		Seed:    DefaultS1Seed,
		S1Edits: DefaultS1Edits,
	})
}

// RunAllWithOptions executes the full benchmark suite with explicit S1 seed/edit configuration.
func RunAllWithOptions(repoRoot string, targets []CodebaseTarget, opts RunOptions) (*Report, error) {
	if opts.Seed == 0 {
		opts.Seed = DefaultS1Seed
	}
	if opts.S1Edits <= 0 {
		opts.S1Edits = DefaultS1Edits
	}

	corpusDir := filepath.Join(repoRoot, "benchmarks", "intelligence-poc", "corpus")
	semRep, err := RunSemanticBenchmark(corpusDir)
	if err != nil {
		return nil, err
	}

	var codebases []CodebaseBenchmark
	for _, tgt := range targets {
		cb, err := RunCodebaseBenchmark(tgt)
		if err != nil {
			return nil, fmt.Errorf("benchmark %s: %w", tgt.Name, err)
		}
		codebases = append(codebases, *cb)
	}

	s1Rep, err := RunS1InvalidationBenchmark(repoRoot, opts.Seed, opts.S1Edits)
	if err != nil {
		return nil, fmt.Errorf("S1 invalidation stress: %w", err)
	}

	return &Report{
		GeneratedAtUTC:       time.Now().UTC().Format(time.RFC3339),
		ToolCommit:           gitRev(repoRoot),
		ToolDirty:            gitDirty(repoRoot),
		Command:              fmt.Sprintf("go run ./benchmarks/intelligence-poc/cmd/runbench --seed %d --s1-edits %d", opts.Seed, opts.S1Edits),
		GoVersion:            runtime.Version(),
		GOOS:                 runtime.GOOS,
		GOARCH:               runtime.GOARCH,
		NumCPU:               runtime.NumCPU(),
		Codebases:            codebases,
		S1InvalidationStress: s1Rep,
		SemanticBenchmark:    *semRep,
		MeasurementScope: MeasurementBoundaryDoc{
			Measured: []string{
				"Deterministic raw-source file traversal bytes and chars/4 estimated tokens across real workspace repositories",
				"Deterministic CodeGrapher SQLite graph query JSON payload bytes and query latency (ms)",
				"Cold vs warm progressive intelligence brief compilation latency (ms), JSON bytes, chars/4 estimated tokens, compaction ratio, and cache hit rate",
				"Dependency-aware cache invalidation accuracy when an upstream dependency file changes while target file stays untouched",
				"Fixed-seed S1 100-edit real Go AST mutation + indexer.Sync invalidation stress with per-hit fresh-compile verification (0 stale hits) and unrelated-brief cache retention rate",
				"Static OpenFlange contract compatibility detection (True Positives, False Positives, False Negatives, Precision, Recall) over 9 semantic-incompatibility classes and 4 negative controls",
			},
			Unmeasured: []string{
				"Live LLM multi-turn agent reasoning loops, tool-selection decisions, and end-to-end task success rates",
				"Actual provider-side LLM tokenizer counts and billed API token costs (only deterministic chars/4 estimates are reported)",
				"Dynamic runtime stream execution and value-level behavioral compatibility (explicitly delegated to Rehearsal)",
			},
		},
	}, nil
}

// RunSemanticBenchmark executes openflange.AnalyzeFlowCompatibility and CompareFlows
// across all suites in corpusDir.
func RunSemanticBenchmark(corpusDir string) (*SemanticImpactReport, error) {
	entries, err := os.ReadDir(corpusDir)
	if err != nil {
		return nil, fmt.Errorf("read corpus dir %s: %w", corpusDir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	rep := &SemanticImpactReport{
		CorpusDir: filepath.ToSlash(corpusDir),
	}

	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		caseDir := filepath.Join(corpusDir, ent.Name())
		expBytes, err := os.ReadFile(filepath.Join(caseDir, "expected.json"))
		if err != nil {
			return nil, fmt.Errorf("read expected.json in %s: %w", ent.Name(), err)
		}
		var exp SemanticSuiteExpectation
		if err := json.Unmarshal(expBytes, &exp); err != nil {
			return nil, fmt.Errorf("parse expected.json in %s: %w", ent.Name(), err)
		}

		baseBytes, err := os.ReadFile(filepath.Join(caseDir, "baseline.flow.yaml"))
		if err != nil {
			return nil, fmt.Errorf("read baseline.flow.yaml in %s: %w", ent.Name(), err)
		}
		propBytes, err := os.ReadFile(filepath.Join(caseDir, "proposed.flow.yaml"))
		if err != nil {
			return nil, fmt.Errorf("read proposed.flow.yaml in %s: %w", ent.Name(), err)
		}

		baseFlow, err := openflange.ParseFlowFile(filepath.Join(ent.Name(), "baseline.flow.yaml"), baseBytes)
		if err != nil {
			return nil, fmt.Errorf("parse baseline in %s: %w", ent.Name(), err)
		}
		propFlow, err := openflange.ParseFlowFile(filepath.Join(ent.Name(), "proposed.flow.yaml"), propBytes)
		if err != nil {
			return nil, fmt.Errorf("parse proposed in %s: %w", ent.Name(), err)
		}

		compat := openflange.AnalyzeFlowCompatibility(propFlow)
		diff := openflange.CompareFlows(baseFlow, propFlow)

		dimSet := map[string]struct{}{}
		expectedDimSet := map[string]struct{}{}
		for _, d := range exp.ExpectedDimensions {
			expectedDimSet[d] = struct{}{}
		}
		var actualDims []string
		matchedExpected := map[string]bool{}
		var unexpectedDetails []string
		for _, f := range compat.Findings {
			if _, ok := dimSet[f.Dimension]; !ok {
				dimSet[f.Dimension] = struct{}{}
				actualDims = append(actualDims, f.Dimension)
			}
			_, isExpectedDim := expectedDimSet[f.Dimension]
			if !exp.IsNegativeControl && isExpectedDim && string(f.Severity) == exp.ExpectedSeverity {
				matchedExpected[f.Dimension] = true
			} else if f.Severity != openflange.SeverityInfo {
				unexpectedDetails = append(unexpectedDetails, fmt.Sprintf("%s:%s (%s)", f.Severity, f.Dimension, f.Message))
			}
		}
		sort.Strings(actualDims)

		allExpectedMatched := len(exp.ExpectedDimensions) > 0
		for _, d := range exp.ExpectedDimensions {
			if !matchedExpected[d] {
				allExpectedMatched = false
				break
			}
		}

		rep.TotalCases++
		var verdict string
		var passed bool
		if exp.IsNegativeControl {
			rep.NegativeControl++
			if compat.Status == openflange.StatusCompatible && compat.CriticalBreaks == 0 && compat.UndeclaredAssumptions == 0 && compat.UncertainFindings == 0 && !diff.HasBreakingDiff && len(unexpectedDetails) == 0 {
				verdict = "TN"
				passed = true
				rep.TrueNegatives++
			} else {
				verdict = "FP"
				passed = false
				rep.FalsePositives++
			}
		} else {
			rep.PositiveCases++
			switch exp.ExpectedOutcome {
			case "break":
				rep.PositiveCriticalBreaks++
			case "warning":
				rep.PositiveWarnings++
			}
			hasIssue := compat.CriticalBreaks > 0 || compat.UndeclaredAssumptions > 0
			if hasIssue && allExpectedMatched && len(unexpectedDetails) == 0 {
				verdict = "TP"
				passed = true
				rep.TruePositives++
			} else if len(unexpectedDetails) > 0 && !hasIssue {
				verdict = "FP"
				passed = false
				rep.FalsePositives++
			} else {
				verdict = "FN"
				passed = false
				rep.FalseNegatives++
			}
		}

		rep.Cases = append(rep.Cases, SemanticCaseResult{
			ID:                   exp.ID,
			Class:                exp.Class,
			Title:                exp.Title,
			IsNegativeControl:    exp.IsNegativeControl,
			ExpectedOutcome:      exp.ExpectedOutcome,
			ExpectedSeverity:     exp.ExpectedSeverity,
			ExpectedDimensions:   exp.ExpectedDimensions,
			ActualCriticalBreaks: compat.CriticalBreaks,
			ActualAssumptions:    compat.UndeclaredAssumptions,
			ActualUncertain:      compat.UncertainFindings,
			ActualDimensions:     actualDims,
			UnexpectedFindings:   len(unexpectedDetails),
			UnexpectedDetails:    unexpectedDetails,
			ProposedHasBreakDiff: diff.HasBreakingDiff,
			ProposedDiffFindings: len(diff.Findings),
			Verdict:              verdict,
			Passed:               passed,
			DisclaimerPresent:    strings.Contains(compat.Disclaimer, "NOT proof") && strings.Contains(diff.Disclaimer, "NOT proof"),
		})
	}

	if rep.TruePositives+rep.FalsePositives > 0 {
		rep.Precision = float64(rep.TruePositives) / float64(rep.TruePositives+rep.FalsePositives)
	}
	if rep.TruePositives+rep.FalseNegatives > 0 {
		rep.Recall = float64(rep.TruePositives) / float64(rep.TruePositives+rep.FalseNegatives)
	}
	if rep.Precision+rep.Recall > 0 {
		rep.F1 = 2 * rep.Precision * rep.Recall / (rep.Precision + rep.Recall)
	}
	if rep.FalsePositives+rep.TrueNegatives > 0 {
		rep.FalsePositiveRt = float64(rep.FalsePositives) / float64(rep.FalsePositives+rep.TrueNegatives)
	}

	return rep, nil
}

// RunCodebaseBenchmark benchmarks context compaction, caching, and dependency
// invalidation on a clean temporary copy of tgt.Path.
func RunCodebaseBenchmark(tgt CodebaseTarget) (*CodebaseBenchmark, error) {
	tmpDir, err := os.MkdirTemp("", "codegrapher-poc-"+tgt.Name+"-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	files := indexer.ScanDirectory(tgt.Path)
	var totalBytes int64
	for _, rel := range files {
		src := filepath.Join(tgt.Path, filepath.FromSlash(rel))
		dst := filepath.Join(tmpDir, filepath.FromSlash(rel))
		n, copyErr := copyFileBytes(src, dst)
		if copyErr != nil {
			return nil, fmt.Errorf("copy %s: %w", rel, copyErr)
		}
		totalBytes += n
	}

	idxStart := time.Now()
	idx, res, err := indexer.Init(tmpDir, indexer.Options{})
	if err != nil {
		return nil, fmt.Errorf("indexer.Init: %w", err)
	}
	defer func() { _ = idx.Close() }()
	if !res.Success {
		return nil, fmt.Errorf("indexer.Init failed: %+v", res.Errors)
	}
	idxMs := msSince(idxStart)

	stores := idx.Stores()
	var totalNodes, totalEdges int
	for _, s := range stores {
		if st, err := s.GetStats(); err == nil {
			totalNodes += st.NodeCount
			totalEdges += st.EdgeCount
		}
	}

	comp := intelligence.NewMultiStoreCompiler(stores, intelligence.WithProjectRoot(tmpDir))

	tasks := []struct {
		name string
		op   string
		run  func() (any, bool, error)
		raw  func() (string, RetrievalMetrics)
		gq   func() RetrievalMetrics
	}{
		{
			name: "symbol_brief_1",
			op:   "GetSymbolBrief",
			run: func() (any, bool, error) {
				b, err := comp.GetSymbolBrief(tgt.Symbol1)
				if err != nil {
					return nil, false, err
				}
				return b, b.Node.CacheHit, nil
			},
			raw: func() (string, RetrievalMetrics) {
				b, _ := comp.GetSymbolBrief(tgt.Symbol1)
				scopeDirs := map[string]struct{}{}
				if b != nil {
					for _, df := range b.Node.DependencyFiles {
						scopeDirs[filepath.ToSlash(filepath.Dir(df))] = struct{}{}
					}
				}
				return "target package + dependency packages", measureRawDirTraversal(tmpDir, files, scopeDirs)
			},
			gq: func() RetrievalMetrics { return measureGraphSymbolQuery(stores, tgt.Symbol1) },
		},
		{
			name: "symbol_brief_2",
			op:   "GetSymbolBrief",
			run: func() (any, bool, error) {
				b, err := comp.GetSymbolBrief(tgt.Symbol2)
				if err != nil {
					return nil, false, err
				}
				return b, b.Node.CacheHit, nil
			},
			raw: func() (string, RetrievalMetrics) {
				b, _ := comp.GetSymbolBrief(tgt.Symbol2)
				scopeDirs := map[string]struct{}{}
				if b != nil {
					for _, df := range b.Node.DependencyFiles {
						scopeDirs[filepath.ToSlash(filepath.Dir(df))] = struct{}{}
					}
				}
				return "target package + dependency packages", measureRawDirTraversal(tmpDir, files, scopeDirs)
			},
			gq: func() RetrievalMetrics { return measureGraphSymbolQuery(stores, tgt.Symbol2) },
		},
		{
			name: "component_brief",
			op:   "GetComponentBrief",
			run: func() (any, bool, error) {
				b, err := comp.GetComponentBrief(tgt.Component)
				if err != nil {
					return nil, false, err
				}
				return b, b.Node.CacheHit, nil
			},
			raw: func() (string, RetrievalMetrics) {
				return "component tree (" + tgt.Component + ")", measureRawPrefixTraversal(tmpDir, files, tgt.Component)
			},
			gq: func() RetrievalMetrics { return measureGraphSearchQuery(stores, "path:"+tgt.Component) },
		},
		{
			name: "architecture_brief",
			op:   "GetArchitectureBrief",
			run: func() (any, bool, error) {
				b, err := comp.GetArchitectureBrief()
				if err != nil {
					return nil, false, err
				}
				return b, b.Node.CacheHit, nil
			},
			raw: func() (string, RetrievalMetrics) {
				return "all indexed repository source files", measureRawAllTraversal(tmpDir, files)
			},
			gq: func() RetrievalMetrics { return measureGraphFilesQuery(stores) },
		},
		{
			name: "change_impact",
			op:   "GetChangeImpact",
			run: func() (any, bool, error) {
				b, err := comp.GetChangeImpact(tgt.ImpactTarget, 2)
				if err != nil {
					return nil, false, err
				}
				return b, b.Node.CacheHit, nil
			},
			raw: func() (string, RetrievalMetrics) {
				b, _ := comp.GetChangeImpact(tgt.ImpactTarget, 2)
				scopeDirs := map[string]struct{}{}
				if b != nil {
					for _, af := range b.AffectedFiles {
						scopeDirs[filepath.ToSlash(filepath.Dir(af))] = struct{}{}
					}
				}
				return "affected packages", measureRawDirTraversal(tmpDir, files, scopeDirs)
			},
			gq: func() RetrievalMetrics { return measureGraphImpactQuery(stores, tgt.ImpactTarget, 2) },
		},
		{
			name: "task_context",
			op:   "GetTaskContext",
			run: func() (any, bool, error) {
				b, err := comp.GetTaskContext(tgt.TaskQuery, 3000)
				if err != nil {
					return nil, false, err
				}
				return b, b.Node.CacheHit, nil
			},
			raw: func() (string, RetrievalMetrics) {
				return "candidate feature/package files (" + tgt.TaskRawFileFilter + ")", measureRawPrefixTraversal(tmpDir, files, tgt.TaskRawFileFilter)
			},
			gq: func() RetrievalMetrics { return measureGraphSearchQuery(stores, tgt.TaskQuery) },
		},
	}

	var taskResults []TaskBenchmarkResult
	var ratioSum, redSum float64
	warmHits := 0

	for _, tk := range tasks {
		// 1. Cold compile (cache is empty for this key).
		tCold := time.Now()
		coldVal, coldHit, err := tk.run()
		if err != nil {
			return nil, fmt.Errorf("%s cold: %w", tk.name, err)
		}
		coldMs := msSince(tCold)
		coldBytes, _ := json.Marshal(coldVal)

		// 2. Warm compile (must hit cache).
		tWarm := time.Now()
		warmVal, warmHit, err := tk.run()
		if err != nil {
			return nil, fmt.Errorf("%s warm: %w", tk.name, err)
		}
		warmMs := msSince(tWarm)
		warmBytes, _ := json.Marshal(warmVal)
		if warmHit {
			warmHits++
		}

		// 3. Raw traversal + deterministic graph query baselines.
		rawScope, rawMetrics := tk.raw()
		gqMetrics := tk.gq()

		ratio := 1.0
		redPct := 0.0
		if len(coldBytes) > 0 && rawMetrics.Bytes > 0 {
			ratio = float64(rawMetrics.Bytes) / float64(len(coldBytes))
			redPct = (1.0 - float64(len(coldBytes))/float64(rawMetrics.Bytes)) * 100.0
		}
		speedup := 1.0
		if warmMs > 0 {
			speedup = coldMs / warmMs
		}

		targetName := tgt.Symbol1
		switch tk.name {
		case "symbol_brief_2":
			targetName = tgt.Symbol2
		case "component_brief":
			targetName = tgt.Component
		case "architecture_brief":
			targetName = "root"
		case "change_impact":
			targetName = tgt.ImpactTarget
		case "task_context":
			targetName = tgt.TaskQuery
		}

		taskResults = append(taskResults, TaskBenchmarkResult{
			TaskName:          tk.name,
			Operation:         tk.op,
			Target:            targetName,
			RawTraversalScope: rawScope,
			RawTraversal:      rawMetrics,
			GraphQuery:        gqMetrics,
			IntelCold: RetrievalMetrics{
				DurationMs: coldMs,
				Bytes:      len(coldBytes),
				EstTokens:  estTokens(len(coldBytes)),
				CacheHit:   coldHit,
			},
			IntelWarm: RetrievalMetrics{
				DurationMs: warmMs,
				Bytes:      len(warmBytes),
				EstTokens:  estTokens(len(warmBytes)),
				CacheHit:   warmHit,
			},
			CompactionRatioVsRaw: ratio,
			TokenReductionPct:    redPct,
			WarmSpeedupVsCold:    speedup,
		})
		ratioSum += ratio
		redSum += redPct
	}

	var rawTotalBytes, intelTotalBytes int64
	for _, tr := range taskResults {
		rawTotalBytes += int64(tr.RawTraversal.Bytes)
		intelTotalBytes += int64(tr.IntelCold.Bytes)
	}
	pooledRatio := 1.0
	pooledRedPct := 0.0
	if intelTotalBytes > 0 && rawTotalBytes > 0 {
		pooledRatio = float64(rawTotalBytes) / float64(intelTotalBytes)
		pooledRedPct = (1.0 - float64(intelTotalBytes)/float64(rawTotalBytes)) * 100.0
	}

	// Dependency-aware cache invalidation proof on real files in tmpDir.
	invCheck, err := verifyRealInvalidation(tmpDir, stores, tgt.Symbol1, tgt.Symbol2)
	if err != nil {
		return nil, fmt.Errorf("invalidation check: %w", err)
	}

	return &CodebaseBenchmark{
		Name:                    tgt.Name,
		Path:                    filepath.ToSlash(tgt.Path),
		GitRevision:             gitRev(tgt.Path),
		GitDirty:                gitDirty(tgt.Path),
		IndexedFiles:            len(files),
		IndexedNodes:            totalNodes,
		IndexedEdges:            totalEdges,
		TotalRepoSourceBytes:    totalBytes,
		TotalRepoEstTokens:      int64(estTokens(int(totalBytes))),
		IndexDurationMs:         idxMs,
		Tasks:                   taskResults,
		AvgCompactionRatio:      ratioSum / float64(len(taskResults)),
		PooledCompactionRatio:   pooledRatio,
		AvgTokenReductionPct:    redSum / float64(len(taskResults)),
		PooledTokenReductionPct: pooledRedPct,
		WarmCacheHitRate:        float64(warmHits) / float64(len(taskResults)),
		InvalidationCheck:       invCheck,
	}, nil
}

func verifyRealInvalidation(tmpDir string, stores []*store.Store, primarySym, fallbackSym string) (InvalidationResult, error) {
	c := intelligence.NewMultiStoreCompiler(stores, intelligence.WithProjectRoot(tmpDir))
	b1, err := c.GetSymbolBrief(primarySym)
	if err != nil {
		return InvalidationResult{}, err
	}
	var upstreamFile string
	for _, df := range b1.Node.DependencyFiles {
		if df != b1.Symbol.FilePath && strings.HasSuffix(df, ".go") {
			upstreamFile = df
			break
		}
	}
	if upstreamFile == "" {
		// Fall back to any dependency file different from target.
		for _, df := range b1.Node.DependencyFiles {
			if df != b1.Symbol.FilePath {
				upstreamFile = df
				break
			}
		}
	}

	// Find an unrelated symbol whose DependencyFiles do NOT contain upstreamFile.
	unrelatedSym := fallbackSym
	if unrelatedSym == primarySym {
		unrelatedSym = ""
	}
	if unrelatedSym != "" {
		if ub, err := c.GetSymbolBrief(unrelatedSym); err != nil || slices.Contains(ub.Node.DependencyFiles, upstreamFile) {
			unrelatedSym = ""
		}
	}
	if unrelatedSym == "" {
		// Scan indexed Go nodes for a symbol outside upstreamFile and its dependents.
		for _, s := range stores {
			ns, err := s.AllNodes()
			if err != nil {
				continue
			}
			for _, n := range ns {
				if n.Kind == model.KindFunction && n.Name != primarySym && n.FilePath != upstreamFile && n.FilePath != b1.Symbol.FilePath {
					if ub, err := c.GetSymbolBrief(n.Name); err == nil && !slices.Contains(ub.Node.DependencyFiles, upstreamFile) {
						unrelatedSym = n.Name
						break
					}
				}
			}
			if unrelatedSym != "" {
				break
			}
		}
	}

	// Ensure both symbols are warmed cleanly before mutating upstreamFile.
	if _, err := c.GetSymbolBrief(primarySym); err != nil {
		return InvalidationResult{}, err
	}
	if unrelatedSym != "" {
		if _, err := c.GetSymbolBrief(unrelatedSym); err != nil {
			return InvalidationResult{}, err
		}
	}

	// Mutate upstreamFile on disk without touching b1.Symbol.FilePath.
	var origBytes []byte
	if upstreamFile != "" {
		full := filepath.Join(tmpDir, filepath.FromSlash(upstreamFile))
		orig, err := os.ReadFile(full)
		if err != nil {
			return InvalidationResult{}, err
		}
		origBytes = orig
		if err := os.WriteFile(full, append(append([]byte(nil), orig...), []byte("\n// poc dependency change\n")...), 0o644); err != nil {
			return InvalidationResult{}, err
		}
	}

	bAfter, err := c.GetSymbolBrief(primarySym)
	if err != nil {
		return InvalidationResult{}, err
	}
	depInvalidated := !bAfter.Node.CacheHit
	digestChanged := bAfter.Node.FreshnessDigest != b1.Node.FreshnessDigest

	unrelatedHit := false
	if unrelatedSym != "" {
		uAfter, err := c.GetSymbolBrief(unrelatedSym)
		if err != nil {
			return InvalidationResult{}, err
		}
		unrelatedHit = uAfter.Node.CacheHit
	}

	// Restore upstreamFile before verifying cross-worktree reuse and re-indexed new-caller invalidation.
	if upstreamFile != "" && len(origBytes) > 0 {
		full := filepath.Join(tmpDir, filepath.FromSlash(upstreamFile))
		if err := os.WriteFile(full, origBytes, 0o644); err != nil {
			return InvalidationResult{}, err
		}
	}

	// Cross-worktree shared FileCache check + re-indexed new-caller invalidation check.
	crossWorktreeHit := false
	newCallerInvalidated := false
	newCallerUnrelatedHit := false
	if sharedDir, err := os.MkdirTemp("", "poc-shared-cache-*"); err == nil {
		defer func() { _ = os.RemoveAll(sharedDir) }()
		if wt2Dir, err := os.MkdirTemp("", "poc-worktree2-*"); err == nil {
			defer func() { _ = os.RemoveAll(wt2Dir) }()
			if fc, err := intelligence.NewFileCache(sharedDir); err == nil {
				cShared := intelligence.NewMultiStoreCompiler(stores, intelligence.WithProjectRoot(tmpDir), intelligence.WithCache(fc))
				if warmed, err := cShared.GetSymbolBrief(primarySym); err == nil && !warmed.Node.CacheHit {
					copyDeps := append([]string(nil), warmed.Node.DependencyFiles...)
					copyDeps = append(copyDeps, "go.mod", "go.work", "go.sum")
					for _, depRel := range copyDeps {
						if srcData, rerr := os.ReadFile(filepath.Join(tmpDir, filepath.FromSlash(depRel))); rerr == nil {
							dstPath := filepath.Join(wt2Dir, filepath.FromSlash(depRel))
							_ = os.MkdirAll(filepath.Dir(dstPath), 0o755)
							_ = os.WriteFile(dstPath, srcData, 0o644)
						}
					}
					cOther := intelligence.NewMultiStoreCompiler(stores, intelligence.WithProjectRoot(wt2Dir), intelligence.WithCache(fc))
					if bCross, cerr := cOther.GetSymbolBrief(primarySym); cerr == nil {
						crossWorktreeHit = bCross.Node.CacheHit
					}
				}
				if unrelatedSym != "" {
					_, _ = cShared.GetSymbolBrief(unrelatedSym)
				}

				// Simulate adding a new caller file and re-indexing it into the store owning primarySym.
				var targetStore *store.Store
				for _, candidate := range stores {
					if candidate == nil {
						continue
					}
					if n, nerr := candidate.GetNodeByID(b1.Symbol.ID); nerr == nil && n != nil {
						targetStore = candidate
						break
					}
				}
				if targetStore != nil {
					callerRel := filepath.ToSlash(filepath.Join(filepath.Dir(b1.Symbol.FilePath), "poc_new_caller_bench.go"))
					callerSrc := []byte("package poccaller\n\nfunc PoCSyntheticCaller() {}\n")
					sum := sha256.Sum256(callerSrc)
					callerHash := hex.EncodeToString(sum[:])
					_ = os.WriteFile(filepath.Join(tmpDir, filepath.FromSlash(callerRel)), callerSrc, 0o644)
					callerID := "function:" + callerRel + ":PoCSyntheticCaller"
					_ = targetStore.UpsertFile(model.FileRecord{Path: callerRel, ContentHash: callerHash, Language: model.LangGo, Size: int64(len(callerSrc))})
					_ = targetStore.InsertNodes([]model.Node{{
						ID: callerID, Kind: model.KindFunction, Name: "PoCSyntheticCaller",
						QualifiedName: callerRel + "::PoCSyntheticCaller", FilePath: callerRel,
						StartLine: 3, EndLine: 3, Language: model.LangGo,
					}})
					_ = targetStore.InsertEdges([]model.Edge{{
						Source: callerID, Target: b1.Symbol.ID, Kind: model.EdgeCalls, Line: 3,
					}})
					if bCallerAfter, rerr := cShared.GetSymbolBrief(primarySym); rerr == nil {
						newCallerInvalidated = !bCallerAfter.Node.CacheHit
					}
					if unrelatedSym != "" {
						if uCallerAfter, rerr := cShared.GetSymbolBrief(unrelatedSym); rerr == nil {
							newCallerUnrelatedHit = uCallerAfter.Node.CacheHit
						}
					}
				}
			}
		}
	}

	score := 0.0
	checks := 0.0
	if upstreamFile != "" {
		checks += 2
		if depInvalidated {
			score++
		}
		if digestChanged {
			score++
		}
	}
	if unrelatedSym != "" {
		checks += 2
		if unrelatedHit {
			score++
		}
		if newCallerUnrelatedHit {
			score++
		}
	}
	checks += 2
	if newCallerInvalidated {
		score++
	}
	if crossWorktreeHit {
		score++
	}
	acc := 0.0
	if checks > 0 {
		acc = score / checks
	}

	return InvalidationResult{
		TargetSymbol:          primarySym,
		TargetFile:            b1.Symbol.FilePath,
		UpstreamDepFile:       upstreamFile,
		UnrelatedSymbol:       unrelatedSym,
		DependentInvalidated:  depInvalidated,
		DigestChanged:         digestChanged,
		UnrelatedRemainedHit:  unrelatedHit,
		NewCallerInvalidated:  newCallerInvalidated,
		NewCallerUnrelatedHit: newCallerUnrelatedHit,
		CrossWorktreeHit:      crossWorktreeHit,
		ChecksPassed:          int(score),
		ChecksTotal:           int(checks),
		InvalidationAccuracy:  acc,
	}, nil
}

// WriteArtifacts persists report.json and REPORT.md under outDir.
func WriteArtifacts(outDir string, rep *Report) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	jsonBytes, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "report.json"), append(jsonBytes, '\n'), 0o644); err != nil {
		return err
	}
	md := RenderMarkdownReport(rep)
	return os.WriteFile(filepath.Join(outDir, "REPORT.md"), []byte(md), 0o644)
}

// RenderMarkdownReport produces a reproducible Markdown summary from real measured data.
func RenderMarkdownReport(rep *Report) string {
	var b strings.Builder
	b.WriteString("# CodeGrapher Intelligence & OpenFlange Deterministic Benchmark Report\n\n")
	b.WriteString("> **Scope Notice:** Deterministic Context Compaction & Synthetic Static-Contract Regression Suite — **NOT** live LLM multi-turn agent trials.\n\n")
	fmt.Fprintf(&b, "- **Generated (UTC):** `%s`\n", rep.GeneratedAtUTC)
	fmt.Fprintf(&b, "- **Tool Commit:** `%s` (dirty=`%v`)\n", rep.ToolCommit, rep.ToolDirty)
	fmt.Fprintf(&b, "- **Command:** `%s`\n", rep.Command)
	fmt.Fprintf(&b, "- **Go Version:** `%s` (`%s/%s`, `%d` CPUs)\n", rep.GoVersion, rep.GOOS, rep.GOARCH, rep.NumCPU)
	b.WriteString("- **Token Estimation Method:** `chars / 4` (`(bytes + 3) / 4`)\n\n")

	b.WriteString("## 1. Deterministic Context Compaction & Retrieval Benchmark (Real Workspace Codebases)\n\n")
	for _, cb := range rep.Codebases {
		fmt.Fprintf(&b, "### Codebase: `%s` (commit `%s`, dirty=`%v`)\n\n", cb.Name, cb.GitRevision, cb.GitDirty)
		fmt.Fprintf(&b, "- **Task Sample Size (`n`):** %d deterministic tasks (`n = %d` cold + `n = %d` warm lookups)\n", len(cb.Tasks), len(cb.Tasks), len(cb.Tasks))
		fmt.Fprintf(&b, "- **Indexed:** %d files, %d nodes, %d edges in %.1f ms\n", cb.IndexedFiles, cb.IndexedNodes, cb.IndexedEdges, cb.IndexDurationMs)
		fmt.Fprintf(&b, "- **Total Repo Source:** %d bytes (~%d est. tokens)\n", cb.TotalRepoSourceBytes, cb.TotalRepoEstTokens)
		fmt.Fprintf(&b, "- **Pooled Compaction vs Raw Traversal (`n = %d`):** **%.2fx** (%.1f%% pooled byte/token reduction) | **Mean Per-Task Ratio:** %.2fx (%.1f%%)\n", len(cb.Tasks), cb.PooledCompactionRatio, cb.PooledTokenReductionPct, cb.AvgCompactionRatio, cb.AvgTokenReductionPct)
		fmt.Fprintf(&b, "- **Warm Cache Hit Rate (`n = %d`):** %.0f%%\n", len(cb.Tasks), cb.WarmCacheHitRate*100)
		inv := cb.InvalidationCheck
		fmt.Fprintf(&b, "- **Dependency-Aware Invalidation (`n = %d` checks, 1 edit scenario per repo):** target `%s` (`%s`) mutated upstream `%s` -> invalidated=%v, digestChanged=%v, unrelated `%s` remainedHit=%v; re-indexed new caller -> invalidated=%v, unrelatedHit=%v; cross-worktree shared `FileCache` reuse -> cacheHit=%v (**%.0f%%** accuracy, %d/%d checks — 1 edit scenario per repo)\n\n",
			inv.ChecksTotal, inv.TargetSymbol, inv.TargetFile, inv.UpstreamDepFile, inv.DependentInvalidated, inv.DigestChanged, inv.UnrelatedSymbol, inv.UnrelatedRemainedHit, inv.NewCallerInvalidated, inv.NewCallerUnrelatedHit, inv.CrossWorktreeHit, inv.InvalidationAccuracy*100, inv.ChecksPassed, inv.ChecksTotal)

		b.WriteString("| Task | Operation | Target | Raw Bytes (Tokens) | Graph Query Bytes (ms) | Cold Intel Bytes (ms) | Warm Intel Bytes (ms) | Compaction vs Raw | Reduction |\n")
		b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
		for _, t := range cb.Tasks {
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %d (%d) | %d (%.2f ms) | %d (%.2f ms) | %d (%.2f ms) | %.2fx | %.1f%% |\n",
				t.TaskName, t.Operation, t.Target,
				t.RawTraversal.Bytes, t.RawTraversal.EstTokens,
				t.GraphQuery.Bytes, t.GraphQuery.DurationMs,
				t.IntelCold.Bytes, t.IntelCold.DurationMs,
				t.IntelWarm.Bytes, t.IntelWarm.DurationMs,
				t.CompactionRatioVsRaw, t.TokenReductionPct)
		}
		b.WriteString("\n")
	}

	if s1 := rep.S1InvalidationStress; s1 != nil {
		b.WriteString("## 1b. S1 Fixed-Seed Real-Edit + `indexer.Sync` Invalidation Stress Benchmark\n\n")
		fmt.Fprintf(&b, "- **Seed:** `%d` | **Edits Executed:** `%d` | **Sync Calls:** `%d` | **Duration:** `%.1f ms`\n",
			s1.Seed, s1.EditsExecuted, s1.SyncCalls, s1.DurationMs)
		fmt.Fprintf(&b, "- **Target Slice:** `%s` (`%d` Go files, `%d` tracked briefs)\n",
			strings.Join(s1.SourcePackages, ", "), s1.SourceFiles, s1.TrackedBriefs)
		fmt.Fprintf(&b, "- **Total Queries:** `%d` | **Cache Hits Verified vs Fresh Compile:** `%d` | **Stale Hits:** **`%d`**\n",
			s1.TotalQueries, s1.FreshVerifyChecks, s1.StaleHits)
		fmt.Fprintf(&b, "- **Affected Brief Invalidation:** `%d/%d` (%.2f%%)\n",
			s1.AffectedInvalidated, s1.AffectedQueries, s1.AffectedInvalidationRate*100)
		fmt.Fprintf(&b, "- **Unrelated-Brief Cache Retention Rate:** `%d/%d` (**%.2f%%**)\n",
			s1.UnaffectedRetainedHits, s1.UnaffectedQueries, s1.UnrelatedBriefRetentionRate*100)
		fmt.Fprintf(&b, "- **CCI Store & BLK-06 Ledger:** verified=`%v` (`%d` ledger entries)\n\n",
			s1.CCIStoreVerified, s1.CCILedgerEntries)
	}

	sb := rep.SemanticBenchmark
	b.WriteString("## 2. Synthetic 9-Class Static-Contract Regression Suite (`openflange.AnalyzeFlowCompatibility`)\n\n")
	fmt.Fprintf(&b, "- **Corpus Suites (`n`):** `n = %d` total (%d positive cases: %d critical semantic breaks + %d undeclared-assumption warning; %d benign negative controls)\n", sb.TotalCases, sb.PositiveCases, sb.PositiveCriticalBreaks, sb.PositiveWarnings, sb.NegativeControl)
	fmt.Fprintf(&b, "- **Confusion Matrix:** TP=%d, TN=%d, FP=%d, FN=%d\n", sb.TruePositives, sb.TrueNegatives, sb.FalsePositives, sb.FalseNegatives)
	fmt.Fprintf(&b, "- **Precision:** **%.2f%%** | **Recall:** **%.2f%%** | **F1:** **%.2f%%** | **False Positive Rate:** **%.2f%%**\n\n",
		sb.Precision*100, sb.Recall*100, sb.F1*100, sb.FalsePositiveRt*100)

	b.WriteString("| Case | Class | Expected | Critical Breaks | Undeclared Warnings | Detected Dimensions | Proposed Diff Findings (Break) | Verdict |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n")
	for _, c := range sb.Cases {
		dims := strings.Join(c.ActualDimensions, ", ")
		if dims == "" {
			dims = "—"
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %d | %d | `%s` | %d (%v) | **%s** |\n",
			c.ID, c.Class, c.ExpectedOutcome, c.ActualCriticalBreaks, c.ActualAssumptions, dims, c.ProposedDiffFindings, c.ProposedHasBreakDiff, c.Verdict)
	}
	b.WriteString("\n")

	b.WriteString("## 3. Methodology & Measurement Boundary\n\n")
	b.WriteString("### What IS Measured Here\n\n")
	for _, m := range rep.MeasurementScope.Measured {
		b.WriteString("- " + m + "\n")
	}
	b.WriteString("\n### What REMAINS Unmeasured\n\n")
	for _, u := range rep.MeasurementScope.Unmeasured {
		b.WriteString("- " + u + "\n")
	}
	b.WriteString("\n> " + openflange.StaticAnalysisDisclaimer + "\n")
	return b.String()
}

// --- helpers ----------------------------------------------------------------

func measureRawDirTraversal(root string, files []string, dirs map[string]struct{}) RetrievalMetrics {
	start := time.Now()
	totalBytes := 0
	count := 0
	for _, rel := range files {
		if _, ok := dirs[filepath.ToSlash(filepath.Dir(rel))]; !ok {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			totalBytes += len(data)
			count++
		}
	}
	return RetrievalMetrics{
		DurationMs: msSince(start),
		FilesRead:  count,
		Bytes:      totalBytes,
		EstTokens:  estTokens(totalBytes),
	}
}

func measureRawPrefixTraversal(root string, files []string, prefix string) RetrievalMetrics {
	start := time.Now()
	totalBytes := 0
	count := 0
	p := strings.Trim(filepath.ToSlash(prefix), "/")
	for _, rel := range files {
		if p != "" && !strings.HasPrefix(rel, p+"/") && !strings.Contains(rel, p) {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			totalBytes += len(data)
			count++
		}
	}
	return RetrievalMetrics{
		DurationMs: msSince(start),
		FilesRead:  count,
		Bytes:      totalBytes,
		EstTokens:  estTokens(totalBytes),
	}
}

func measureRawAllTraversal(root string, files []string) RetrievalMetrics {
	start := time.Now()
	totalBytes := 0
	count := 0
	for _, rel := range files {
		if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			totalBytes += len(data)
			count++
		}
	}
	return RetrievalMetrics{
		DurationMs: msSince(start),
		FilesRead:  count,
		Bytes:      totalBytes,
		EstTokens:  estTokens(totalBytes),
	}
}

func measureGraphSymbolQuery(stores []*store.Store, symbol string) RetrievalMetrics {
	start := time.Now()
	type payload struct {
		Search  []model.SearchResult   `json:"search"`
		Callers []*query.CallersResult `json:"callers"`
		Callees []*query.CalleesResult `json:"callees"`
	}
	var out payload
	for _, s := range stores {
		if res, err := query.SearchNodes(s, symbol, query.SearchOptions{Limit: 10}); err == nil {
			out.Search = append(out.Search, res...)
		}
		if cr, err := query.Callers(s, symbol); err == nil && len(cr.Callers) > 0 {
			out.Callers = append(out.Callers, cr)
		}
		if ce, err := query.Callees(s, symbol); err == nil && len(ce.Callees) > 0 {
			out.Callees = append(out.Callees, ce)
		}
	}
	b, _ := json.Marshal(out)
	return RetrievalMetrics{
		DurationMs: msSince(start),
		Bytes:      len(b),
		EstTokens:  estTokens(len(b)),
	}
}

func measureGraphSearchQuery(stores []*store.Store, q string) RetrievalMetrics {
	start := time.Now()
	var all []model.SearchResult
	for _, s := range stores {
		if res, err := query.SearchNodes(s, q, query.SearchOptions{Limit: 25}); err == nil {
			all = append(all, res...)
		}
	}
	b, _ := json.Marshal(all)
	return RetrievalMetrics{
		DurationMs: msSince(start),
		Bytes:      len(b),
		EstTokens:  estTokens(len(b)),
	}
}

func measureGraphFilesQuery(stores []*store.Store) RetrievalMetrics {
	start := time.Now()
	var all []query.FileInfo
	for _, s := range stores {
		if fs, err := query.Files(s); err == nil {
			all = append(all, fs...)
		}
	}
	b, _ := json.Marshal(all)
	return RetrievalMetrics{
		DurationMs: msSince(start),
		Bytes:      len(b),
		EstTokens:  estTokens(len(b)),
	}
}

func measureGraphImpactQuery(stores []*store.Store, symbol string, depth int) RetrievalMetrics {
	start := time.Now()
	var all []*query.ImpactResult
	for _, s := range stores {
		if imp, err := query.Impact(s, symbol, depth); err == nil && imp.NodeCount > 0 {
			all = append(all, imp)
		}
	}
	b, _ := json.Marshal(all)
	return RetrievalMetrics{
		DurationMs: msSince(start),
		Bytes:      len(b),
		EstTokens:  estTokens(len(b)),
	}
}

func copyFileBytes(src, dst string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return n, copyErr
	}
	return n, closeErr
}

func gitRev(dir string) string {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--short", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

func gitDirty(dir string) bool {
	cmd := exec.Command("git", "-C", dir, "status", "--porcelain")
	out, err := cmd.Output()
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(out)) != ""
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func estTokens(bytes int) int {
	return (bytes + 3) / 4
}

func msSince(start time.Time) float64 {
	return float64(time.Since(start).Microseconds()) / 1000.0
}
